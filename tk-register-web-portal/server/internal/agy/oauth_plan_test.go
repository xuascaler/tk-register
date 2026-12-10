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

func TestLoadPlanRequestUsesFixedReadOnlyEndpoint(t *testing.T) {
	calls := 0
	c := testClient(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodPost || r.URL.String() != loadCodeAssistURL || r.Header.Get("Authorization") != "Bearer test-access" || r.Header.Get("Content-Type") != "application/json" {
			t.Fatal("incorrect plan request")
		}
		if r.GetBody != nil || r.Header.Get("User-Agent") != "antigravity/hub/2.23.0 windows/amd64" {
			t.Fatal("unexpected plan replay or user agent")
		}
		var body map[string]map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		metadata := body["metadata"]
		if len(body) != 1 || len(metadata) != 3 || metadata["ideType"] != "ANTIGRAVITY" || metadata["ideVersion"] != "2.23.0" || metadata["ideName"] != "antigravity" {
			t.Fatal("plan lookup must not contain onboarding, privacy, project or credential fields")
		}
		return reply(200, `{"currentTier":"g1-ultra-tier"}`), nil
	})
	plan, err := c.loadPlan(context.Background(), "test-access")
	if err != nil || plan != "agy/ultra-20x" || calls != 1 {
		t.Fatal("plan lookup failed or performed an extra request")
	}
}

func TestLoadPlanTierSelection(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		plan string
	}{
		{"paid pro object", `{"paidTier":{"id":"g1-pro-tier"}}`, "agy/pro"},
		{"paid ultra string", `{"paidTier":"g1-ultra-tier"}`, "agy/ultra-20x"},
		{"paid overrides standard", `{"paidTier":{"id":"g1-pro-tier"},"currentTier":{"id":"standard-tier"}}`, "agy/pro"},
		{"paid overrides lower tier", `{"paidTier":"g1-ultra-tier","currentTier":"g1-pro-tier"}`, "agy/ultra-20x"},
		{"current object", `{"currentTier":{"id":"g1-pro-tier"}}`, "agy/pro"},
		{"null paid falls back", `{"paidTier":null,"currentTier":"g1-ultra-tier"}`, "agy/ultra-20x"},
		{"empty paid falls back", `{"paidTier":{"id":""},"currentTier":"g1-pro-tier"}`, "agy/pro"},
		{"normalization", `{"paidTier":" G1-ULTRA-TIER "}`, "agy/ultra-20x"},
		{"pro family", `{"paidTier":"g1-pro-plus-tier"}`, "agy/pro"},
		{"ultra lite", `{"paidTier":"g1-ultra-lite-tier"}`, "agy/ultra-5x"},
		{"ultra lite object", `{"paidTier":{"id":"g1-ultra-lite-tier","name":"Google AI Ultra"}}`, "agy/ultra-5x"},
		{"ultra 20x same name", `{"paidTier":{"id":"g1-ultra-tier","name":"Google AI Ultra"}}`, "agy/ultra-20x"},
		{"paid lite overrides current ultra", `{"paidTier":"g1-ultra-lite-tier","currentTier":"g1-ultra-tier"}`, "agy/ultra-5x"},
		{"other ineligible tier", `{"paidTier":"g1-pro-tier","ineligibleTiers":[{"tierId":"g1-ultra-tier","reasonCode":"private-reason"}]}`, "agy/pro"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testClient(func(*http.Request) (*http.Response, error) { return reply(200, tc.body), nil })
			plan, err := c.loadPlan(context.Background(), "test-access")
			if err != nil || plan != tc.plan {
				t.Fatalf("plan=%q err=%v", plan, err)
			}
		})
	}
}

