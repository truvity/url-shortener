// Package urls is the RPC boundary over the URL tables.
//
// It is thin on purpose: the store client already holds the queries, and a
// handler that reimplemented them would be a second place for the schema to
// live. What this package adds is the part a boundary owes its callers —
// turning a storage error into a code a client can act on, and refusing a
// request that is malformed before it reaches a query.
package urls

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"
	"gorm.io/gorm"

	"github.com/truvity/url-shortener/internal/audit"
	"github.com/truvity/url-shortener/internal/business/admission"
	"github.com/truvity/url-shortener/internal/business/store"
	v1 "github.com/truvity/url-shortener/internal/gen/urlshortener/v1"
)

// KeyLength is how long a short code is. The column holds exactly this many
// characters, so a longer key is a truncation and a shorter one collides
// with nothing — both are refused here rather than at the database, because
// a constraint violation reaches a caller as "internal" and says nothing.
const KeyLength = 8

// Handler serves UrlsService and MetaService over the store.
type Handler struct {
	log     *slog.Logger
	store   *store.Client
	version func() (string, string)
	name    string
	// admit is nil when admission is off, which is every release that does
	// not turn it on: Create then runs exactly as it did before.
	admit admission.Admitter
	// audit sends the records of creates and edits; nil sends none.
	audit *audit.Auditor
}

// Option changes a Handler at New.
type Option func(*Handler)

// WithAdmission makes Create ask for admission before it writes a new link
// (truvity/quota, through package admission). nil leaves admission off.
func WithAdmission(a admission.Admitter) Option {
	return func(h *Handler) { h.admit = a }
}

// WithAudit makes the handler send its records through a; nil (audit off)
// sends none.
func WithAudit(a *audit.Auditor) Option {
	return func(h *Handler) { h.audit = a }
}

// unavailable is what a caller is told when the record a call depends on
// could not be made durable: nothing was done, and a retry may succeed.
func unavailable() error {
	return connect.NewError(connect.CodeUnavailable, errors.New("the audit record could not be written; nothing was changed"))
}

