package supplier

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

const agyUpdateTestJSON = `{"auth_method":"consumer","id_token_email":"account@example.com","token":{"access_token":"NEW_ACCESS_SECRET","refresh_token":"NEW_REFRESH_SECRET","expiry":"2027-01-01T00:00:00Z"},"extension":{"number":9007199254740993}}`

func agyEditableFixture(id int, email string) map[string]any {
	row := agyFixtureAccount(id, email)
	row["model"], row["is_locked"], row["a1_status"] = "current-agy-model", 0, "login_failed"
	row["remark"] = "Current AGY remark — keep this"
	row["auth_config"] = map[string]any{
		"account": email, "plan": "agy/ultra", "plan_start_time": "2026-12-01", "plan_end_time": "2027-01-01", "register_location": "US",
		"proxy_url": "http://user:****@proxy.example:8080", "auth_json": map[string]string{"access_token": "OLD_AUTH_SECRET"},
		"password": "OLD_PASSWORD_SECRET", "register_time": "2020-01-01", "balance": "99", "tags": []string{"KEEP_PRIVATE"},
	}
	return row
}

func agyAuthFixtureClient(t *testing.T, read func(*http.Request, int) *http.Response, put func(*http.Request) (*http.Response, error)) (*Client, *supplierFixture) {
	t.Helper()
	c, f := agyFixtureClient(t, read)
	base := c.transport
	c.transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPut {
			if r.URL.Scheme+"://"+r.URL.Host != Origin || !strings.HasPrefix(r.URL.Path, apiPrefix+"/accounts/") || put == nil {
				t.Fatal("unexpected AGY update destination")
			}
			return put(r)
		}
		if r.URL.Path == apiPrefix+"/accounts" && normalizeAccount(r.URL.Query().Get("keyword")) != "account@example.com" {
			t.Fatal("AGY edit must search by the complete email")
		}
		return base.RoundTrip(r)
	})
	return c, f
}

