package agy

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func testClient(f roundTripFunc) *Client {
	return &Client{
		httpClient:   &http.Client{Transport: allowedTransport{next: f}, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }},
		now:          func() time.Time { return time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC) },
		clientSecret: "test-only-client-secret",
	}
}

func TestAuthorizationBindsPKCEAndAntigravityParameters(t *testing.T) {
	a, err := GenerateAuthorization()
	if err != nil {
		t.Fatal(err)
	}
	b, err := GenerateAuthorization()
	if err != nil {
		t.Fatal(err)
	}
	if a.State == b.State || a.Verifier == b.Verifier || a.State == a.Verifier {
		t.Fatal("random state and verifier were reused")
	}
	if !verifierPattern.MatchString(a.Verifier) {
		t.Fatal("invalid verifier")
	}
	u, err := url.Parse(a.URL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	h := sha256.Sum256([]byte(a.Verifier))
	for k, want := range map[string]string{
		"client_id": ClientID, "redirect_uri": RedirectURI, "scope": Scopes,
		"response_type": "code", "state": a.State, "code_challenge_method": "S256",
		"code_challenge": base64.RawURLEncoding.EncodeToString(h[:]),
		"access_type":    "offline", "prompt": "consent", "include_granted_scopes": "true",
	} {
		if q.Get(k) != want {
			t.Errorf("unexpected %s", k)
		}
	}
	if q.Has("client_secret") || q.Has("code_verifier") {
		t.Fatal("authorization URL exposed a secret")
	}
}

func TestExchangeUsesFormThenAuthenticatedIdentityAndActualExpiry(t *testing.T) {
	a, _ := GenerateAuthorization()
	calls := 0
	c := testClient(func(r *http.Request) (*http.Response, error) {
		calls++
		switch calls {
		case 1:
			if r.Method != "POST" || r.URL.String() != TokenURL || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
				t.Fatal("wrong token request")
			}
			if r.GetBody != nil || r.Header.Get("Idempotency-Key") != "" || r.Header.Get("X-Idempotency-Key") != "" {
				t.Fatal("single-use code request must not be replayable")
			}
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			for k, want := range map[string]string{"client_id": ClientID, "client_secret": "test-only-client-secret", "code": "test-code", "code_verifier": a.Verifier, "redirect_uri": RedirectURI, "grant_type": "authorization_code"} {
				if r.PostForm.Get(k) != want {
					t.Errorf("wrong token field %s", k)
				}
			}
			return reply(200, `{"access_token":"test-access","refresh_token":"test-refresh","expires_in":3600,"token_type":"Bearer"}`), nil
		case 2:
			if r.Method != "GET" || r.URL.String() != UserInfoURL || r.Header.Get("Authorization") != "Bearer test-access" {
				t.Fatal("wrong identity request")
			}
			return reply(200, `{"email":"PERSON@example.com","verified_email":true}`), nil
		default:
			t.Fatal("unexpected business or retry request")
			return nil, errors.New("unreachable")
		}
	})
	got, err := c.Exchange(context.Background(), "test-code", a.Verifier)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || got.Email != "person@example.com" || got.AuthJSON["id_token_email"] != got.Email || got.AuthJSON["auth_method"] != "consumer" {
		t.Fatal("wrong credentials envelope")
	}
	token := got.AuthJSON["token"].(map[string]any)
	if token["expiry"] != "2026-12-10T04:00:00Z" {
		t.Fatalf("expiry must be actual expiry, got %v", token["expiry"])
	}
	if token["access_token"] != "test-access" || token["refresh_token"] != "test-refresh" {
		t.Fatal("tokens missing")
	}
	if _, ok := got.AuthJSON["proxy_url"]; ok {
		t.Fatal("proxy belongs in submission envelope")
	}
}

func TestExchangeRejectsMissingRefreshTokenAndInvalidExpiry(t *testing.T) {
	a, _ := GenerateAuthorization()
	for _, body := range []string{
		`{"access_token":"test-access","expires_in":3600}`,
		`{"access_token":"test-access","refresh_token":"test-refresh","expires_in":0}`,
		`{"access_token":"test-access","refresh_token":"test-refresh","expires_in":999999999999}`,
		`{"access_token":"test-access","refresh_token":"test-refresh","expires_in":3600,"token_type":"Other"}`,
		`{"access_token":"test-access\r\nInjected: true","refresh_token":"test-refresh","expires_in":3600}`,
	} {
		calls := 0
		c := testClient(func(r *http.Request) (*http.Response, error) { calls++; return reply(200, body), nil })
		got, err := c.Exchange(context.Background(), "test-code", a.Verifier)
		if err == nil || got.AuthJSON != nil || calls != 1 {
			t.Fatal("invalid credentials should fail before userinfo")
		}
	}
}