// New returns a handler over an established store client.
func New(log *slog.Logger, client *store.Client, name string, version func() (string, string), opts ...Option) *Handler {
	h := &Handler{log: log, store: client, name: name, version: version}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// GetVersion answers what this process is.
func (h *Handler) GetVersion(
	_ context.Context,
	_ *connect.Request[v1.GetVersionRequest],
) (*connect.Response[v1.GetVersionResponse], error) {
	version, commit := h.version()
	return connect.NewResponse(&v1.GetVersionResponse{
		Component: h.name,
		Version:   version,
		Commit:    commit,
	}), nil
}

// Create records a new short URL.
//
// Audited as url-shortener.link.create. A row written is metered
// (url-shortener.links.created) in the transaction that wrote it: insert,
// emit, commit, so a link whose record was not made durable is not created
// and the caller is told Unavailable. A reuse of the row already there is
// recorded with `reused` and no usage, and a refusal with its code and no
// usage.
func (h *Handler) Create(
	ctx context.Context,
	req *connect.Request[v1.CreateRequest],
) (*connect.Response[v1.CreateResponse], error) {
	key := req.Msg.GetKey()
	res, err := h.create(ctx, req, &key)
	if err != nil {
		if errors.Is(err, audit.ErrUnavailable) {
			h.log.ErrorContext(ctx, "create refused: the audit record was not made durable", slog.String("error", err.Error()))
			return nil, unavailable()
		}
		h.audit.LinkCreateRefused(ctx, key, err)
		return nil, err
	}
	return res, nil
}

// create is Create's work. key is the key the call is about, for its record:
// the one asked for, then the one drawn or found.
func (h *Handler) create(
	ctx context.Context,
	req *connect.Request[v1.CreateRequest],
	key *string,
) (*connect.Response[v1.CreateResponse], error) {
	if req.Msg.GetLongUrl() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("long_url is required"))
	}

	// The operation's id: the client's, when it sent one and it is well formed,
	// otherwise made here, ONCE, at the start. Admission counts this attempt
	// under it, combined with the key and long_url ([countedID]), and it picks
	// the period. A client that sends the same three on a retry is counted once;
	// one that sends no id is counted again.
	operationID, fromClient, err := h.operationID(req.Msg)
	if err != nil {
		return nil, err
	}

	if *key != "" {
		if err := validKey(*key); err != nil {
			return nil, err
		}
	}

	// Ask what already exists BEFORE choosing or writing anything.
	//
	// A long URL has exactly one row -- its identity is the hash of it --
	// and PutURL treats a URL that is already there as a success and stores
	// NOTHING. So a caller that picks a key, calls PutURL and reads that key
	// back is reading a key that was never written whenever the URL was
	// shortened before. That is what this used to do: it dereferenced the
	// empty result and panicked, and the caller saw a transport-level
	// "stream closed" for a request whose row was already in the table.
	byURL, err := h.store.GetURLByLongURL(ctx, req.Msg.GetLongUrl())
	if err != nil {
		return nil, storeError("look up the URL", err)
	}
	var owner *store.URLInfo
	if *key != "" && byURL == nil {
		owner, err = h.store.GetURL(ctx, *key)
		if err != nil {
			return nil, storeError("look up the key", err)
		}
		// Written between the two looks by another call for this URL.
		if owner != nil && owner.LongURL == req.Msg.GetLongUrl() {
			byURL = owner
		}
	}
	reuse, err := decideCreate(*key, byURL, owner)
	if err != nil {
		return nil, err
	}
	if reuse != nil {
		return h.reused(ctx, reuse, key)
	}

	// Admission, when it is on: AFTER everything that answers without writing
	// (a malformed request, a URL that is already shortened, a key that is
	// taken), because none of those creates a link, and BEFORE the first write.
	// A refusal counts nothing and writes nothing.
	counted := countedID(operationID, req.Msg.GetKey(), req.Msg.GetLongUrl())
	if err := h.admitCreate(ctx, counted, fromClient); err != nil {
		return nil, err
	}

	if *key == "" {
		// Optional means the CALLER may omit it, not that the column
		// accepts nothing -- something still has to choose one.
		generated, err := h.generateKey(ctx)
		if err != nil {
			return nil, err
		}
		*key = generated
	}

	// Insert, emit, commit: the record of a row written is sent with the
	// required call inside the transaction, and a failure rolls the row back.
	expires := optionalTime(req.Msg.GetExpiresAt())
	created := *key
	inserted, err := h.store.PutURLThen(ctx, created, req.Msg.GetLongUrl(), expires, func(ctx context.Context) error {
		return h.audit.LinkCreated(ctx, created)
	})
	if err != nil {
		if errors.Is(err, audit.ErrUnavailable) {
			return nil, err
		}
		return nil, storeError("create", err)
	}
	if !inserted {
		// The URL was written between the look above and this insert, by
		// another call (or by this one, when a lost commit was retried): the
		// answer is the one for a URL that is already there, under the row's
		// key and not the one this call drew.
		winner, err := h.store.GetURLByLongURL(ctx, req.Msg.GetLongUrl())
		if err != nil {
			return nil, storeError("look up the URL", err)
		}
		if winner == nil {
			return nil, connect.NewError(connect.CodeInternal, errors.New("create: the URL was neither written nor found"))
		}
		*key = req.Msg.GetKey()
		reuse, err := decideCreate(*key, winner, nil)
		if err != nil {
			return nil, err
		}
		return h.reused(ctx, reuse, key)
	}
	return h.getResponse(ctx, created, func(url *v1.Url) *connect.Response[v1.CreateResponse] {
		return connect.NewResponse(&v1.CreateResponse{Url: url})
	})
}

// reused answers a Create with the link that is already there, and records it.
func (h *Handler) reused(ctx context.Context, link *store.URLInfo, key *string) (*connect.Response[v1.CreateResponse], error) {
	*key = link.URLKey
	if err := h.audit.LinkReused(ctx, link.URLKey); err != nil {
		return nil, err
	}
	return h.getResponse(ctx, link.URLKey, func(url *v1.Url) *connect.Response[v1.CreateResponse] {
		return connect.NewResponse(&v1.CreateResponse{Url: url})
	})
}

