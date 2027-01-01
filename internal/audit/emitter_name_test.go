package audit_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	transportv1 "atoom.id/transport/gen/atoom/transport/v1alpha1"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/truvity/audit/emitter"

	"github.com/truvity/url-shortener/internal/audit"
	"github.com/truvity/url-shortener/internal/config"
)

// broker is a NATS server with JetStream in this process, on a free port, holding one stream for subject.
func broker(t *testing.T, stream, subject string) (string, jetstream.Stream) {
	t.Helper()
	s, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, JetStream: true,
		StoreDir: t.TempDir(), NoLog: true, NoSigs: true})
	require.NoError(t, err)
	s.Start()
	t.Cleanup(func() { s.Shutdown(); s.WaitForShutdown() })
	require.True(t, s.ReadyForConnections(10*time.Second), "the broker did not start")
	nc, err := nats.Connect(s.ClientURL())
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	st, err := js.CreateStream(context.Background(), jetstream.StreamConfig{Name: stream, Subjects: []string{subject}})
	require.NoError(t, err)
	return s.ClientURL(), st
}

// The writer refuses a record whose actor.user.uid is not the name the message says it was emitted by. This holds the two to
// each other over the real Open and a real broker, for every program that opens audit: `urls` serving, `urls sample` and
// `redirect`.
func TestTheEmitterNameIsTheActorOfTheRecord(t *testing.T) {
	const scope, stream, subject = "devel", "AUDIT", "audit.records"
	for name, tc := range map[string]struct {
		component string
		send      func(*audit.Auditor, context.Context) error
	}{
		"urls, a metered create": {"urls", func(a *audit.Auditor, ctx context.Context) error { return a.LinkCreated(ctx, key) }},
		"urls sample":            {"urls", func(a *audit.Auditor, ctx context.Context) error { return a.Sampled(ctx, 3) }},
		"redirect":               {"redirect", func(a *audit.Auditor, ctx context.Context) error { return a.Redirected(ctx, key) }},
	} {
		t.Run(name, func(t *testing.T) {
			url, st := broker(t, stream, subject)
			a, stop, err := audit.Open(config.Audit{Enabled: true, NATS: config.NATS{URL: url}, Stream: stream, Subject: subject,
				Customer: "internal", Scope: scope}, tc.component, "v1.0.0", nil, slog.Default())
			require.NoError(t, err)
			defer stop()

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			require.NoError(t, tc.send(a, ctx))

			msg, err := st.GetLastMsgForSubject(ctx, subject)
			require.NoError(t, err)
			// The driver stores the port's Message; the record and its usage are its payload.
			var sent transportv1.Message
			require.NoError(t, proto.Unmarshal(msg.Data, &sent))
			payload, events, err := emitter.SplitPayload(sent.GetPayload())
			require.NoError(t, err)
			require.NotEmpty(t, events, "a metered record carries its usage")
			var record struct {
				Actor struct {
					User struct {
						UID string `json:"uid"`
					} `json:"user"`
				} `json:"actor"`
			}
			require.NoError(t, json.Unmarshal(payload, &record))
			header := msg.Header.Get("Atoom-Emitter")
			assert.Equal(t, record.Actor.User.UID, header, "Atoom-Emitter and actor.user.uid")
			assert.Equal(t, tc.component+"@"+scope, header)
		})
	}
}