func TestExchangeRejectsInvalidCallbackBeforeNetwork(t *testing.T) {
	c := testClient(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid callback reached network")
		return nil, errors.New("unreachable")
	})
	for _, input := range []struct{ code, verifier string }{{"", strings.Repeat("v", 43)}, {"code\r\nprivate", strings.Repeat("v", 43)}, {"code", "short"}, {"code", strings.Repeat("x", 129)}} {
		if _, err := c.Exchange(context.Background(), input.code, input.verifier); err == nil {
			t.Fatal("invalid callback accepted")
		}
	}
}

func TestExchangeDoesNotRetryOrExposeUpstreamSecrets(t *testing.T) {
	a, _ := GenerateAuthorization()
	for _, status := range []int{400, 403, 429, 500, 302} {
		calls := 0
		c := testClient(func(r *http.Request) (*http.Response, error) {
			calls++
			resp := reply(status, `{"error_description":"private-code private-token private-proxy-password"}`)
			resp.Header.Set("Location", "https://untrusted.example/steal")
			return resp, nil
		})
		_, err := c.Exchange(context.Background(), "test-code", a.Verifier)
		var failure *Error
		if !errors.As(err, &failure) || failure.HTTPStatus != status || calls != 1 {
			t.Fatal("token errors must be classified without retry or redirect")
		}
		if strings.Contains(err.Error(), "private-") {
			t.Fatal("upstream secret leaked")
		}
	}
	c := testClient(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("socks5://user:private-password@proxy.example")
	})
	_, err := c.Exchange(context.Background(), "test-code", a.Verifier)
	if err == nil || strings.Contains(err.Error(), "private-password") || strings.Contains(err.Error(), "proxy.example") {
		t.Fatal("transport error leaked proxy credentials")
	}
}

func TestExchangeRequiresIdentityAndLimitsResponseSize(t *testing.T) {
	a, _ := GenerateAuthorization()
	for _, body := range []string{`{}`, `{"email":"Display <person@example.com>"}`, `{"email":"wrong"}`, strings.Repeat("x", maxResponseBody+1)} {
		c := testClient(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() == TokenURL {
				return reply(200, `{"access_token":"test-access","refresh_token":"test-refresh","expires_in":3600}`), nil
			}
			return reply(200, body), nil
		})
		got, err := c.Exchange(context.Background(), "test-code", a.Verifier)
		if err == nil || got.AuthJSON != nil {
			t.Fatal("invalid user identity must not produce credentials")
		}
	}
}

func TestProxyCheckUsesOnlyFixedTargetAndRequiresPublicExit(t *testing.T) {
	for _, ip := range []string{"8.8.8.8", "127.0.0.1", "169.254.169.254"} {
		c := testClient(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != proxyCheckURL || r.Header.Get("Authorization") != "" {
				t.Fatal("unexpected IP-check target or credentials")
			}
			return reply(200, `{"ip":"`+ip+`"}`), nil
		})
		got, err := c.TestProxy(context.Background())
		if ip == "8.8.8.8" {
			if err != nil || !got.OK || got.IP != ip || got.CheckedAt.IsZero() {
				t.Fatal("valid exit IP rejected")
			}
		} else if err == nil {
			t.Fatal("non-public exit accepted")
		}
	}
}

func TestAllowlistBlocksUnexpectedTargetsBeforeTransport(t *testing.T) {
	calls := 0
	tx := allowedTransport{next: roundTripFunc(func(r *http.Request) (*http.Response, error) { calls++; return reply(200, `{}`), nil })}
	for _, target := range []string{"http://oauth2.googleapis.com/token", "https://oauth2.googleapis.com/token?x=1", "https://oauth2.googleapis.com/other", "https://oauth2.googleapis.com.evil.example/token", "https://127.0.0.1/token"} {
		r, _ := http.NewRequest("POST", target, nil)
		if _, err := tx.RoundTrip(r); err == nil {
			t.Fatal("unexpected target allowed")
		}
	}
	if calls != 0 {
		t.Fatal("forbidden target reached transport")
	}
}