func TestAGYAuthJSONUpdatePreservesFreshMetadataAndOmitsProxy(t *testing.T) {
	puts, guards := 0, 0
	c, f := agyAuthFixtureClient(t, func(_ *http.Request, n int) *http.Response {
		row := agyEditableFixture(860077, "account@example.com")
		if n == 1 {
			row["auth_config"].(map[string]any)["plan"] = "agy/pro"
		}
		return jsonResponse(200, map[string]any{"total": 1, "list": []any{row}})
	}, func(r *http.Request) (*http.Response, error) {
		puts++
		if guards != 1 || r.URL.Path != apiPrefix+"/accounts/860077" || r.Header.Get("Authorization") != "Bearer token-2" || r.Header.Get("Content-Type") != "application/json" || r.GetBody != nil {
			t.Fatal("AGY write used the wrong identity/authentication or was replayable")
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if json.Unmarshal(raw, &payload) != nil {
			t.Fatal("invalid AGY update body")
		}
		want := map[string]any{
			"provider": "agy", "model": "current-agy-model", "account_type": float64(2), "account_id": "account@example.com", "remark": "Current AGY remark — keep this",
			"adc_config": "", "api_key": "", "region": "", "aws_region": "", "aws_project_id": "", "aws_auth_type": "arn", "proxy_type": "", "proxy_region": "",
			"cpa_plan": "agy/ultra", "cpa_plan_start_time": "2026-12-01", "cpa_plan_end_time": "2027-01-01", "cpa_register_location": "US", "cpa_auth_json": agyUpdateTestJSON,
			"cpa_register_time": "2020-01-01",
		}
		if len(payload) != len(want)+1 {
			t.Fatal("AGY edit forwarded unrelated fields")
		}
		for key, value := range want {
			if payload[key] != value {
				t.Errorf("AGY edit field %s did not preserve its expected value", key)
			}
		}
		for _, key := range []string{"proxy_url", "cpa_proxy_url", "password", "auth_json", "cpa_balance", "cpa_tags"} {
			if _, ok := payload[key]; ok {
				t.Errorf("unexpected edit field %s", key)
			}
		}
		for _, secret := range []string{"OLD_AUTH_SECRET", "OLD_PASSWORD_SECRET", "****", "KEEP_PRIVATE", "UNRELATED_SECRET"} {
			if strings.Contains(string(raw), secret) {
				t.Fatal("existing upstream credentials or unrelated data were forwarded")
			}
		}
		if decryptPassword(t, payload["enc_adc_config"].(string)) != "" {
			t.Fatal("AGY ADC envelope must contain empty text")
		}
		return jsonResponse(200, map[string]string{"msg": "修改成功"}), nil
	})
	target := Target{Account: "account@example.com", RecordID: "860077", BeforeUpdate: func(_ context.Context, info EditInfo) error {
		guards++
		if info.RecordID != "860077" || info.Plan != "agy/ultra" || !info.Editable {
			t.Fatal("ownership check did not receive fresh AGY information")
		}
		return nil
	}}
	preflight, err := c.CheckAGYAuthJSON(context.Background(), "supplier-user", "private-password-中文", target)
	if err != nil || preflight.Plan != "agy/pro" || guards != 0 {
		t.Fatal("unexpected AGY preflight", err)
	}
	info, err := c.UpdateAGYAuthJSON(context.Background(), "supplier-user", "private-password-中文", target, json.RawMessage(agyUpdateTestJSON))
	if err != nil || info.Plan != "agy/ultra" || puts != 1 || guards != 1 || f.reads != 2 || f.logins != 2 {
		t.Fatalf("AGY update not completed exactly once: %+v %v", info, err)
	}
	public, _ := json.Marshal(info)
	if strings.Contains(string(public), "SECRET") || strings.Contains(string(public), "proxy") || strings.Contains(string(public), "remark") {
		t.Fatal("AGY edit result leaked credentials/metadata")
	}
}

func TestAGYAuthJSONEligibilityMatchesWebsite(t *testing.T) {
	for _, tc := range []struct {
		name, status     string
		platform, locked any
		editable         bool
	}{
		{"using", "using", 41169, 0, false}, {"bound-failed", "bound_failed", 41169, 0, false},
		{"sync-failed-with-id", "sync_failed", 41169, 0, false}, {"no-platform", "sync_failed", 0, 0, true},
		{"pending-platform", "sync_failed", -1, 0, true}, {"missing-platform", "", nil, 0, true},
		{"login-failed", "login_failed", 41169, 0, true}, {"ban", "ban", 41169, 0, true},
		{"offline", " offline ", 41169, 0, true}, {"locked", "login_failed", 41169, 1, false},
		{"locked-no-platform", "", 0, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := agyEditableFixture(860077, "account@example.com")
			row["a1_id"], row["a1_status"], row["is_locked"] = tc.platform, tc.status, tc.locked
			c, _ := agyAuthFixtureClient(t, oneRecord(row), nil)
			info, err := c.CheckAGYAuthJSON(context.Background(), "supplier-user", "private-password-中文", Target{Account: "account@example.com"})
			if err != nil || info.Editable != tc.editable || (!tc.editable && info.Reason == "") {
				t.Fatalf("incorrect AGY eligibility: %+v %v", info, err)
			}
			if !tc.editable {
				target := Target{Account: "account@example.com", BeforeUpdate: func(context.Context, EditInfo) error {
					t.Fatal("write guard invoked for ineligible account")
					return nil
				}}
				_, err = c.UpdateAGYAuthJSON(context.Background(), "supplier-user", "private-password-中文", target, json.RawMessage(agyUpdateTestJSON))
				requireSupplierCode(t, err, CodeNotEditable)
			}
		})
	}
}

