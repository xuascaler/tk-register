package supplier

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"goapi-tk-register/server/common"
)

func agyFixtureAccount(id int, email string) map[string]any {
	row := fixtureAccount(id)
	row["provider"], row["account_type"], row["a1_id"] = "agy", 2, 41169
	row["auth_config"] = map[string]any{"account": email, "plan": "agy/pro", "auth_json": map[string]string{"access_token": "DO_NOT_EXPOSE"}}
	return row
}

func agyFixtureClient(t *testing.T, read func(*http.Request, int) *http.Response) (*Client, *supplierFixture) {
	t.Helper()
	f := &supplierFixture{t: t}
	c := f.client()
	base := c.transport
	c.transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != apiPrefix+"/accounts" {
			return base.RoundTrip(r)
		}
		q := r.URL.Query()
		if r.URL.Scheme+"://"+r.URL.Host != Origin || r.Method != http.MethodGet || q.Get("provider") != "agy" || q.Get("account_type") != "2" || q.Get("status") != "all" || q.Get("page_size") != expectedFixturePageSize(q.Get("keyword")) || q.Has("model") {
			t.Fatal("AGY must use provider-filtered read-only website queries")
		}
		if r.Header.Get("Authorization") != fmt.Sprintf("Bearer token-%d", f.logins) {
			t.Fatal("incorrect session")
		}
		f.reads++
		return read(r, f.reads), nil
	})
	return c, f
}

func TestAGYWebsiteMoneyAndWindowContract(t *testing.T) {
	row := agyFixtureAccount(860077, "user@example.com")
	b, _ := common.Marshal(row)
	var raw agyRawAccount
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	a, err := parseAGYAccount(raw)
	if err != nil || a.ID != "860077" || a.PlatformAccountID != "41169" || a.Plan != "agy/pro" || a.CostTotal == nil || *a.CostTotal != 6800.24 || a.Currency == nil || *a.Currency != "CNY" || a.Usage5HPercent == nil || *a.Usage5HPercent != 2 || a.Usage7DPercent == nil || *a.Usage7DPercent != 40 {
		t.Fatalf("incorrect AGY contract: %+v %v", a, err)
	}
	out, _ := common.Marshal(a)
	if strings.Contains(string(out), "DO_NOT_EXPOSE") || strings.Contains(string(out), "ACCOUNT_SECRET") {
		t.Fatal("collector leaked unrelated auth fields")
	}
	for _, usage := range []string{"", "{}", `{"cpa_usage":null}`, `{"cpa_usage":{"cost":null}}`} {
		raw.Extra = json.RawMessage(strconvQuote(usage))
		a, err = parseAGYAccount(raw)
		if err != nil || a.CostTotal != nil || a.Currency != nil {
			t.Fatalf("absent money became zero: %+v %v", a, err)
		}
	}
	raw.Extra = json.RawMessage(`{"cpa_usage":{"cost":0,"input_tokens":0,"output_tokens":0,"utilization":{"five_hour_used_percent":0,"week_used_percent":0,"five_hour_reset_at":0,"week_reset_at":0}}}`)
	a, err = parseAGYAccount(raw)
	if err != nil || a.CostTotal == nil || *a.CostTotal != 0 || a.InputTokensTotal == nil || *a.InputTokensTotal != 0 || a.Usage5HPercent != nil || a.Usage7DPercent != nil {
		t.Fatalf("zero money/unknown window distinction lost: %+v %v", a, err)
	}
	for _, cost := range []string{`"NaN"`, `-1`, `"Inf"`, `{}`} {
		raw.Extra = json.RawMessage(`{"cpa_usage":{"cost":` + cost + `}}`)
		_, err = parseAGYAccount(raw)
		assertCode(t, err, CodeContractMismatch)
	}
}

