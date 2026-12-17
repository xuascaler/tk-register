package supplier

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestAGYTargetReasonIsManualOnlyAndUsesMatchedRecord(t *testing.T) {
	for _, tc := range []struct {
		name, status, suffix string
		code                 int
	}{
		{"login", "login_failed", "/claude-status-reason", 200},
		{"binding", "bound_failed", "/claude-status-reason", 200},
		{"offline", "offline", "/claude-status-reason", 200},
		{"banned", "ban", "/claude-status-reason", 200},
		{"verification", "sync_failed", "/check-fail-reason", 200},
		{"empty", "login_failed", "/claude-status-reason", 200},
		{"rate-limited", "login_failed", "/claude-status-reason", 429},
		{"malformed", "login_failed", "/claude-status-reason", 200},
		{"task", "login_failed", "", 0},
		{"healthy", "using", "", 0},
		{"pending", "init", "", 0},
		{"unknown", "future-status", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := agyFixtureAccount(860077, "user@example.com")
			row["a1_status"] = tc.status
			if tc.status == "sync_failed" {
				delete(row, "a1_id")
			}
			c, f := agyFixtureClient(t, func(_ *http.Request, _ int) *http.Response {
				return jsonResponse(200, map[string]any{"total": 2, "list": []any{agyFixtureAccount(860078, "user@example.com"), row}})
			})
			base := c.transport
			reads := 0
			c.transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if !strings.HasPrefix(r.URL.Path, apiPrefix+"/accounts/") {
					return base.RoundTrip(r)
				}
				reads++
				if tc.suffix == "" || r.Method != http.MethodGet || r.URL.Path != apiPrefix+"/accounts/860077"+tc.suffix || r.Header.Get("Authorization") != "Bearer token-1" {
					t.Fatal("unexpected AGY reason request")
				}
				if tc.name == "malformed" {
					return jsonResponse(200, map[string]any{"found": true}), nil
				}
				return jsonResponse(tc.code, map[string]any{"found": tc.name != "empty", "content": "Login error DO_NOT_EXPOSE private-password-中文 token-1"}), nil
			})
			ctx := context.Background()
			if tc.name != "task" {
				ctx = WithStatusReasons(ctx)
			}
			target := Target{Account: "user@example.com", RecordID: "860077"}
			results, err := c.CollectAGYTargets(ctx, "supplier-user", "private-password-中文", []Target{target, target})
			if err != nil || len(results) != 2 || results[0].Err != nil || results[0].Account == nil || results[0].Account.CostTotal == nil {
				t.Fatalf("lost account metrics: %+v %v", results, err)
			}
			if f.logins != 1 || f.reads != 1 || reads > 1 || (reads == 0) != (tc.suffix == "") {
				t.Fatalf("unexpected reads: %d logins, %d searches, %d reasons", f.logins, f.reads, reads)
			}
			for _, result := range results {
				wantFailure := tc.code == 429 || tc.name == "malformed"
				reason := result.Account.UpstreamErrorMessage
				if (result.ReasonError != nil) != wantFailure || (reason == nil) != (wantFailure || tc.suffix == "") {
					t.Fatalf("wrong supplementary result: %+v", result)
				}
				if reason != nil {
					if tc.name == "empty" && *reason != "" || tc.name != "empty" && !strings.HasPrefix(*reason, "Login error") {
						t.Fatal("missing reason or explicit empty result")
					}
					for _, secret := range []string{"DO_NOT_EXPOSE", "private-password-中文", "token-1"} {
						if strings.Contains(*reason, secret) {
							t.Fatal("credential in reason")
						}
					}
				}
			}
		})
	}
}
