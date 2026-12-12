package suite

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/truvity/url-shortener/e2e/journey"
)

// TestSettingAndClearingTheCustomersLimit: the limit an operator sets through
// the admin endpoint is the one the next create meets, and deleting it puts
// the plan's default back.
//
// The lane counts against its OWN customer (its name), so no other lane or
// the installation's is touched, and the test restores the default when it
// ends however it ends.
//
// It needs a lane installed with quota counting AND the admin endpoints:
// E2E_QUOTA_MODE=on and E2E_ADMIN=on (see docs/integration-testing.md). Any
// other lane skips it, which is every lane the workflow installs until the
// repository variables say otherwise.
func TestSettingAndClearingTheCustomersLimit(t *testing.T) {
	if shared.quotaMode != "on" || !shared.admin {
		t.Skipf("the lane was not installed with E2E_QUOTA_MODE=on and E2E_ADMIN=on (quota %q, admin %t)", shared.quotaMode, shared.admin)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	client := httpClient(true)
	meter := journey.MeterLinksCreated

	// Whatever happens, the lane's customer is left on the plan's default. A
	// fresh context: the test's own may be the thing that ran out.
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()

		if err := journey.DeleteLimitViaWeb(cleanup, client, shared.base, meter); err != nil {
			t.Errorf("restore the default limit: %v", err)
		}
	})

	// The other tests of this run created links against the same customer, so
	// the room left is not the plan's: a limit of one MORE than what is used
	// admits exactly one new link. (Used is approximate by contract; on a lane
	// of its own, counted once per new link and read just before, it is exact
	// enough, and a miss shows as the first create failing, named below.)
	before, err := journey.GetLimitViaWeb(ctx, client, shared.base, meter)
	if err != nil {
		t.Fatalf("read the standing before: %v", err)
	}

	if before.Source != "default" {
		t.Fatalf("the lane starts with a stored limit (%+v): a leftover of another run", before)
	}

	ceiling := before.Used + 1

	if err := journey.SetLimitViaWeb(ctx, client, shared.base, meter, ceiling); err != nil {
		t.Fatalf("set the limit to %d: %v", ceiling, err)
	}

	after, err := journey.GetLimitViaWeb(ctx, client, shared.base, meter)
	if err != nil {
		t.Fatalf("read the standing after the change: %v", err)
	}

	if after.Source != "stored" || after.Ceiling != ceiling {
		t.Fatalf("after setting %d the standing is %+v, wanted the stored ceiling %d", ceiling, after, ceiling)
	}

	if _, err := journey.CreateViaWeb(ctx, client, shared.base, testLongURL(t)); err != nil {
		t.Fatalf("the first create under a limit with room for one (used %d, ceiling %d): %v", before.Used, ceiling, err)
	}

	// The second is a NEW link, which costs another unit: refused with 402,
	// and with when to come back.
	_, err = journey.CreateViaWeb(ctx, client, shared.base, testLongURL(t))

	refused, ok := journey.IsStatus(err, http.StatusPaymentRequired)
	if !ok {
		t.Fatalf("the second create at the ceiling: %v, wanted a 402", err)
	}

	if when, perr := http.ParseTime(refused.RetryAfter); perr != nil || !when.After(time.Now()) {
		t.Errorf("the 402 carries Retry-After %q, wanted an HTTP date in the future (%v)", refused.RetryAfter, perr)
	}

	// Back to the plan's default: the limit is gone and a new link fits.
	if err := journey.DeleteLimitViaWeb(ctx, client, shared.base, meter); err != nil {
		t.Fatalf("delete the limit: %v", err)
	}

	restored, err := journey.GetLimitViaWeb(ctx, client, shared.base, meter)
	if err != nil {
		t.Fatalf("read the standing after the delete: %v", err)
	}

	if restored.Source != "default" || restored.Ceiling <= restored.Used {
		t.Fatalf("after the delete the standing is %+v, wanted the plan's default with room", restored)
	}

	if _, err := journey.CreateViaWeb(ctx, client, shared.base, testLongURL(t)); err != nil {
		t.Fatalf("create after the delete: %v", err)
	}
}

// TestAdminEndpointsAreRefusedWhenTheAdminRuleIsNotInFront is the negative
// side, for a lane that was NOT installed with the admin endpoints: the
// public host answers GET /api/admin/quota with a refusal, even for a caller
// that writes the route marker itself.
//
// What a marker forged by the caller can be shown to do is bounded by what
// the test can see. On the admin path the gateway's admin rule SETS the
// marker, replacing whatever the caller sent, so a forged one is no more
// than the real one there, and a test cannot tell them apart without knowing
// the platform's gateway. What it can see without knowing it is the lane
// where the admin rule does not exist (the chart renders it only with
// `web.admin.enabled`): there the path falls to the site's rule, which
// removes the marker, and the front end's own switch is off. Both say no, and
// a 200 here would mean the endpoint answers without the rule in front of it.
//
// A lane installed with E2E_ADMIN=on skips: the rule IS in front.
func TestAdminEndpointsAreRefusedWhenTheAdminRuleIsNotInFront(t *testing.T) {
	if shared.admin {
		t.Skip("the lane was installed with E2E_ADMIN=on: the admin rule is in front of the endpoint")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, shared.base+journey.AdminQuotaPath, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	// The forgery: this is the one place in the suite that writes the marker,
	// on purpose, to show it is worth nothing outside the admin rule. The
	// journeys never do.
	req.Header.Set("x-urlshortener-route", "admin")

	resp, err := httpClient(false).Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET %s with a forged route marker, no admin rule in front: %d, wanted 403 (or 401)", journey.AdminQuotaPath, resp.StatusCode)
	}
}