func TestImportRefreshTokenFailsClosedWhenPlanUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		code string
	}{
		{"missing", `{}`, "PLAN_UNSUPPORTED"},
		{"null response", `null`, "PLAN_UNSUPPORTED"},
		{"empty tiers", `{"paidTier":"","currentTier":{}}`, "PLAN_UNSUPPORTED"},
		{"free", `{"currentTier":"free-tier"}`, "PLAN_UNSUPPORTED"},
		{"standard", `{"currentTier":"standard-tier"}`, "PLAN_UNSUPPORTED"},
		{"unknown", `{"paidTier":"private-unknown-tier"}`, "PLAN_UNSUPPORTED"},
		{"unknown ultra variant", `{"paidTier":"g1-ultra-plus-tier","currentTier":"g1-pro-tier"}`, "PLAN_UNSUPPORTED"},
		{"ultra name alone", `{"paidTier":{"name":"Google AI Ultra"}}`, "PLAN_UNSUPPORTED"},
		{"paid unknown cannot use current", `{"paidTier":"private-unknown-tier","currentTier":"g1-pro-tier"}`, "PLAN_UNSUPPORTED"},
		{"paid free cannot use current", `{"paidTier":"free-tier","currentTier":"g1-ultra-tier"}`, "PLAN_UNSUPPORTED"},
		{"ineligible only", `{"ineligibleTiers":[{"reasonMessage":"private-reason"}]}`, "PLAN_UNSUPPORTED"},
		{"empty family middle", `{"paidTier":"g1-pro--tier"}`, "PLAN_UNSUPPORTED"},
		{"family suffix required", `{"paidTier":"g1-pro-plus"}`, "PLAN_UNSUPPORTED"},
		{"family prefix required", `{"paidTier":"pro-plus-tier"}`, "PLAN_UNSUPPORTED"},
		{"malformed paid", `{"paidTier":true,"currentTier":"g1-pro-tier"}`, "PLAN_QUERY_FAILED"},
		{"malformed id", `{"paidTier":{"id":42}}`, "PLAN_QUERY_FAILED"},
		{"malformed current", `{"currentTier":[]}`, "PLAN_QUERY_FAILED"},
		{"html", `<html>private-provider-body</html>`, "PLAN_QUERY_FAILED"},
		{"too large", strings.Repeat("x", maxResponseBody+1), "PLAN_QUERY_FAILED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := testClient(func(r *http.Request) (*http.Response, error) {
				calls++
				switch r.URL.String() {
				case TokenURL:
					return reply(200, `{"access_token":"test-access","refresh_token":"private-rotated","expires_in":3600}`), nil
				case UserInfoURL:
					return reply(200, `{"email":"person@example.com"}`), nil
				case loadCodeAssistURL:
					return reply(200, tc.body), nil
				default:
					t.Fatal("plan failure initiated an unrelated request")
					return nil, errors.New("unreachable")
				}
			})
			got, err := c.ImportRefreshToken(context.Background(), "private-refresh")
			var safe *Error
			if !errors.As(err, &safe) || safe.Code != tc.code || safe.Stage != "plan" || safe.HTTPStatus != 200 || calls != 3 || got.Email != "" || got.Plan != "" || got.AuthJSON != nil {
				t.Fatal("plan failure must not return partial credentials or default to Pro")
			}
			if strings.Contains(err.Error(), "private-") || strings.Contains(err.Error(), "person@example.com") {
				t.Fatal("plan error leaked provider or credential data")
			}
		})
	}
}

func TestLoadPlanRejectsHTTPFailuresWithoutRetryRedirectOrLeak(t *testing.T) {
	for _, status := range []int{302, 400, 401, 403, 404, 408, 429, 500, 503} {
		calls := 0
		c := testClient(func(*http.Request) (*http.Response, error) {
			calls++
			resp := reply(status, `{"error":"private-token private-proxy-password"}`)
			resp.Header.Set("Location", "https://untrusted.example/steal")
			return resp, nil
		})
		plan, err := c.loadPlan(context.Background(), "private-access")
		var safe *Error
		if !errors.As(err, &safe) || safe.Code != "PLAN_QUERY_FAILED" || safe.Stage != "plan" || safe.HTTPStatus != status || calls != 1 || plan != "" {
			t.Fatal("plan query rejection must preserve safe status without retry or redirect")
		}
		if strings.Contains(err.Error(), "private-") {
			t.Fatal("plan error leaked provider body")
		}
	}
}