// operationID is the id this Create is counted under. A client's own, when the
// request carries one, must be a canonical lower-case UUIDv7: anything else is
// the caller's fault and is refused before anything is read or written, whether
// or not admission is on, so that a client can start sending ids before the
// switch is turned on. With none, and admission on, one is made here. With none
// and admission off, there is nothing to make.
func (h *Handler) operationID(msg *v1.CreateRequest) (id string, fromClient bool, err error) {
	if given := msg.GetOperationId(); given != "" {
		if !admission.ValidOperationID(given) {
			return "", false, connect.NewError(connect.CodeInvalidArgument,
				errors.New("operation_id must be a lower-case UUIDv7"))
		}
		return given, true, nil
	}
	if h.admit == nil {
		return "", false, nil
	}
	id, err = admission.NewOperationID()
	if err != nil {
		return "", false, connect.NewError(connect.CodeInternal, err)
	}
	return id, false, nil
}

// countedID is the id the counter is given for a Create: the operation's id
// combined with what the Create asks for, so that one operation id counts for
// one link. A retry with the same id, key and long_url gets the same result; one
// that asks for something else is another operation.
//
// The form is fixed, because whoever else computes it has to get the same bytes.
// SHA-256 is taken of id (its 36-character text), key (as the caller sent it,
// empty when none was) and longURL, each behind its length in bytes as 8 bytes
// big-endian. The result is a UUIDv7 that keeps the first 6 bytes of id, which
// are the time that picks the period, and takes the next 10 from the digest.
//
// id has passed [admission.ValidOperationID] or was made here. Text that is no
// UUID, such as the empty id of a release with admission off, is returned as it
// is.
func countedID(id, key, longURL string) string {
	counted, err := uuid.Parse(id)
	if err != nil {
		return id
	}
	var input []byte
	for _, part := range []string{id, key, longURL} {
		input = binary.BigEndian.AppendUint64(input, uint64(len(part)))
		input = append(input, part...)
	}
	digest := sha256.Sum256(input)
	copy(counted[6:], digest[:])
	counted[6] = counted[6]&0x0f | 0x70
	counted[8] = counted[8]&0x3f | 0x80
	return counted.String()
}

// admitCreate asks for admission to create one link and says what a refusal
// is to the caller. A create of the release's own prober ([audit.FromProber])
// asks the counter nothing and is admitted.
//
// Connect has no 402: the code for a ceiling that is reached is
// resource_exhausted (a gRPC caller sees that code; Connect over HTTP says 429),
// and the headers of the error carry what quota decided, so that an edge in
// front of this service can answer 402 as the quota block's decision says. The
// store being away is unavailable (503), never exhausted: a customer under its
// ceiling is not told it is over it because a table did not answer.
func (h *Handler) admitCreate(ctx context.Context, operationID string, fromClient bool) error {
	if h.admit == nil || audit.FromProber(ctx) {
		return nil
	}
	d, err := h.admit.Admit(ctx, operationID)
	if err != nil {
		// A client's own id whose time is outside what the counter accepts (more
		// than 2 minutes ahead of the clock, or more than an hour behind it) is
		// the caller's fault, and is told so. An id made here never is.
		var ce *connect.Error
		if fromClient && errors.As(err, &ce) && ce.Code() == connect.CodeInvalidArgument {
			return connect.NewError(connect.CodeInvalidArgument,
				errors.New("operation_id is refused: its time must be at most 2 minutes ahead of the service's clock and at most 1 hour behind it"))
		}
		// Not a decision: a fault of the block or of its rules. This service's
		// own problem, and said as one, with no detail for the caller.
		h.log.ErrorContext(ctx, "admission failed", slog.String("error", err.Error()))
		return connect.NewError(connect.CodeInternal, errors.New("admission failed"))
	}
	switch d.Outcome {
	case admission.Admitted:
		if d.Flagged {
			// The meter fails open and the store did not answer: the link is
			// created and was not counted. Loud, so that the gap is seen.
			h.log.WarnContext(ctx, "link admitted without the counter",
				slog.String("meter", admission.MeterLinksCreated), slog.Bool("flagged", true))
		}
		return nil
	case admission.Exhausted:
		h.log.InfoContext(ctx, "link refused: ceiling reached",
			slog.String("meter", admission.MeterLinksCreated), slog.String("period", d.Period),
			slog.Int64("ceiling", d.Ceiling))
		e := connect.NewError(connect.CodeResourceExhausted,
			errors.New("the link quota for this period is used up"))
		e.Meta().Set("Quota-Http-Status", "402")
		e.Meta().Set("Quota-Resets-At", d.ResetsAt)
		return e
	default:
		h.log.ErrorContext(ctx, "link refused: counter unavailable",
			slog.String("meter", admission.MeterLinksCreated))
		e := connect.NewError(connect.CodeUnavailable,
			errors.New("the link quota could not be checked; try again"))
		e.Meta().Set("Quota-Http-Status", "503")
		return e
	}
}

