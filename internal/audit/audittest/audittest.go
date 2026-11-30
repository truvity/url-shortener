// Package audittest is a transport for the tests of what url-shortener audits: it keeps each message instead of sending it, or
// fails each emit, and reads a message back as its record and its usage events.
package audittest

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	transportv1 "github.com/truvity/atoom/transport/gen/atoom/transport/v1alpha1"
	"github.com/truvity/atoom/transport/gen/atoom/transport/v1alpha1/transportv1alpha1connect"
	"github.com/truvity/audit/emitter"

	"github.com/truvity/url-shortener/internal/audit"
)

// Customer and Scope are what an Auditor of this package is configured with.
const (
	Customer = "internal"
	Scope    = "test"
)

// Transport keeps the messages it is handed. With Fail set, every emit fails with it and nothing is kept.
type Transport struct {
	transportv1alpha1connect.TransportServiceClient // Receive and Ack: never called by an emitter

	mu       sync.Mutex
	Fail     error
	messages [][]byte
}

// Emit keeps the message, or fails.
func (t *Transport) Emit(_ context.Context, req *connect.Request[transportv1.EmitRequest]) (*connect.Response[transportv1.EmitResponse], error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Fail != nil {
		return nil, connect.NewError(connect.CodeUnavailable, t.Fail)
	}
	t.messages = append(t.messages, req.Msg.GetMessage().GetPayload())
	return connect.NewResponse(&transportv1.EmitResponse{}), nil
}

// Message is one message, read back.
type Message struct {
	// Raw is the security record as it was sent: RFC 8785 JSON.
	Raw []byte
	// Record is the security record, decoded.
	Record map[string]any
	// Usage are its usage events, none for a bare record.
	Usage []map[string]any
}

// Action is the record's action, metadata.event_code.
func (m Message) Action() string {
	md, _ := m.Record["metadata"].(map[string]any)
	s, _ := md["event_code"].(string)
	return s
}

// Status is the record's status_id: 1 success, 2 failure.
func (m Message) Status() int {
	n, _ := m.Record["status_id"].(float64)
	return int(n)
}

// Object is the record's product object, unmapped.url-shortener.
func (m Message) Object() map[string]any {
	u, _ := m.Record["unmapped"].(map[string]any)
	o, _ := u[audit.Product].(map[string]any)
	return o
}

// Messages are the messages kept so far, read back.
func (t *Transport) Messages(tb testing.TB) []Message {
	tb.Helper()
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Message, 0, len(t.messages))
	for _, payload := range t.messages {
		record, events, err := emitter.SplitPayload(payload)
		if err != nil {
			tb.Fatalf("a message is not a payload audit's writer reads: %v", err)
		}
		m := Message{Raw: record}
		if err := json.Unmarshal(record, &m.Record); err != nil {
			tb.Fatal(err)
		}
		for _, e := range events {
			var ev map[string]any
			if err := json.Unmarshal(e, &ev); err != nil {
				tb.Fatal(err)
			}
			m.Usage = append(m.Usage, ev)
		}
		out = append(out, m)
	}
	return out
}

// New returns an Auditor of component over t, for the customer Customer.
func New(tb testing.TB, t *Transport, component string) *audit.Auditor {
	tb.Helper()
	a, err := audit.New(audit.Options{Transport: t, Release: "1.0.0", Scope: Scope, Component: component, Customer: Customer,
		Timeout: time.Second})
	if err != nil {
		tb.Fatal(err)
	}
	return a
}

// ErrDown is the failure a test gives Transport.Fail: the broker is away.
var ErrDown = errors.New("the broker is away")
