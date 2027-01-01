package urls

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"connectrpc.com/connect"
	"gorm.io/gorm"

	"github.com/truvity/url-shortener/internal/audit/audittest"
	"github.com/truvity/url-shortener/internal/business/store"
	v1 "github.com/truvity/url-shortener/internal/gen/urlshortener/v1"
	"github.com/truvity/url-shortener/internal/pgtest"
)

const (
	contended = "https://example.com/contended"
	winnerKey = "winner00"
)

// The units of work a Create of a new long_url runs in the store, in order:
// the look by long_url, the look at the key (the one asked for or the one
// drawn), the insert. The store's Retry sees each, so a test can act between
// two of them.
const (
	beforeKeyLook = 2
	beforeInsert  = 3
)

// Another call creates the same long_url while a Create is on its way.
func TestACreateThatLosesARaceIsGivenTheLinkThatExists(t *testing.T) {
	srv, err := pgtest.Start()
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	t.Cleanup(srv.Stop)

	// committed: the winner is done before the loser's unit starts. Otherwise
	// the winner has inserted and not committed, so the loser finds nothing,
	// inserts too and meets the unique constraint.
	for _, c := range []struct {
		name      string
		at        int
		committed bool
		key       string
		longURL   string // the winner's
		want      connect.Code
	}{
		{"committed before the insert", beforeInsert, true, "", contended, 0},
		{"committed before the insert, the same key asked for", beforeInsert, true, winnerKey, contended, 0},
		{"committed before the insert, another key asked for", beforeInsert, true, "loser000", contended, connect.CodeAlreadyExists},
		{"committed before the look at the key", beforeKeyLook, true, winnerKey, contended, 0},
		{"both inserting", beforeInsert, false, "", contended, 0},
		{"both inserting, the same key asked for", beforeInsert, false, winnerKey, contended, 0},
		{"both inserting, another key asked for", beforeInsert, false, "loser000", contended, connect.CodeAlreadyExists},
		// A key taken by another long_url in the same instant is not this
		// race: it stays the store's error.
		{"both inserting, the key taken for another long_url", beforeInsert, false, winnerKey, "https://example.com/other", connect.CodeInternal},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			db := migratedDB(t, srv)
			other, err := store.NewClient(ctx, quiet(), db, nil)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			win := func() {
				if c.committed {
					done <- other.PutURL(ctx, winnerKey, c.longURL, nil)
					return
				}
				inserted := make(chan struct{})
				go func() {
					_, err := other.PutURLThen(ctx, winnerKey, c.longURL, nil, func(context.Context) error {
						close(inserted)
						return waitForALockWait(ctx, db)
					})
					done <- err
				}()
				select {
				case <-inserted:
				case err := <-done:
					t.Errorf("the winner did not insert: %v", err)
					done <- err
				}
			}
			units := 0
			client, err := store.NewClient(ctx, quiet(), db, func(ctx context.Context, fn func(context.Context) error) error {
				if units++; units == c.at {
					win()
				}
				return fn(ctx)
			})
			if err != nil {
				t.Fatal(err)
			}
			transport := &audittest.Transport{}
			h := New(quiet(), client, "urls", nil, WithAudit(audittest.New(t, transport, "urls")))

			res, err := h.Create(ctx, connect.NewRequest(&v1.CreateRequest{LongUrl: contended, Key: c.key}))
			if werr := <-done; werr != nil {
				t.Fatalf("the winner: %v", werr)
			}

			if c.want != 0 {
				if got := connect.CodeOf(err); err == nil || got != c.want {
					t.Fatalf("got %v, want %v", err, c.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := res.Msg.GetUrl().GetKey(); got != winnerKey {
				t.Errorf("answered with key %q, want %q", got, winnerKey)
			}
			messages := transport.Messages(t)
			if len(messages) != 1 {
				t.Fatalf("%d records, want 1", len(messages))
			}
			if messages[0].Object()["reused"] != true || !bytes.Contains(messages[0].Raw, []byte(winnerKey)) {
				t.Errorf("the record does not say that %q was reused: %s", winnerKey, messages[0].Raw)
			}
		})
	}
}

// The limit counts attempts: two creates of one new long_url that are two
// operations are both counted, though one link comes of them. A create of it
// afterwards asks the counter nothing.
func TestTheLimitCountsEachCreateThatRacesForOneLink(t *testing.T) {
	srv, err := pgtest.Start()
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	t.Cleanup(srv.Stop)

	ctx := context.Background()
	db := migratedDB(t, srv)
	var win func()
	units := 0
	client, err := store.NewClient(ctx, quiet(), db, func(ctx context.Context, fn func(context.Context) error) error {
		if units++; units == beforeInsert {
			win()
		}
		return fn(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	loser, used := countingHandlerOver(t, client)
	other, err := store.NewClient(ctx, quiet(), db, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The same counter, and no hook in its store.
	winner := New(quiet(), other, "urls", nil, WithAdmission(loser.admit))

	send := func(h *Handler, tail uint16) string {
		t.Helper()
		res, err := h.Create(ctx, connect.NewRequest(&v1.CreateRequest{LongUrl: contended, OperationId: uuidV7At(time.Now(), tail)}))
		if err != nil {
			t.Fatal(err)
		}
		return res.Msg.GetUrl().GetKey()
	}
	var first string
	win = func() { first = send(winner, 1) }
	second := send(loser, 2)

	if first == "" || second != first {
		t.Errorf("served with %q and %q, want one key", first, second)
	}
	var rows int64
	if err := db.Raw(`SELECT count(*) FROM urls.urls`).Scan(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Errorf("%d rows, want 1", rows)
	}
	if got := used(); got != 2 {
		t.Errorf("counted %d, want 2", got)
	}
	if got := send(winner, 3); got != first {
		t.Errorf("served with %q afterwards, want %q", got, first)
	}
	if got := used(); got != 2 {
		t.Errorf("counted %d after a create of the link that exists, want 2", got)
	}
}

// waitForALockWait returns once another session of this database waits for a
// lock: here, an insert waiting for the transaction that holds the same row.
func waitForALockWait(ctx context.Context, db *gorm.DB) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		var n int
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return nil
		}
		time.Sleep(5 * time.Millisecond)
	}
}