func TestAGYAuthJSONUpdateBindsExactEmailProviderAndReturnID(t *testing.T) {
	for _, tc := range []struct {
		name, recordID, code string
		rows                 []any
	}{
		{"exact-return-id", "860077", "", []any{agyEditableFixture(860077, " ACCOUNT@EXAMPLE.COM "), agyEditableFixture(860078, "account@example.com")}},
		{"ambiguous", "", CodeAccountAmbiguous, []any{agyEditableFixture(860077, "account@example.com"), agyEditableFixture(860078, "account@example.com")}},
		{"platform-id-is-not-return-id", "41169", CodeAccountNotFound, []any{agyEditableFixture(860077, "account@example.com")}},
		{"stale-return-id", "860076", CodeAccountNotFound, []any{agyEditableFixture(860077, "account@example.com")}},
		{"different-email", "860077", CodeAccountNotFound, []any{agyEditableFixture(860077, "other@example.com")}},
		{"claude-row", "860077", CodeContractMismatch, []any{editableFixture(860077, "account@example.com")}},
		{"duplicate-row", "860077", CodeContractMismatch, []any{agyEditableFixture(860077, "account@example.com"), agyEditableFixture(860077, "account@example.com")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := agyAuthFixtureClient(t, func(*http.Request, int) *http.Response {
				return jsonResponse(200, map[string]any{"total": len(tc.rows), "list": tc.rows})
			}, nil)
			info, err := c.CheckAGYAuthJSON(context.Background(), "supplier-user", "private-password-中文", Target{Account: "account@example.com", RecordID: tc.recordID})
			if tc.code != "" {
				requireSupplierCode(t, err, tc.code)
			} else if err != nil || info.RecordID != "860077" {
				t.Fatalf("wrong AGY identity: %+v %v", info, err)
			}
		})
	}
}

func TestAGYAuthJSONUpdateRefusesIncompleteMetadataAndLocalConflict(t *testing.T) {
	for _, field := range []string{"plan_start_time", "plan_end_time", "register_location"} {
		t.Run(field, func(t *testing.T) {
			row := agyEditableFixture(860077, "account@example.com")
			delete(row["auth_config"].(map[string]any), field)
			c, _ := agyAuthFixtureClient(t, oneRecord(row), nil)
			_, err := c.UpdateAGYAuthJSON(context.Background(), "supplier-user", "private-password-中文", Target{Account: "account@example.com"}, json.RawMessage(agyUpdateTestJSON))
			requireSupplierCode(t, err, CodeContractMismatch)
		})
	}
	guardErr := errors.New("local identity changed")
	guards := 0
	c, _ := agyAuthFixtureClient(t, oneRecord(agyEditableFixture(860077, "account@example.com")), nil)
	_, err := c.UpdateAGYAuthJSON(context.Background(), "supplier-user", "private-password-中文", Target{Account: "account@example.com", BeforeUpdate: func(context.Context, EditInfo) error {
		guards++
		return guardErr
	}}, json.RawMessage(agyUpdateTestJSON))
	if guards != 1 || !errors.Is(err, guardErr) {
		t.Fatal("local guard conflict lost", err)
	}
}

func TestAGYAuthJSONUpdateRechecksEligibilityAtSave(t *testing.T) {
	c, _ := agyAuthFixtureClient(t, func(_ *http.Request, n int) *http.Response {
		row := agyEditableFixture(860077, "account@example.com")
		if n > 1 {
			row["a1_status"] = "using"
		}
		return jsonResponse(200, map[string]any{"total": 1, "list": []any{row}})
	}, nil)
	target := Target{Account: "account@example.com"}
	if info, err := c.CheckAGYAuthJSON(context.Background(), "supplier-user", "private-password-中文", target); err != nil || !info.Editable {
		t.Fatal("preflight should be editable", err)
	}
	_, err := c.UpdateAGYAuthJSON(context.Background(), "supplier-user", "private-password-中文", target, json.RawMessage(agyUpdateTestJSON))
	requireSupplierCode(t, err, CodeNotEditable)
}

func TestAGYAuthJSONUpdateInvalidObjectDoesNotContactSupplier(t *testing.T) {
	c := &Client{transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid AGY Auth JSON reached upstream")
		return nil, nil
	})}
	for _, raw := range []string{"", "null", "[]", "{}", `"{}"`, `{"broken":`, strings.Repeat("x", maxAGYAuthJSONBytes+1)} {
		_, err := c.UpdateAGYAuthJSON(context.Background(), "supplier-user", "private-password-中文", Target{Account: "account@example.com"}, json.RawMessage(raw))
		requireSupplierCode(t, err, CodeInvalidAuthJSON)
	}
}

