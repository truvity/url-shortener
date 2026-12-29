package peerauth_test

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/truvity/url-shortener/internal/gen/urlshortener/v1"
	"github.com/truvity/url-shortener/internal/gen/urlshortener/v1/urlshortenerv1connect"
	"github.com/truvity/url-shortener/internal/peerauth"
	"github.com/truvity/url-shortener/internal/peerauth/peerauthtest"
	"github.com/truvity/url-shortener/internal/workloadtoken"
)

const ns = "shop"

var web = peerauth.Peer{Namespace: ns, ServiceAccount: "shop-web"}

type meta struct {
	urlshortenerv1connect.UnimplementedMetaServiceHandler
}

func (meta) GetVersion(context.Context, *connect.Request[v1.GetVersionRequest]) (*connect.Response[v1.GetVersionResponse], error) {
	return connect.NewResponse(&v1.GetVersionResponse{Component: "ok"}), nil
}

// serve mounts a service behind Identify and an Interceptor admitting allowed.
func serve(t *testing.T, a *peerauthtest.Authority, allowed []peerauth.Peer, log *slog.Logger) *httptest.Server {
	t.Helper()
	path, h := urlshortenerv1connect.NewMetaServiceHandler(meta{}, connect.WithInterceptors(peerauth.Interceptor(allowed, log)))
	mux := http.NewServeMux()
	mux.Handle(path, peerauth.Identify(peerauthtest.TrustDomain)(h))
	return a.Server(mux)
}

func call(t *testing.T, srv *httptest.Server, c *http.Client, opts ...connect.ClientOption) error {
	t.Helper()
	client := urlshortenerv1connect.NewMetaServiceClient(c, srv.URL, opts...)
	_, err := client.GetVersion(context.Background(), connect.NewRequest(&v1.GetVersionRequest{}))
	return err
}

// The peer the list names is served; the other peers of the same listener,
// with certificates the listener verifies, are refused.
func TestOnlyTheNamedPeerIsAdmitted(t *testing.T) {
	a := peerauthtest.New(t)
	srv := serve(t, a, []peerauth.Peer{web}, slog.New(slog.DiscardHandler))

	if err := call(t, srv, a.Client(a.Identity(ns, "shop-web"))); err != nil {
		t.Errorf("web = %v, want it admitted", err)
	}
	for _, sa := range []string{"shop-stat", "shop-prober", "shop-urls"} {
		err := call(t, srv, a.Client(a.Identity(ns, sa)))
		if got := connect.CodeOf(err); got != connect.CodePermissionDenied {
			t.Errorf("%s = %v, want permission_denied", sa, err)
		}
	}
	// The account name alone is not the identity: the namespace is part of it.
	if got := connect.CodeOf(call(t, srv, a.Client(a.Identity("elsewhere", "shop-web")))); got != connect.CodePermissionDenied {
		t.Errorf("web of another namespace = %v, want permission_denied", got)
	}
}

// The same refusal in gRPC and gRPC-Web, which is what the web component and a
// grpcurl speak.
func TestTheRefusalIsPermissionDeniedInEveryProtocol(t *testing.T) {
	a := peerauthtest.New(t)
	srv := serve(t, a, []peerauth.Peer{web}, slog.New(slog.DiscardHandler))
	stat := a.Client(a.Identity(ns, "shop-stat"))
	for name, opt := range map[string]connect.ClientOption{"grpc": connect.WithGRPC(), "grpc-web": connect.WithGRPCWeb()} {
		if got := connect.CodeOf(call(t, srv, stat, opt)); got != connect.CodePermissionDenied {
			t.Errorf("%s: stat = %v, want permission_denied", name, got)
		}
	}
	if err := call(t, srv, a.Client(a.Identity(ns, "shop-web")), connect.WithGRPC()); err != nil {
		t.Errorf("grpc: web = %v, want it admitted", err)
	}
}

