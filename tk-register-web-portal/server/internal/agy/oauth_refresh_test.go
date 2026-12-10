package agy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestImportRefreshTokenUsesRefreshGrantAndVerifiedEmail(t *testing.T) {
	for _, rotated := range []string{"", "rotated-refresh-token"} {
		name := "preserve input token"
		if rotated != "" {
			name = "use rotated token"
		}
		t.Run(name, func(t *testing.T) {
			calls := 0
			c := testClient(func(r *http.Request) (*http.Response, error) {
				calls++
				switch calls {
				case 1:
					if r.Method != http.MethodPost || r.URL.String() != TokenURL || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
						t.Fatal("wrong refresh request")
					}
					if r.GetBody != nil || r.Header.Get("Authorization") != "" || r.Header.Get("Idempotency-Key") != "" {
						t.Fatal("refresh request must not expose tokens in headers or be replayable")
					}
					if err := r.ParseForm(); err != nil {
						t.Fatal(err)
					}
					for k, want := range map[string]string{"grant_type": "refresh_token", "refresh_token": "input-refresh-token", "client_id": ClientID, "client_secret": "test-only-client-secret"} {
						if r.PostForm.Get(k) != want {
							t.Errorf("wrong refresh field %s", k)
						}
					}
					if len(r.PostForm) != 4 {
						t.Fatal("refresh request contains unrelated OAuth or business fields")
					}
					body := map[string]any{"access_token": "test-access", "expires_in": 3600, "token_type": "Bearer"}
					if rotated != "" {
						body["refresh_token"] = rotated
					}
					encoded, _ := json.Marshal(body)
					return reply(http.StatusOK, string(encoded)), nil
				case 2:
					if r.Method != http.MethodGet || r.URL.String() != UserInfoURL || r.Header.Get("Authorization") != "Bearer test-access" {
						t.Fatal("userinfo must use the new access token")
					}
					return reply(http.StatusOK, `{"email":"PERSON@example.com"}`), nil
				case 3:
					if r.Method != http.MethodPost || r.URL.String() != loadCodeAssistURL || r.Header.Get("Authorization") != "Bearer test-access" {
						t.Fatal("plan lookup must use the new access token and fixed destination")
					}
					return reply(http.StatusOK, `{"paidTier":{"id":"g1-pro-tier"}}`), nil
				default:
					t.Fatal("unexpected retry, submit, project or privacy request")
					return nil, errors.New("unreachable")
				}
			})
			got, err := c.ImportRefreshToken(context.Background(), "  input-refresh-token\n")
			if err != nil {
				t.Fatal(err)
			}
			if calls != 3 || got.Email != "person@example.com" || got.Plan != "agy/pro" || got.AuthJSON["id_token_email"] != got.Email || got.AuthJSON["auth_method"] != "consumer" {
				t.Fatal("wrong imported credential envelope")
			}
			token := got.AuthJSON["token"].(map[string]any)
			wantRefresh := rotated
			if wantRefresh == "" {
				wantRefresh = "input-refresh-token"
			}
			if token["access_token"] != "test-access" || token["refresh_token"] != wantRefresh || token["token_type"] != "Bearer" {
				t.Fatal("wrong imported tokens")
			}
			if token["expiry"] != "2026-12-10T04:00:00Z" {
				t.Fatal("expiry must use the actual lifetime, without a safety subtraction")
			}
			if _, err := time.Parse(time.RFC3339, token["expiry"].(string)); err != nil {
				t.Fatal("expiry is not RFC3339")
			}
			if len(got.AuthJSON) != 3 {
				t.Fatal("proxy and business data must not be inserted into Auth JSON")
			}
		})
	}
}

func TestImportRefreshTokenRejectsInvalidInputBeforeNetwork(t *testing.T) {
	c := testClient(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid refresh token reached network")
		return nil, errors.New("unreachable")
	})
	for _, token := range []string{"", " \t\n", "a b", "a\tb", "a\nb", "a\x00b", strings.Repeat("a", (32<<10)+1)} {
		got, err := c.ImportRefreshToken(context.Background(), token)
		var safe *Error
		if !errors.As(err, &safe) || safe.Code != "INVALID_REFRESH_TOKEN" || safe.Stage != "refresh" || got.AuthJSON != nil {
			t.Fatal("invalid refresh token was not rejected safely")
		}
	}
}

func TestImportRefreshTokenRejectsInvalidTokenResponses(t *testing.T) {
	for _, body := range []string{
		`{}`,
		`{"access_token":"a"}`,
		`{"access_token":"a","expires_in":0}`,
		`{"access_token":"a","expires_in":-1}`,
		`{"access_token":"a","expires_in":31622401}`,
		`{"access_token":"a","expires_in":9223372036854775807}`,
		`{"access_token":"a","expires_in":"3600"}`,
		`{"access_token":"a","expires_in":3600,"token_type":"Other"}`,
		`{"access_token":"a\r\nHeader: private","expires_in":3600}`,
		`{"access_token":"a","expires_in":3600,"refresh_token":"invalid token"}`,
		`{"access_token":"a","expires_in":3600,"refresh_token":" "}`,
		`{"access_token":"a","expires_in":3600,"refresh_token":123}`,
		strings.Repeat("x", maxResponseBody+1),
	} {
		calls := 0
		c := testClient(func(*http.Request) (*http.Response, error) {
			calls++
			return reply(http.StatusOK, body), nil
		})
		got, err := c.ImportRefreshToken(context.Background(), "input-refresh")
		if err == nil || got.AuthJSON != nil || calls != 1 {
			t.Fatal("invalid token response must fail before identity lookup")
		}
	}
}