func TestLoadPlanTransportFailuresAreSafe(t *testing.T) {
	for _, fn := range []roundTripFunc{
		func(*http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded },
		func(*http.Request) (*http.Response, error) {
			return nil, errors.New("socks5://private-user:private-password@proxy.example")
		},
		func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(refreshReadFailure{})}, nil
		},
	} {
		calls := 0
		c := testClient(func(r *http.Request) (*http.Response, error) { calls++; return fn(r) })
		plan, err := c.loadPlan(context.Background(), "private-access")
		var safe *Error
		if !errors.As(err, &safe) || safe.Code != "PLAN_QUERY_FAILED" || safe.Stage != "plan" || calls != 1 || plan != "" {
			t.Fatal("unexpected plan transport failure")
		}
		if strings.Contains(err.Error(), "private-") || strings.Contains(err.Error(), "proxy.example") {
			t.Fatal("plan transport error leaked a credential")
		}
	}
}

func TestLoadPlanUsesConfiguredProxyOrDirectRoute(t *testing.T) {
	for _, scheme := range []string{"direct", "http", "https", "socks5", "socks5h"} {
		t.Run(scheme, func(t *testing.T) {
			proxyURL, expectedHost, expectedPort := "", "cloudcode-pa.googleapis.com", "443"
			if scheme != "direct" {
				proxyURL, expectedHost, expectedPort = scheme+"://proxy.example:1080", "proxy.example", "1080"
			}
			lookups, dials := 0, 0
			tx, err := newTransport(proxyURL, netDependencies{
				lookup: func(_ context.Context, host string) ([]net.IPAddr, error) {
					lookups++
					if host != expectedHost {
						t.Fatal("plan request resolved the wrong route")
					}
					return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
				},
				dial: func(_ context.Context, _, address string) (net.Conn, error) {
					dials++
					if address != "8.8.8.8:"+expectedPort {
						t.Fatal("plan query bypassed configured transport")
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
			plan, err := c.loadPlan(context.Background(), "private-access")
			if err == nil || plan != "" || lookups != 1 || dials != 1 || strings.Contains(err.Error(), "private-proxy-error") {
				t.Fatal("plan query must not retry or fall back to direct access")
			}
		})
	}
}

func TestPlanEndpointAllowlistRejectsVariants(t *testing.T) {
	for _, target := range []string{
		loadCodeAssistURL + "?token=private",
		loadCodeAssistURL + "/",
		loadCodeAssistURL + "#fragment",
		"http://cloudcode-pa.googleapis.com/v1internal:loadCodeAssist",
		"https://daily-cloudcode-pa.googleapis.com/v1internal:loadCodeAssist",
		"https://cloudcode-pa.googleapis.com/v1internal:onboardUser",
		"https://cloudcode-pa.googleapis.com:443/v1internal:loadCodeAssist",
		"https://private-user:private-password@cloudcode-pa.googleapis.com/v1internal:loadCodeAssist",
	} {
		tx := allowedTransport{next: roundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Fatal("unapproved plan destination reached transport")
			return nil, errors.New("unreachable")
		})}
		r, err := http.NewRequest(http.MethodPost, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = tx.RoundTrip(r)
		var safe *Error
		if !errors.As(err, &safe) || safe.Code != "TARGET_FORBIDDEN" {
			t.Fatal("plan destination variant was permitted")
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		tx := allowedTransport{next: roundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Fatal("unapproved plan method reached transport")
			return nil, errors.New("unreachable")
		})}
		r, _ := http.NewRequest(method, loadCodeAssistURL, nil)
		if _, err := tx.RoundTrip(r); err == nil {
			t.Fatal("unapproved plan method was permitted")
		}
	}
}