// Nothing the caller writes counts as an identity: a header naming web does not
// make stat web.
func TestAHeaderDoesNotMakeACallerAnotherPeer(t *testing.T) {
	a := peerauthtest.New(t)
	srv := serve(t, a, []peerauth.Peer{web}, slog.New(slog.DiscardHandler))
	client := urlshortenerv1connect.NewMetaServiceClient(a.Client(a.Identity(ns, "shop-stat")), srv.URL,
		connect.WithInterceptors(connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
			return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
				for _, h := range []string{"X-Forwarded-Client-Cert", "X-Peer", "X-Spiffe-Id", "Authorization"} {
					req.Header().Set(h, "spiffe://"+peerauthtest.TrustDomain+"/ns/"+ns+"/sa/shop-web")
				}
				return next(ctx, req)
			}
		})))
	_, err := client.GetVersion(context.Background(), connect.NewRequest(&v1.GetVersionRequest{}))
	if got := connect.CodeOf(err); got != connect.CodePermissionDenied {
		t.Errorf("stat with web's name in headers = %v, want permission_denied", err)
	}
}

// A certificate the listener would verify but that is not a usable identity is
// refused, and the log says why while the caller is told nothing of it.
func TestACertificateThatIsNotAWorkloadIdentityIsRefused(t *testing.T) {
	a := peerauthtest.New(t)
	var logged strings.Builder
	srv := serve(t, a, []peerauth.Peer{web}, slog.New(slog.NewTextHandler(&logged, nil)))

	cases := map[string]tls.Certificate{
		"another trust domain": a.Issue("spiffe://other.test/ns/" + ns + "/sa/shop-web"),
		"no uri":               a.Issue(),
		"two uris": a.Issue("spiffe://"+peerauthtest.TrustDomain+"/ns/"+ns+"/sa/shop-web",
			"spiffe://"+peerauthtest.TrustDomain+"/ns/"+ns+"/sa/shop-stat"),
		"not spiffe":    a.Issue("https://" + peerauthtest.TrustDomain + "/ns/" + ns + "/sa/shop-web"),
		"short path":    a.Issue("spiffe://" + peerauthtest.TrustDomain + "/ns/" + ns),
		"empty account": a.Issue("spiffe://" + peerauthtest.TrustDomain + "/ns/" + ns + "/sa/"),
	}
	for name, cert := range cases {
		err := call(t, srv, a.Client(cert))
		if got := connect.CodeOf(err); got != connect.CodePermissionDenied {
			t.Errorf("%s = %v, want permission_denied", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "trust domain") {
			t.Errorf("%s: the caller was told why: %v", name, err)
		}
	}
	if !strings.Contains(logged.String(), "no usable peer identity") {
		t.Errorf("the log does not say why a peer was refused:\n%s", logged.String())
	}
}

// Without a verified certificate there is no peer: a cleartext connection is
// refused, even for a caller that claims to be web.
func TestACleartextConnectionIsRefused(t *testing.T) {
	path, h := urlshortenerv1connect.NewMetaServiceHandler(meta{},
		connect.WithInterceptors(peerauth.Interceptor([]peerauth.Peer{web}, slog.New(slog.DiscardHandler))))
	mux := http.NewServeMux()
	mux.Handle(path, peerauth.Identify(peerauthtest.TrustDomain)(h))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	if got := connect.CodeOf(call(t, srv, srv.Client())); got != connect.CodePermissionDenied {
		t.Errorf("cleartext = %v, want permission_denied", got)
	}
}

// The interceptor alone, without the middleware that reads the identity, admits
// no one: forgetting one half fails closed.
func TestWithoutTheMiddlewareNoOneIsAdmitted(t *testing.T) {
	a := peerauthtest.New(t)
	path, h := urlshortenerv1connect.NewMetaServiceHandler(meta{},
		connect.WithInterceptors(peerauth.Interceptor([]peerauth.Peer{web}, slog.New(slog.DiscardHandler))))
	mux := http.NewServeMux()
	mux.Handle(path, h)
	srv := a.Server(mux)

	if got := connect.CodeOf(call(t, srv, a.Client(a.Identity(ns, "shop-web")))); got != connect.CodePermissionDenied {
		t.Errorf("web without the middleware = %v, want permission_denied", got)
	}
}

// Without TLS the caller is the one the workload token's guard verified, and it
// is admitted by its issuer AND its subject.
func TestWithoutTLSTheVerifiedTokenDecides(t *testing.T) {
	const issuer = "https://issuer.example.com"
	granted := peerauth.Caller{Issuer: issuer, Subject: "system:serviceaccount:shop:shop-web"}
	for name, tc := range map[string]struct {
		caller  *peerauth.Caller
		callers []peerauth.Caller
		ok      bool
	}{
		"the caller":            {&granted, []peerauth.Caller{granted}, true},
		"the subject elsewhere": {&peerauth.Caller{Issuer: "https://other.example.com", Subject: granted.Subject}, []peerauth.Caller{granted}, false},
		"another subject":       {&peerauth.Caller{Issuer: issuer, Subject: "system:serviceaccount:shop:shop-stat"}, []peerauth.Caller{granted}, false},
		"nobody verified":       {nil, []peerauth.Caller{granted}, false},
		"nobody granted":        {&granted, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			// `limits.peers` names the same account: it says nothing here.
			path, h := urlshortenerv1connect.NewMetaServiceHandler(meta{},
				connect.WithInterceptors(peerauth.Interceptor([]peerauth.Peer{web}, slog.New(slog.DiscardHandler), tc.callers...)))
			identify := peerauth.Identify(peerauthtest.TrustDomain)(h)
			mux := http.NewServeMux()
			mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
				if tc.caller != nil {
					r = r.WithContext(workloadtoken.WithCaller(r.Context(), *tc.caller))
				}
				identify.ServeHTTP(w, r)
			})
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)

			err := call(t, srv, srv.Client())
			if tc.ok && err != nil {
				t.Errorf("%v, want it admitted", err)
			}
			if !tc.ok && connect.CodeOf(err) != connect.CodePermissionDenied {
				t.Errorf("%v, want permission_denied", err)
			}
		})
	}
}