func TestImportRefreshTokenFailsClosedWhenIdentityUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"missing email", 200, `{}`},
		{"invalid email", 200, `{"email":"wrong"}`},
		{"display name", 200, `{"email":"Display <person@example.com>"}`},
		{"userinfo rejected", 403, `{"error":"private-token"}`},
		{"userinfo malformed", 200, `<html>private-token</html>`},
		{"userinfo too large", 200, strings.Repeat("x", maxResponseBody+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := testClient(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.String() == TokenURL {
					return reply(200, `{"access_token":"test-access","expires_in":3600}`), nil
				}
				return reply(tc.status, tc.body), nil
			})
			got, err := c.ImportRefreshToken(context.Background(), "input-refresh")
			var safe *Error
			if !errors.As(err, &safe) || safe.Stage != "userinfo" || got.AuthJSON != nil || got.Email != "" || calls != 2 {
				t.Fatal("identity failure must not return partial credentials")
			}
			if strings.Contains(err.Error(), "private-token") {
				t.Fatal("userinfo body leaked")
			}
		})
	}
}

func TestImportRefreshTokenRejectsProviderErrorsWithoutRetryOrSecretLeak(t *testing.T) {
	for _, status := range []int{400, 401, 403, 429, 500, 302} {
		calls := 0
		c := testClient(func(*http.Request) (*http.Response, error) {
			calls++
			resp := reply(status, `{"error":"invalid_grant","error_description":"private-refresh private-proxy-password"}`)
			resp.Header.Set("Location", "https://untrusted.example/steal")
			return resp, nil
		})
		got, err := c.ImportRefreshToken(context.Background(), "input-refresh")
		var safe *Error
		if !errors.As(err, &safe) || safe.Code != "UPSTREAM_REJECTED" || safe.Stage != "refresh" || safe.HTTPStatus != status || calls != 1 || got.AuthJSON != nil {
			t.Fatal("provider rejection must fail safely without retry or redirect")
		}
		if strings.Contains(err.Error(), "private-") {
			t.Fatal("provider error exposed a secret")
		}
	}
}

type refreshReadFailure struct{}

func (refreshReadFailure) Read([]byte) (int, error) { return 0, errors.New("private-refresh") }

func TestImportRefreshTokenClassifiesTransportAndResponseFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		code string
		fn   roundTripFunc
	}{
		{"timeout", "REQUEST_TIMEOUT", func(*http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded }},
		{"connection", "CONNECTION_FAILED", func(*http.Request) (*http.Response, error) {
			return nil, errors.New("socks5://private-user:private-password@proxy.example")
		}},
		{"incomplete response", "INCOMPLETE_RESPONSE", func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(refreshReadFailure{})}, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := testClient(func(r *http.Request) (*http.Response, error) { calls++; return tc.fn(r) })
			got, err := c.ImportRefreshToken(context.Background(), "input-refresh")
			var safe *Error
			if !errors.As(err, &safe) || safe.Code != tc.code || safe.Stage != "refresh" || calls != 1 || got.AuthJSON != nil {
				t.Fatal("wrong safe failure classification")
			}
			if strings.Contains(err.Error(), "private-") || strings.Contains(err.Error(), "proxy.example") {
				t.Fatal("transport error exposed a secret")
			}
		})
	}
}

func TestImportRefreshTokenUsesConfiguredProxyOrDirectRoute(t *testing.T) {
	for _, scheme := range []string{"direct", "http", "https", "socks5", "socks5h"} {
		t.Run(scheme, func(t *testing.T) {
			proxyURL, expectedHost, expectedPort := "", "oauth2.googleapis.com", "443"
			if scheme != "direct" {
				proxyURL, expectedHost, expectedPort = scheme+"://proxy.example:1080", "proxy.example", "1080"
			}
			lookups, dials := 0, 0
			tx, err := newTransport(proxyURL, netDependencies{
				lookup: func(_ context.Context, host string) ([]net.IPAddr, error) {
					lookups++
					if host != expectedHost {
						t.Fatal("refresh request resolved the wrong route")
					}
					return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
				},
				dial: func(_ context.Context, _, address string) (net.Conn, error) {
					dials++
					if address != "8.8.8.8:"+expectedPort {
						t.Fatal("refresh request bypassed the configured transport")
					}
					return nil, errors.New("private-proxy-error")
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.CloseIdleConnections()
			c := testClient(nil)
			c.httpClient.Transport = allowedTransport{next: tx}
			c.httpClient.Timeout = time.Second
			got, err := c.ImportRefreshToken(context.Background(), "input-refresh")
			if err == nil || got.AuthJSON != nil || lookups != 1 || dials != 1 || strings.Contains(err.Error(), "private-proxy-error") {
				t.Fatal("failed import route must not retry or fall back to direct access")
			}
		})
	}
}
