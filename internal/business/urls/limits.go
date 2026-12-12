package urls

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/truvity/url-shortener/internal/business/admission"
	v1 "github.com/truvity/url-shortener/internal/gen/urlshortener/v1"
)

// MaxCeiling is the largest ceiling a limit can have, 2^53-1: what a JSON
// number carries exactly, so that the page that sets it and the page that shows
// it agree. The quota block refuses a larger one too; it is checked here so
// that the refusal names the field.
const MaxCeiling int64 = 1<<53 - 1

// LimitsHandler serves LimitsService: the customer's link limit, read and set.
//
// It wraps admission.Admin and nothing else, and it has no customer to pass:
// Admin acts for the installation's configured customer, and no request of
// this service has a field to name another (a test reads the descriptors to
// hold that). The service is internal; see limits.proto.
type LimitsHandler struct {
	log   *slog.Logger
	admin admission.Admin
	mode  admission.Mode
}

// NewLimits returns the handler. Pass admission.Off() and admission.ModeOff
// when quota.mode is off: every call then answers failed_precondition, so the
// service is mounted in every mode and says why it does nothing.
func NewLimits(log *slog.Logger, admin admission.Admin, mode admission.Mode) *LimitsHandler {
	return &LimitsHandler{log: log, admin: admin, mode: mode}
}

// GetLimit returns the stored limit, if there is one.
func (h *LimitsHandler) GetLimit(
	ctx context.Context,
	req *connect.Request[v1.GetLimitRequest],
) (*connect.Response[v1.GetLimitResponse], error) {
	if err := h.requireOn(); err != nil {
		return nil, err
	}
	meter, err := meterOf(req.Msg.GetMeter())
	if err != nil {
		return nil, err
	}
	l, found, err := h.admin.GetLimit(ctx, meter)
	if err != nil {
		return nil, h.limitsError(ctx, "get limit", err)
	}
	res := &v1.GetLimitResponse{}
	if found {
		res.Limit = limitMessage(l)
	}
	return connect.NewResponse(res), nil
}

// SetLimit stores the ceiling, replacing the stored limit, and logs the change.
func (h *LimitsHandler) SetLimit(
	ctx context.Context,
	req *connect.Request[v1.SetLimitRequest],
) (*connect.Response[v1.SetLimitResponse], error) {
	if err := h.requireOn(); err != nil {
		return nil, err
	}
	meter, err := meterOf(req.Msg.GetMeter())
	if err != nil {
		return nil, err
	}
	ceiling := req.Msg.GetCeiling()
	if ceiling < 0 || ceiling > MaxCeiling {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("ceiling must be from 0 to 2^53-1"))
	}
	var validFrom time.Time
	if ts := req.Msg.GetValidFrom(); ts != nil {
		if err := ts.CheckValid(); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("valid_from is not a valid timestamp"))
		}
		validFrom = ts.AsTime().UTC()
	}

	// What it replaces, for the log. Not writing blind: a store that cannot be
	// read is not one to write to.
	old, wasStored, err := h.admin.GetLimit(ctx, meter)
	if err != nil {
		return nil, h.limitsError(ctx, "set limit", err)
	}
	if err := h.admin.SetLimit(ctx, meter, ceiling, validFrom); err != nil {
		return nil, h.limitsError(ctx, "set limit", err)
	}
	h.log.InfoContext(ctx, "limit set",
		slog.String("meter", meter),
		slog.Bool("old_stored", wasStored), slog.Int64("old_ceiling", old.Ceiling),
		slog.Int64("new_ceiling", ceiling),
		slog.String("valid_from", formatTime(validFrom)))

	stored, found, err := h.admin.GetLimit(ctx, meter)
	if err != nil {
		return nil, h.limitsError(ctx, "read back the limit", err)
	}
	res := &v1.SetLimitResponse{}
	if found {
		res.Limit = limitMessage(stored)
	}
	return connect.NewResponse(res), nil
}

// DeleteLimit removes the stored limit, so the Plan's default applies, and logs
// the change.
func (h *LimitsHandler) DeleteLimit(
	ctx context.Context,
	req *connect.Request[v1.DeleteLimitRequest],
) (*connect.Response[v1.DeleteLimitResponse], error) {
	if err := h.requireOn(); err != nil {
		return nil, err
	}
	meter, err := meterOf(req.Msg.GetMeter())
	if err != nil {
		return nil, err
	}
	old, wasStored, err := h.admin.GetLimit(ctx, meter)
	if err != nil {
		return nil, h.limitsError(ctx, "delete limit", err)
	}
	if err := h.admin.DeleteLimit(ctx, meter); err != nil {
		return nil, h.limitsError(ctx, "delete limit", err)
	}
	h.log.InfoContext(ctx, "limit deleted",
		slog.String("meter", meter),
		slog.Bool("old_stored", wasStored), slog.Int64("old_ceiling", old.Ceiling),
		slog.String("old_valid_from", formatTime(old.ValidFrom)),
		slog.String("new_ceiling", "default"))
	return connect.NewResponse(&v1.DeleteLimitResponse{}), nil
}