// decideCreate applies the rules for a Create request to what already exists.
//
// It returns the entry to answer with when nothing should be written, or
// nil to say "go ahead and insert". Pure, on purpose: every branch is a
// question about what a caller is told, and they can be read and tested
// without a database behind them.
//
//   - the URL already has an entry: shortening it again is not an error, it
//     is the same link -- unless the caller asked for a DIFFERENT key, which
//     is a conflict worth naming, or the entry is retired, which needs
//     Restore rather than a second, silent, success.
//   - the URL is new but the requested key belongs to something else: a
//     conflict, said as one. Left to the database it arrives as "internal"
//     with a constraint name in it, which tells nobody what to change.
func decideCreate(requestedKey string, byURL, keyOwner *store.URLInfo) (*store.URLInfo, error) {
	if byURL != nil {
		if byURL.DeletedAt != nil {
			return nil, connect.NewError(connect.CodeFailedPrecondition,
				fmt.Errorf("this URL was shortened as %s and that key was retired; restore it rather than shortening again", byURL.URLKey))
		}
		if requestedKey != "" && requestedKey != byURL.URLKey {
			return nil, connect.NewError(connect.CodeAlreadyExists,
				fmt.Errorf("this URL is already shortened as %s", byURL.URLKey))
		}
		return byURL, nil
	}
	if requestedKey != "" && keyOwner != nil {
		return nil, connect.NewError(connect.CodeAlreadyExists,
			fmt.Errorf("the key %q is already taken", requestedKey))
	}
	return nil, nil
}

// generateKeyAttempts bounds the collision retry. Unbounded would turn one
// unlucky draw into a request that hangs; this many draws from a 62-symbol,
// 8-character alphabet is a probability nobody needs to plan around, and a
// caller who does see the refusal has a real signal that the keyspace is
// filling up rather than a request that silently never returns.
const generateKeyAttempts = 5

// generateKey draws a random KeyLength code and checks it is not already
// taken.
//
// Checked rather than proven: this asks the store, decides, and only then
// writes, so a key handed to another request in that gap would collide.
// For a code drawn from 62^8 possibilities that gap is not worth the
// machinery an atomic reservation would cost, and PutURL's own unique
// constraint is still the backstop if it ever happens -- the retry above
// is the handler being polite about it, not the guarantee.
func (h *Handler) generateKey(ctx context.Context) (string, error) {
	for range generateKeyAttempts {
		key, err := randomKey()
		if err != nil {
			return "", connect.NewError(connect.CodeInternal, fmt.Errorf("draw a key: %w", err))
		}
		existing, err := h.store.GetURL(ctx, key)
		if err != nil {
			return "", storeError("check a generated key", err)
		}
		if existing == nil {
			return key, nil
		}
	}
	return "", connect.NewError(connect.CodeResourceExhausted,
		fmt.Errorf("could not find an unused key in %d attempts", generateKeyAttempts))
}

// keyAlphabet matches what a caller is told a key looks like -- the front
// end's own validation and the RETURNED key must agree, or a generated key
// would fail the same check a typed one is held to.
const keyAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// randomKey draws KeyLength symbols from crypto/rand, not math/rand.
//
// A short link is reachable by anyone who has it, so a PREDICTABLE one is
// a way to find somebody else's: a generator seeded or advanced
// predictably turns "here is your link" into "here is everyone's link, in
// order." That is a wrong answer for an example to teach as much as for a
// deployment to ship.
func randomKey() (string, error) {
	raw := make([]byte, KeyLength)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	out := make([]byte, KeyLength)
	for i, b := range raw {
		out[i] = keyAlphabet[int(b)%len(keyAlphabet)]
	}
	return string(out), nil
}

// Get reports one URL.
func (h *Handler) Get(
	ctx context.Context,
	req *connect.Request[v1.GetRequest],
) (*connect.Response[v1.GetResponse], error) {
	if err := validKey(req.Msg.GetKey()); err != nil {
		return nil, err
	}
	url, err := h.url(ctx, req.Msg.GetKey())
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.GetResponse{Url: url}), nil
}