func TestProxyValidationAndNoEnvironmentFallback(t *testing.T) {
	for _, raw := range []string{"ftp://proxy.example", "http://127.0.0.1:80", "http://169.254.169.254:80", "http://10.0.0.1:80", "socks5://[::1]:1080", "socks5://[::ffff:8.8.8.8]:1080", "http://proxy.example:0", "http://proxy.example:65536", "http://proxy.example/path", "http://proxy.example?secret=x", "http://user%0a:pass@proxy.example", "http://:password@proxy.example"} {
		if _, err := NewClient(raw); err == nil {
			t.Fatalf("invalid proxy accepted: %q", raw)
		}
	}
	t.Setenv("HTTPS_PROXY", "http://private-user:private-password@127.0.0.1:9")
	tx, err := newTransport("", netDependencies{})
	if err != nil || tx.Proxy != nil {
		t.Fatal("direct client inherited environment proxy")
	}
	for _, raw := range []string{"http://8.8.8.8:8080", "https://proxy.example:443", "socks5://user:pass@proxy.example:1080", "socks5h://proxy.example:1080"} {
		if _, err := NewClient(raw); err != nil {
			t.Fatal("valid proxy rejected", err)
		}
	}
}

func TestPublicDialerRejectsMixedDNSAndPinsPublicIP(t *testing.T) {
	dials := 0
	deps := netDependencies{
		lookup: func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("127.0.0.1")}}, nil
		},
		dial: func(context.Context, string, string) (net.Conn, error) { dials++; return nil, errors.New("offline") },
	}
	if _, err := (publicDialer{deps}).DialContext(context.Background(), "tcp", "proxy.example:1080"); err == nil || dials != 0 {
		t.Fatal("mixed public/private DNS reached network")
	}
	deps.lookup = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
	}
	deps.dial = func(_ context.Context, _, address string) (net.Conn, error) {
		dials++
		if address != "8.8.8.8:1080" {
			t.Fatal("DNS was not pinned")
		}
		return nil, errors.New("private network error")
	}
	_, err := (publicDialer{deps}).DialContext(context.Background(), "tcp", "proxy.example:1080")
	if err == nil || dials != 1 || strings.Contains(err.Error(), "private network error") {
		t.Fatal("dial should fail safely without fallback")
	}
}

func TestPublicAddressMatchesExistingHelperPolicy(t *testing.T) {
	for _, address := range []string{"0.0.0.0", "10.0.0.1", "100.64.0.1", "127.0.0.1", "169.254.169.254", "172.16.0.1", "192.0.0.1", "192.0.2.1", "192.88.99.1", "192.168.0.1", "198.18.0.1", "198.51.100.1", "203.0.113.1", "224.0.0.1", "240.0.0.1", "::", "::1", "::ffff:8.8.8.8", "64:ff9b::808:808", "fc00::1", "fe80::1", "2001::1", "2001:db8::1", "2002::1", "3fff::1"} {
		if publicAddress(address) {
			t.Fatalf("non-public address accepted: %s", address)
		}
	}
	for _, address := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111"} {
		if !publicAddress(address) {
			t.Fatalf("public address rejected: %s", address)
		}
	}
}

func TestConfiguredProxyNeverFallsBackToDirect(t *testing.T) {
	for _, scheme := range []string{"http", "https", "socks5", "socks5h"} {
		t.Run(scheme, func(t *testing.T) {
			dials := 0
			tx, err := newTransport(scheme+"://proxy.example:1080", netDependencies{
				lookup: func(_ context.Context, host string) ([]net.IPAddr, error) {
					if host != "proxy.example" {
						t.Fatal("target resolved locally instead of proxy")
					}
					return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
				},
				dial: func(_ context.Context, _, addr string) (net.Conn, error) {
					dials++
					if addr != "8.8.8.8:1080" {
						t.Fatal("request attempted direct fallback")
					}
					return nil, errors.New("proxy offline")
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			c := &http.Client{Transport: allowedTransport{next: tx}, Timeout: time.Second}
			r, _ := http.NewRequest("POST", TokenURL, strings.NewReader("code=test"))
			if _, err := c.Do(r); err == nil || dials != 1 {
				t.Fatal("failed proxy must not be retried or bypassed")
			}
		})
	}
}