// GetUsage returns the standing of the meter. The numbers are approximate.
func (h *LimitsHandler) GetUsage(
	ctx context.Context,
	req *connect.Request[v1.GetUsageRequest],
) (*connect.Response[v1.GetUsageResponse], error) {
	if err := h.requireOn(); err != nil {
		return nil, err
	}
	meter, err := meterOf(req.Msg.GetMeter())
	if err != nil {
		return nil, err
	}
	s, err := h.admin.Usage(ctx, meter)
	if err != nil {
		return nil, h.limitsError(ctx, "usage", err)
	}
	res := &v1.GetUsageResponse{
		Meter:       s.Meter,
		Period:      s.Period,
		Used:        s.Used,
		Ceiling:     s.Ceiling,
		Mode:        string(h.mode),
		Approximate: true,
	}
	switch s.Source {
	case admission.SourceDefault:
		res.Source = v1.LimitSource_LIMIT_SOURCE_DEFAULT
	case admission.SourceCustomer:
		res.Source = v1.LimitSource_LIMIT_SOURCE_STORED
	}
	if !s.ResetsAt.IsZero() {
		res.ResetsAt = timestamppb.New(s.ResetsAt)
	}
	return connect.NewResponse(res), nil
}

// requireOn answers failed_precondition when quota.mode is off, before anything
// else is looked at: a call to an installation with quota off is told that, not
// that its meter is wrong.
func (h *LimitsHandler) requireOn() error {
	if h.mode == admission.ModeOff || h.mode == "" {
		return errQuotaOff()
	}
	return nil
}

func errQuotaOff() error {
	return connect.NewError(connect.CodeFailedPrecondition, errors.New("quota is off"))
}

// meterOf checks the meter of a request. It is the only argument of any call
// that selects what is touched, and the Plan has one meter: another is the
// caller's mistake, invalid_argument, and never reaches the block.
func meterOf(meter string) (string, error) {
	switch meter {
	case admission.MeterLinksCreated:
		return meter, nil
	case "":
		return "", connect.NewError(connect.CodeInvalidArgument, errors.New("meter is required"))
	}
	return "", connect.NewError(connect.CodeInvalidArgument,
		errors.New("unknown meter; the only meter is "+admission.MeterLinksCreated))
}

// limitsError says what a fault of the admin path is to the caller:
//
//   - quota is off: failed_precondition "quota is off".
//   - the block's rules refused (permission_denied): invalid_argument. The only
//     thing the rules pin that a caller can vary is the meter, which is checked
//     before the call, so a refusal here is a meter the rules do not know:
//     the caller's mistake, and the same code as an unknown meter.
//   - a ceiling or timestamp the block refuses (invalid_argument): the same.
//   - the store is away (unavailable): unavailable.
//   - the caller's own cancel or deadline: as it is.
//   - anything else: internal, with no detail for the caller; the cause is logged.
func (h *LimitsHandler) limitsError(ctx context.Context, what string, err error) error {
	if errors.Is(err, admission.ErrOff) {
		return errQuotaOff()
	}
	switch connect.CodeOf(err) {
	case connect.CodePermissionDenied, connect.CodeInvalidArgument:
		return connect.NewError(connect.CodeInvalidArgument, errors.New("the request is refused: check the meter and the ceiling"))
	case connect.CodeUnavailable:
		return connect.NewError(connect.CodeUnavailable, errors.New("the limit store did not answer; try again"))
	case connect.CodeCanceled:
		return connect.NewError(connect.CodeCanceled, errors.New("canceled"))
	case connect.CodeDeadlineExceeded:
		return connect.NewError(connect.CodeDeadlineExceeded, errors.New("the deadline passed"))
	}
	h.log.ErrorContext(ctx, "limits call failed", slog.String("call", what), slog.String("error", err.Error()))
	return connect.NewError(connect.CodeInternal, errors.New("limits failed"))
}

func limitMessage(l admission.StoredLimit) *v1.Limit {
	m := &v1.Limit{Ceiling: l.Ceiling}
	if !l.ValidFrom.IsZero() {
		m.ValidFrom = timestamppb.New(l.ValidFrom)
	}
	if !l.UpdatedAt.IsZero() {
		m.UpdatedAt = timestamppb.New(l.UpdatedAt)
	}
	return m
}

// formatTime is RFC 3339 in UTC, or empty for the zero time ("in force at once").
func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