// List returns a page of URLs and the token to resume from.
//
// The page size has a CEILING the caller cannot raise. A caller asking for
// more than the service will give is not an error -- it is a caller who
// does not know the ceiling -- so the request is clamped rather than
// refused. Refusing would make every client carry a number that belongs to
// the service.
func (h *Handler) List(
	ctx context.Context,
	req *connect.Request[v1.ListRequest],
) (*connect.Response[v1.ListResponse], error) {
	size := pageSize(int(req.Msg.GetPageSize()))

	// One more than asked for, to learn whether another page exists
	// without counting the table. A COUNT(*) for that answer reads every
	// row to report a number the caller only needs as a yes or no.
	infos, err := h.store.ListURLs(ctx, size+1, req.Msg.GetPageToken(), req.Msg.GetIncludeDeleted(), req.Msg.GetLiveOnly())
	if err != nil {
		return nil, storeError("list", err)
	}

	next := ""
	if len(infos) > size {
		infos = infos[:size]
		next = infos[len(infos)-1].URLKey
	}

	urls := make([]*v1.Url, 0, len(infos))
	for _, info := range infos {
		count, err := h.store.GetClickCount(ctx, info.URLKey)
		if err != nil {
			return nil, storeError("read the count", err)
		}
		urls = append(urls, &v1.Url{
			Key:        info.URLKey,
			LongUrl:    info.LongURL,
			CreatedAt:  timestamppb.New(info.CreatedAt),
			UpdatedAt:  optionalStamp(info.UpdatedAt),
			DeletedAt:  optionalStamp(info.DeletedAt),
			ExpiresAt:  optionalStamp(info.ExpiresAt),
			ClickCount: count,
		})
	}

	return connect.NewResponse(&v1.ListResponse{Urls: urls, NextPageToken: next}), nil
}

// Update changes what a key points at, or when it expires.
func (h *Handler) Update(
	ctx context.Context,
	req *connect.Request[v1.UpdateRequest],
) (res *connect.Response[v1.UpdateResponse], err error) {
	defer func() { h.audit.LinkEdited(ctx, audit.ActionLinkUpdate, req.Msg.GetKey(), err) }()
	if err := validKey(req.Msg.GetKey()); err != nil {
		return nil, err
	}
	var longURL *string
	if req.Msg.LongUrl != nil {
		value := req.Msg.GetLongUrl()
		if value == "" {
			return nil, connect.NewError(connect.CodeInvalidArgument,
				errors.New("long_url was set to empty: omit it to leave it unchanged"))
		}
		longURL = &value
	}
	if _, err := h.store.UpdateURL(ctx, req.Msg.GetKey(), longURL, optionalTime(req.Msg.GetExpiresAt())); err != nil {
		return nil, storeError("update", err)
	}
	url, err := h.url(ctx, req.Msg.GetKey())
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.UpdateResponse{Url: url}), nil
}

// Delete retires a key. It is never reused, so this is a soft delete and the
// row stays.
func (h *Handler) Delete(
	ctx context.Context,
	req *connect.Request[v1.DeleteRequest],
) (res *connect.Response[v1.DeleteResponse], err error) {
	defer func() { h.audit.LinkEdited(ctx, audit.ActionLinkDelete, req.Msg.GetKey(), err) }()
	if err := validKey(req.Msg.GetKey()); err != nil {
		return nil, err
	}
	if err := h.store.DeleteURL(ctx, req.Msg.GetKey()); err != nil {
		return nil, storeError("delete", err)
	}
	return connect.NewResponse(&v1.DeleteResponse{}), nil
}

// Restore un-retires a key.
func (h *Handler) Restore(
	ctx context.Context,
	req *connect.Request[v1.RestoreRequest],
) (res *connect.Response[v1.RestoreResponse], err error) {
	defer func() { h.audit.LinkEdited(ctx, audit.ActionLinkRestore, req.Msg.GetKey(), err) }()
	if err := validKey(req.Msg.GetKey()); err != nil {
		return nil, err
	}
	if err := h.store.RestoreURL(ctx, req.Msg.GetKey()); err != nil {
		return nil, storeError("restore", err)
	}
	url, err := h.url(ctx, req.Msg.GetKey())
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.RestoreResponse{Url: url}), nil
}