func TestAGYAuthJSONUpdateOutcomesNeverReplayPUT(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   any
		err    error
		code   string
	}{
		{"accepted", 200, map[string]any{"success": true}, nil, ""},
		{"no-content", 204, nil, nil, ""},
		{"unauthorized", 401, map[string]string{"message": "SECRET"}, nil, CodeUpdateRejected},
		{"body-rejected", 200, map[string]any{"success": false, "message": "SECRET"}, nil, CodeUpdateRejected},
		{"server-error", 503, nil, nil, CodeUpdateUnconfirmed},
		{"malformed-ack", 200, "SECRET", nil, CodeUpdateUnconfirmed},
		{"lost-response", 0, nil, errors.New("SECRET response lost"), CodeUpdateUnconfirmed},
		{"dial-error", 0, nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("SECRET")}, CodeUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			puts := 0
			c, f := agyAuthFixtureClient(t, oneRecord(agyEditableFixture(860077, "account@example.com")), func(*http.Request) (*http.Response, error) {
				puts++
				if tc.err != nil {
					return nil, tc.err
				}
				return jsonResponse(tc.status, tc.body), nil
			})
			info, err := c.UpdateAGYAuthJSON(context.Background(), "supplier-user", "private-password-中文", Target{Account: "account@example.com", RecordID: "860077"}, json.RawMessage(agyUpdateTestJSON))
			if tc.code == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				requireSupplierCode(t, err, tc.code)
			}
			if info.RecordID != "860077" || puts != 1 || f.logins != 1 {
				t.Fatal("AGY mutation retried or lost identity")
			}
		})
	}
}

func TestAGYAuthJSONReadIsBoundedAndReauthenticatesOnce(t *testing.T) {
	c, f := agyAuthFixtureClient(t, func(_ *http.Request, n int) *http.Response {
		if n == 1 {
			return jsonResponse(401, nil)
		}
		return jsonResponse(200, map[string]any{"total": 1, "list": []any{agyEditableFixture(860077, "account@example.com")}})
	}, nil)
	if _, err := c.CheckAGYAuthJSON(context.Background(), "supplier-user", "private-password-中文", Target{Account: "account@example.com"}); err != nil || f.logins != 2 || f.reads != 2 {
		t.Fatal("AGY preflight reauthentication failed", err)
	}
	for _, total := range []any{nil, 1001} {
		t.Run(fmt.Sprint(total), func(t *testing.T) {
			c, f := agyAuthFixtureClient(t, func(*http.Request, int) *http.Response {
				return jsonResponse(200, map[string]any{"total": total, "list": []any{agyEditableFixture(860077, "account@example.com")}})
			}, nil)
			_, err := c.CheckAGYAuthJSON(context.Background(), "supplier-user", "private-password-中文", Target{Account: "account@example.com"})
			requireSupplierCode(t, err, CodeContractMismatch)
			if f.reads != 1 {
				t.Fatal("AGY edit fell back to enumerating inventory")
			}
		})
	}
}

func TestAGYAuthJSONLegacyRegistrationMissingDoesNotDispatchUpdate(t *testing.T) {
	for _, kind := range []string{"absent", "empty", "null", "invalid", "wrong-type"} {
		t.Run(kind, func(t *testing.T) {
			row := agyEditableFixture(860077, "account@example.com")
			config := row["auth_config"].(map[string]any)
			want := CodeAGYRegistrationDateRequired
			switch kind {
			case "absent":
				delete(config, "register_time")
			case "empty":
				config["register_time"] = ""
			case "null":
				config["register_time"] = nil
			case "invalid":
				config["register_time"] = "2026-02-30"
				want = CodeContractMismatch
			case "wrong-type":
				config["register_time"] = 20261201
				want = CodeContractMismatch
			}
			c, _ := agyAuthFixtureClient(t, oneRecord(row), func(*http.Request) (*http.Response, error) {
				t.Fatal("missing or invalid registration date dispatched an upstream update")
				return nil, nil
			})
			target := Target{Account: "account@example.com", RecordID: "860077", BeforeUpdate: func(context.Context, EditInfo) error {
				t.Fatal("missing or invalid registration date reached the write guard")
				return nil
			}}
			if _, err := c.CheckAGYAuthJSON(context.Background(), "supplier-user", "private-password-中文", target); err != nil {
				t.Fatalf("legacy account lookup must still work: %v", err)
			}
			_, err := c.UpdateAGYAuthJSON(context.Background(), "supplier-user", "private-password-中文", target, json.RawMessage(agyUpdateTestJSON))
			requireSupplierCode(t, err, want)
		})
	}
}
