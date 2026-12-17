package main

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/truvity/url-shortener/internal/gen/urlshortener/v1"
	"github.com/truvity/url-shortener/internal/gen/urlshortener/v1/urlshortenerv1connect"
)

// countingUrls is a urls service whose click count for any key follows a
// script: script[i] is what the i-th read answers, and the last entry is
// held from then on. It stands for the urls service plus a consumer
// counting (or miscounting) the clicks.
type countingUrls struct {
	urlshortenerv1connect.UrlsServiceClient

	script []int64
	reads  atomic.Int64
}

func (c *countingUrls) Get(context.Context, *connect.Request[v1.GetRequest]) (*connect.Response[v1.GetResponse], error) {
	i := int(c.reads.Add(1)) - 1
	if i >= len(c.script) {
		i = len(c.script) - 1
	}
	return connect.NewResponse(&v1.GetResponse{Url: &v1.Url{ClickCount: c.script[i]}}), nil
}

func proberOver(script ...int64) *prober {
	return &prober{
		urls:           &countingUrls{script: script},
		statPatience:   200 * time.Millisecond,
		statPollPeriod: 5 * time.Millisecond,
		statSettle:     100 * time.Millisecond,
	}
}

func TestStatPassesWhenTheCountGoesUpByExactlyOne(t *testing.T) {
	// 0 while the consumer works, then 1 and it STAYS 1 through the hold.
	if _, err := proberOver(0, 0, 1).waitForOneClick(context.Background(), "k"); err != nil {
		t.Fatalf("a click counted once failed the journey: %v", err)
	}
}

func TestStatFailsWhenTheCountNeverMoves(t *testing.T) {
	_, err := proberOver(0).waitForOneClick(context.Background(), "k")
	if err == nil || !strings.Contains(err.Error(), "want exactly 1") {
		t.Fatalf("a counter that never moved passed the journey, err = %v", err)
	}
}

func TestStatFailsWhenTheClickIsCountedAgainAfterTheFirstRead(t *testing.T) {
	// The redelivery case: 1 at the first look, then 2 (and later 5).
	for _, script := range [][]int64{{0, 1, 1, 2}, {0, 1, 5}} {
		_, err := proberOver(script...).waitForOneClick(context.Background(), "k")
		if err == nil || !strings.Contains(err.Error(), "more than once") {
			t.Errorf("script %v: a click counted more than once passed the journey, err = %v", script, err)
		}
	}
}

func TestStatFailsAtOnceWhenTheCountOvershootsBeforeItEverReadsOne(t *testing.T) {
	_, err := proberOver(0, 2).waitForOneClick(context.Background(), "k")
	if err == nil || !strings.Contains(err.Error(), "click_count is 2") {
		t.Fatalf("an overshoot passed the journey, err = %v", err)
	}
}

func TestStatHoldCanBeTurnedOff(t *testing.T) {
	p := proberOver(1, 2)
	p.statSettle = 0
	if _, err := p.waitForOneClick(context.Background(), "k"); err != nil {
		t.Fatalf("statSettle 0 still held: %v", err)
	}
}

// creatingUrls keeps the Create requests it is sent.
type creatingUrls struct {
	urlshortenerv1connect.UrlsServiceClient

	got []*v1.CreateRequest
}

func (c *creatingUrls) Create(_ context.Context, req *connect.Request[v1.CreateRequest]) (*connect.Response[v1.CreateResponse], error) {
	c.got = append(c.got, req.Msg)
	return connect.NewResponse(&v1.CreateResponse{Url: &v1.Url{Key: "abcd1234", LongUrl: req.Msg.GetLongUrl()}}), nil
}

// Every link the prober creates expires LinkLifetime after it is made, so the
// audit sample of the links stored (live and unexpired) drops it within one
// hourly sample: the prober is never metered, its links included.
func TestTheProbersLinksExpire(t *testing.T) {
	urls := &creatingUrls{}
	p := &prober{urls: urls}
	before := time.Now()
	key, err := p.create(context.Background(), "https://example.com/probe-x")
	if err != nil {
		t.Fatal(err)
	}
	if key != "abcd1234" || len(urls.got) != 1 {
		t.Fatalf("key %q after %d creates", key, len(urls.got))
	}
	expires := urls.got[0].GetExpiresAt()
	if expires == nil {
		t.Fatal("the prober created a link that never expires")
	}
	at := expires.AsTime()
	if at.Before(before.Add(LinkLifetime)) || at.After(time.Now().Add(LinkLifetime)) {
		t.Errorf("expires_at %v, want %v after the create", at, LinkLifetime)
	}
	if LinkLifetime > 10*time.Minute {
		t.Errorf("LinkLifetime %v: a prober link must expire within one hourly sample, and soon", LinkLifetime)
	}
}
