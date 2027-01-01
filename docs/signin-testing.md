# Testing sign-in on a deployed site

For an installation whose platform puts a sign-in in front of the page (the
chart renders none). The tests in `e2e/signin` sign in as a **test identity**:
a made-up person of a test identity provider that exists in development only.
The provider records who is really behind it.

## Run it

```sh
gh workflow run signin-devel.yaml                    # everything, in CI
SIGNIN_SITE_URL=https://... just signin-test         # the signed-out checks, from a laptop
```

A laptop holds no token for the test identity provider, so the tests that sign
in are skipped there. The job also runs once a day.

## What is checked

| Check | Test |
|---|---|
| Signed out: the page redirects, the API and `whoami` answer 401 | `TestSignedOutIsRefused` |
| Each offered sign-in choice sends the browser to its issuer | `TestEverySignInChoiceStarts` |
| Sign in; name and e-mail; create, list, open and retire a link | `TestSignInShowsWhoAndManagesALink` |
| Sign out: the old cookie is dead and signing in again is not silent | `TestSignOutEndsTheSession` |
| An identity the provider does not have gets no session | `TestAnUnknownIdentityIsRefused` |

Not checked: what the page draws (no JavaScript runs), and one person seeing
another's links (the app has no per-person data: everybody signed in sees every
link).

## The variables

Repository variables; the platform's runbook has their values.

| Variable | What |
|---|---|
| `SIGNIN_SITE_URL` | The site under test. Unset: the job is skipped |
| `SIGNIN_ISSUER_ID` | The id of the sign-in choice whose realm offers the test identity provider |
| `SIGNIN_OFFERED_IDS` | Every sign-in choice the site offers, comma separated |
| `SIGNIN_REALM_URL` | The issuer URL of that choice |
| `SIGNIN_BROKER` | The realm's alias of the test identity provider |
| `SIGNIN_WARMUP_CLIENT`, `SIGNIN_WARMUP_REDIRECT` | A public client of the realm that accepts a provider hint, and its redirect URI |
| `SIGNIN_IDP_URL`, `SIGNIN_AUDIENCE` | The test identity provider, and the audience of its token |
| `SIGNIN_IDENTITY` | The test identity, `staff` by default |
| `SIGNIN_EXPECT_HEADER` | `true` once the installation shows who is signed in (`web.account`) |

## By hand, in a browser

1. Open, in the browser you will test with, the realm's authorization address
   of the public client above with the provider hint (the runbook has the
   whole link).
2. Sign in at the access issuer as yourself if asked, then pick a test
   identity. The browser ends on an address nothing answers on. That is
   expected.
3. Open the site and take the sign-in choice of that realm. You are the test
   identity.
4. To finish, use "Sign out". Signing out ends the realm's session; the test
   identity provider remembers you for up to an hour.