// Over TLS the certificate decides alone, whatever a token says: a token does
// not add a caller to a listener that `limits.peers` closed to it.
func TestOverTLSATokenDecidesNothing(t *testing.T) {
	a := peerauthtest.New(t)
	granted := peerauth.Caller{Issuer: "https://issuer.example.com", Subject: "system:serviceaccount:shop:shop-web"}
	path, h := urlshortenerv1connect.NewMetaServiceHandler(meta{},
		connect.WithInterceptors(peerauth.Interceptor([]peerauth.Peer{web}, slog.New(slog.DiscardHandler), granted)))
	identify := peerauth.Identify(peerauthtest.TrustDomain)(h)
	mux := http.NewServeMux()
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		identify.ServeHTTP(w, r.WithContext(workloadtoken.WithCaller(r.Context(), granted)))
	})
	srv := a.Server(mux)
	if got := connect.CodeOf(call(t, srv, a.Client(a.Identity(ns, "shop-stat")))); got != connect.CodePermissionDenied {
		t.Errorf("stat's certificate with web's token = %v, want permission_denied", got)
	}
}

// An empty list admits no one.
func TestAnEmptyListAdmitsNoOne(t *testing.T) {
	a := peerauthtest.New(t)
	srv := serve(t, a, nil, slog.New(slog.DiscardHandler))
	if got := connect.CodeOf(call(t, srv, a.Client(a.Identity(ns, "shop-web")))); got != connect.CodePermissionDenied {
		t.Errorf("web against an empty list = %v, want permission_denied", got)
	}
}
