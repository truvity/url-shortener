package urls

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/truvity/quota"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/truvity/url-shortener/internal/audit/audittest"
	"github.com/truvity/url-shortener/internal/business/admission"
	"github.com/truvity/url-shortener/internal/business/store"
	v1 "github.com/truvity/url-shortener/internal/gen/urlshortener/v1"
	"github.com/truvity/url-shortener/internal/migration"
	"github.com/truvity/url-shortener/internal/pgtest"
)

// The id the counter is given, byte for byte: quota's library makes the same
// one, so these values do not change.
func TestTheCountedIDOfAnOperationAndItsContent(t *testing.T) {
	const id = "0190a0a0-0000-7000-8000-00000000000a"
	for _, c := range []struct{ key, longURL, want string }{
		{"", "https://example.com/a", "0190a0a0-0000-76c6-9d58-2e70582dc2a6"},
		{"", "https://example.com/b", "0190a0a0-0000-7599-b425-02a581cbe3c4"},
		{"a", "bc", "0190a0a0-0000-7b67-a1a0-1846ff7d6551"},
		{"ab", "c", "0190a0a0-0000-7876-88e5-c0aa8b65a68c"},
		{"k", "https://example.com/\u00e9", "0190a0a0-0000-7868-9d37-9b89a80ffead"},
	} {
		got := countedID(id, c.key, c.longURL)
		if got != c.want {
			t.Errorf("countedID(%q, %q) = %s, want %s", c.key, c.longURL, got, c.want)
		}
		if !admission.ValidOperationID(got) {
			t.Errorf("%s is not an id the counter takes", got)
		}
	}
}

// countingHandler is the handler over a real store and the real admission over
// quota's Memory counter, and a way to read how many links were counted.
func countingHandler(t *testing.T, srv *pgtest.Server, opts ...Option) (*Handler, func() int64) {
	t.Helper()
	ctx := context.Background()
	db := srv.NewDatabase(t)
	admin := db.Open(t, "")
	for _, role := range []string{"url_shortener_owner", "url_shortener_app"} {
		if _, err := admin.ExecContext(ctx, `DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '`+role+`') THEN CREATE ROLE `+role+` LOGIN; END IF; END $$`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := admin.ExecContext(ctx, `GRANT CREATE ON DATABASE `+db.Name+` TO url_shortener_owner`); err != nil {
		t.Fatal(err)
	}
	gdb, err := gorm.Open(postgres.New(postgres.Config{Conn: admin}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := migration.Run(ctx, quiet(), gdb, "url_shortener_owner", "url_shortener_app"); err != nil {
		t.Fatal(err)
	}
	client, err := store.NewClient(ctx, quiet(), gdb, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := admission.New(quota.NewMemory(), quota.NewMemoryLimits(), admission.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	h := New(quiet(), client, "urls", nil, append([]Option{WithAdmission(a)}, opts...)...)
	return h, func() int64 {
		s, err := a.Usage(ctx, admission.MeterLinksCreated)
		if err != nil {
			t.Fatal(err)
		}
		return s.Used
	}
}

// Through Create: one operation id counts for one link, the same key and
// long_url, however often it is sent.
func TestOneOperationIDCountsForOneLink(t *testing.T) {
	srv, err := pgtest.Start()
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	t.Cleanup(srv.Stop)

	send := func(h *Handler, id, longURL string) error {
		_, err := h.Create(context.Background(), connect.NewRequest(&v1.CreateRequest{LongUrl: longURL, OperationId: id}))
		return err
	}

	t.Run("the same id and content twice", func(t *testing.T) {
		h, used := countingHandler(t, srv)
		id := uuidV7At(time.Now(), 1)
		for range 2 {
			if err := send(h, id, "https://example.com/a"); err != nil {
				t.Fatal(err)
			}
		}
		if got := used(); got != 1 {
			t.Errorf("counted %d, want 1", got)
		}
	})

	t.Run("the same id with another long_url", func(t *testing.T) {
		h, used := countingHandler(t, srv)
		id := uuidV7At(time.Now(), 2)
		for _, longURL := range []string{"https://example.com/a", "https://example.com/b"} {
			if err := send(h, id, longURL); err != nil {
				t.Fatal(err)
			}
		}
		if got := used(); got != 2 {
			t.Errorf("counted %d, want 2", got)
		}
	})

	t.Run("a create that fails after admission, sent again", func(t *testing.T) {
		transport := &audittest.Transport{Fail: audittest.ErrDown}
		h, used := countingHandler(t, srv, WithAudit(audittest.New(t, transport, "urls")))
		id := uuidV7At(time.Now(), 3)
		if got := connect.CodeOf(send(h, id, "https://example.com/a")); got != connect.CodeUnavailable {
			t.Fatalf("with the record not written: %v, want unavailable", got)
		}
		if got := used(); got != 1 {
			t.Fatalf("after the failed create: counted %d, want 1", got)
		}
		transport.Fail = nil
		if err := send(h, id, "https://example.com/a"); err != nil {
			t.Fatal(err)
		}
		if got := used(); got != 1 {
			t.Errorf("counted %d, want 1", got)
		}
	})

	// Two inserts of one long_url can collide in the store, and that call
	// fails; what is held here is that the attempts count once between them.
	t.Run("the same id and content at once", func(t *testing.T) {
		h, used := countingHandler(t, srv)
		id := uuidV7At(time.Now(), 4)
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		start := make(chan struct{})
		for range cap(errs) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs <- send(h, id, "https://example.com/a")
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		served := 0
		for err := range errs {
			if err == nil {
				served++
			} else {
				t.Logf("one of the attempts: %v", err)
			}
		}
		if served == 0 {
			t.Error("no attempt was served")
		}
		if got := used(); got != 1 {
			t.Errorf("counted %d, want 1", got)
		}
	})
}