// Resolve answers where a key points.
func (h *Handler) Resolve(
	ctx context.Context,
	req *connect.Request[v1.ResolveRequest],
) (*connect.Response[v1.ResolveResponse], error) {
	if err := validKey(req.Msg.GetKey()); err != nil {
		return nil, err
	}
	longURL, err := h.store.GetURLString(ctx, req.Msg.GetKey())
	if err != nil {
		return nil, storeError("resolve", err)
	}
	return connect.NewResponse(&v1.ResolveResponse{LongUrl: longURL}), nil
}

// RecordClick counts a redirect that already happened.
func (h *Handler) RecordClick(
	ctx context.Context,
	req *connect.Request[v1.RecordClickRequest],
) (*connect.Response[v1.RecordClickResponse], error) {
	if req.Msg.GetLongUrl() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("long_url is required"))
	}
	if err := h.store.IncrementClickCount(ctx, req.Msg.GetLongUrl()); err != nil {
		return nil, storeError("record click", err)
	}
	info, err := h.store.FindURLByLongURL(ctx, req.Msg.GetLongUrl())
	if err != nil {
		return nil, storeError("read back the count", err)
	}
	count, err := h.store.GetClickCount(ctx, info.URLKey)
	if err != nil {
		return nil, storeError("read back the count", err)
	}
	return connect.NewResponse(&v1.RecordClickResponse{ClickCount: count}), nil
}

func (h *Handler) getResponse(
	ctx context.Context,
	key string,
	wrap func(*v1.Url) *connect.Response[v1.CreateResponse],
) (*connect.Response[v1.CreateResponse], error) {
	url, err := h.url(ctx, key)
	if err != nil {
		return nil, err
	}
	return wrap(url), nil
}

func (h *Handler) url(ctx context.Context, key string) (*v1.Url, error) {
	info, err := h.store.GetURL(ctx, key)
	if err != nil {
		return nil, storeError("read", err)
	}
	// GetURL answers a missing row with (nil, nil), so storeError's own
	// not-found mapping is never reached from here. Without this, every
	// caller -- Get, Update and Create's read-back -- dereferenced nothing
	// and took the connection down with it, and a caller saw a stream reset
	// instead of the "no such key" it was owed.
	if info == nil {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("no such key"))
	}
	count, err := h.store.GetClickCount(ctx, key)
	if err != nil {
		return nil, storeError("read the count", err)
	}
	return &v1.Url{
		Key:        info.URLKey,
		LongUrl:    info.LongURL,
		CreatedAt:  timestamppb.New(info.CreatedAt),
		UpdatedAt:  optionalStamp(info.UpdatedAt),
		DeletedAt:  optionalStamp(info.DeletedAt),
		ExpiresAt:  optionalStamp(info.ExpiresAt),
		ClickCount: count,
	}, nil
}

// validKey refuses a key the column cannot hold.
//
// Here rather than at the database, because a constraint violation reaches a
// caller as "internal" and tells them nothing they can act on.
// pageSize applies the service's ceiling to what a caller asked for.
//
// Separate from the handler so the rule can be read, and tested, without a
// database behind it.
func pageSize(asked int) int {
	if asked <= 0 {
		return DefaultPageSize
	}
	if asked > MaxPageSize {
		return MaxPageSize
	}

	return asked
}

// DefaultPageSize and MaxPageSize bound a listing.
//
// The ceiling is the service's, not the caller's: it is what keeps one
// request from reading a table that grew after this was written.
const (
	DefaultPageSize = 50
	MaxPageSize     = 200
)

func validKey(key string) error {
	if len(key) != KeyLength {
		return connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("key must be exactly %d characters, got %d", KeyLength, len(key)))
	}
	return nil
}

// storeError turns a storage failure into a code a client can act on.
//
// Only "not found" is distinguished, and deliberately: every other failure is
// this service's problem, and a caller that could tell a constraint violation
// from a dropped connection would start depending on which it got.
func storeError(what string, err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return connect.NewError(connect.CodeNotFound, errors.New("no such key"))
	}
	return connect.NewError(connect.CodeInternal, fmt.Errorf("%s: %w", what, err))
}

func optionalTime(stamp *timestamppb.Timestamp) *time.Time {
	if stamp == nil {
		return nil
	}
	value := stamp.AsTime()
	return &value
}

func optionalStamp(value *time.Time) *timestamppb.Timestamp {
	if value == nil {
		return nil
	}
	return timestamppb.New(*value)
}