func TestAGYInventoryRejectsClaudeRowsAndValidatesPagination(t *testing.T) {
	c, f := agyFixtureClient(t, func(r *http.Request, n int) *http.Response {
		if r.URL.Query().Get("page") != fmt.Sprint(n) {
			t.Fatal("bad page")
		}
		return jsonResponse(200, map[string]any{"total": 2, "list": []any{agyFixtureAccount(n, "user@example.com")}})
	})
	rows, err := c.CollectAGY(context.Background(), "supplier-user", "private-password-中文")
	if err != nil || len(rows) != 2 || f.logins != 1 || f.reads != 2 || rows[0].CollectedAt.IsZero() {
		t.Fatalf("bad AGY collection: %v %v", rows, err)
	}
	for _, field := range []string{"provider", "account_type", "auth_config"} {
		t.Run(field, func(t *testing.T) {
			c, _ := agyFixtureClient(t, func(_ *http.Request, _ int) *http.Response {
				row := agyFixtureAccount(1, "user@example.com")
				switch field {
				case "provider":
					row[field] = "claude"
				case "account_type":
					row[field] = 0
				case "auth_config":
					row[field] = map[string]string{"account": "user@example.com", "plan": "claude/cc-pro"}
				}
				return jsonResponse(200, map[string]any{"total": 1, "list": []any{row}})
			})
			rows, err := c.CollectAGY(context.Background(), "supplier-user", "private-password-中文")
			assertCode(t, err, CodeContractMismatch)
			if len(rows) != 0 {
				t.Fatal("unsafe inventory accepted")
			}
		})
	}
}

func TestAGYTargetsBindExactReturnIDAndDeduplicate(t *testing.T) {
	c, f := agyFixtureClient(t, func(r *http.Request, _ int) *http.Response {
		if normalizeAccount(r.URL.Query().Get("keyword")) != "user@example.com" {
			t.Fatal("unfiltered target lookup")
		}
		return jsonResponse(200, map[string]any{"total": 2, "list": []any{agyFixtureAccount(860077, "user@example.com"), agyFixtureAccount(860078, "user@example.com")}})
	})
	targets := []Target{{Account: "user@example.com", RecordID: "860077"}, {Account: " USER@EXAMPLE.COM ", RecordID: "860077"}, {Account: "user@example.com", RecordID: "41169"}, {Account: "user@example.com"}}
	rows, err := c.CollectAGYTargets(context.Background(), "supplier-user", "private-password-中文", targets)
	if err != nil || len(rows) != 4 || f.logins != 1 || f.reads != 3 || rows[0].Account == nil || rows[1].Account == nil || rows[0].Account.ID != "860077" {
		t.Fatalf("bad exact targets: %+v %v", rows, err)
	}
	assertCode(t, rows[2].Err, CodeAccountNotFound)
	assertCode(t, rows[3].Err, CodeAccountAmbiguous)
}

func TestAGYTargetsReauthenticateOnceAndKeepRateLimit(t *testing.T) {
	c, f := agyFixtureClient(t, func(_ *http.Request, n int) *http.Response {
		if n == 1 {
			return jsonResponse(401, nil)
		}
		return jsonResponse(200, map[string]any{"total": 1, "list": []any{agyFixtureAccount(860077, "user@example.com")}})
	})
	rows, err := c.CollectAGYTargets(context.Background(), "supplier-user", "private-password-中文", []Target{{Account: "user@example.com"}})
	if err != nil || rows[0].Err != nil || f.logins != 2 {
		t.Fatalf("reauth failed: %+v %v", rows, err)
	}
	c, _ = agyFixtureClient(t, func(_ *http.Request, _ int) *http.Response {
		r := jsonResponse(429, nil)
		r.Header.Set("Retry-After", "30")
		return r
	})
	rows, err = c.CollectAGYTargets(context.Background(), "supplier-user", "private-password-中文", []Target{{Account: "user@example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	seconds, _, stage, _ := RetryDetails(rows[0].Err)
	if seconds < 1 || stage != "accounts" {
		t.Fatalf("lost supplier wait: %v", rows[0].Err)
	}
}

func TestAGYInventoryPartialPagesPreserveObservationTime(t *testing.T) {
	c, _ := agyFixtureClient(t, func(_ *http.Request, n int) *http.Response {
		if n == 1 {
			return jsonResponse(200, map[string]any{"total": 2, "list": []any{agyFixtureAccount(1, "user@example.com")}})
		}
		return jsonResponse(503, nil)
	})
	rows, err := c.CollectAGY(context.Background(), "supplier-user", "private-password-中文")
	var partial *CollectionError
	if !errors.As(err, &partial) || !partial.PartialSafe || len(rows) != 1 || partial.CompletedPages != 1 || rows[0].CollectedAt.IsZero() || rows[0].CollectedAt.After(time.Now()) {
		t.Fatalf("lost safe partial page: %+v %v", rows, err)
	}
}
