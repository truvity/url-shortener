package runtime_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/truvity/url-shortener/internal/runtime"
)

// doorman lets every client in, except for the next `refuse` logins.
type doorman struct {
	refuse  atomic.Int32
	refused atomic.Int32
}

func (d *doorman) Check(server.ClientAuthentication) bool {
	if d.refuse.Add(-1) >= 0 {
		d.refused.Add(1)
		return false
	}
	return true
}

// A client that is refused twice in a row closes its connection for good unless told otherwise, and only a restart of the
// process brings it back.
func TestTheConnectionSurvivesRefusedLogins(t *testing.T) {
	d := &doorman{}
	s, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true,
		CustomClientAuthentication: d})
	require.NoError(t, err)
	s.Start()
	t.Cleanup(func() { s.Shutdown(); s.WaitForShutdown() })
	require.True(t, s.ReadyForConnections(10*time.Second), "the broker did not start")

	opts, err := runtime.NATSOptions("reconnect-test", "")
	require.NoError(t, err)
	nc, err := nats.Connect(s.ClientURL(), append(opts,
		nats.ReconnectWait(10*time.Millisecond), nats.ReconnectJitter(0, 0))...)
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	_, err = nc.Subscribe("echo", func(m *nats.Msg) { _ = m.Respond(m.Data) })
	require.NoError(t, err)
	require.NoError(t, nc.Flush())

	id, err := nc.GetClientID()
	require.NoError(t, err)
	d.refuse.Store(3)
	require.NoError(t, s.DisconnectClientByID(id))

	require.Eventually(t, func() bool {
		return nc.IsClosed() || (d.refused.Load() >= 3 && nc.IsConnected())
	}, 10*time.Second, 10*time.Millisecond, "the client neither came back nor gave up")
	require.False(t, nc.IsClosed(), "the client gave up after %d refused logins: %v", d.refused.Load(), nc.LastError())
	assert.GreaterOrEqual(t, d.refused.Load(), int32(2))

	reply, err := nc.Request("echo", []byte("still here"), 5*time.Second)
	require.NoError(t, err)
	assert.Equal(t, "still here", string(reply.Data))
}
