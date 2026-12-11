package supplier

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func agyEditTestValues() AGYAccountEdit {
	return AGYAccountEdit{Plan: "agy/ultra-5x", RegisterTime: "2026-12-01", PlanStartTime: "2026-12-11", PlanEndTime: "2027-06-11", RegisterLocation: "US", Remark: "changed remark"}
}

func TestAGYAccountEditUsesLocalValuesWithoutAccountRead(t *testing.T) {
	for _, mode := range []string{"keep", "replace", "remove"} {
		t.Run(mode, func(t *testing.T) {
			puts, guards := 0, 0
			edit := agyEditTestValues()
			if mode != "keep" {
				proxy := ""
				if mode == "replace" {
					proxy = "http://new:proxy-secret@proxy.example:8080"
				}
				edit.ProxyURL = &proxy
				edit.AuthJSON = json.RawMessage(agyUpdateTestJSON)
			}
			c, f := agyAuthFixtureClient(t, func(*http.Request, int) *http.Response {
				t.Fatal("editing must not fetch upstream account metadata")
				return nil
			}, func(r *http.Request) (*http.Response, error) {
				puts++
				if guards != 1 || r.URL.Path != apiPrefix+"/accounts/860077" || r.GetBody != nil {
					t.Fatal("wrong bound Return ID, missing guard, or replayable PUT")
				}
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				var body map[string]any
				if json.Unmarshal(raw, &body) != nil {
					t.Fatal("invalid edit payload")
				}
				want := map[string]any{"provider": "agy", "account_type": float64(2), "account_id": "account@example.com", "cpa_plan": edit.Plan, "cpa_register_time": edit.RegisterTime, "cpa_plan_start_time": edit.PlanStartTime, "cpa_plan_end_time": edit.PlanEndTime, "cpa_register_location": edit.RegisterLocation, "remark": edit.Remark}
				if mode != "keep" {
					want["cpa_proxy_url"] = *edit.ProxyURL
					want["cpa_auth_json"] = agyUpdateTestJSON
				}
				if !reflect.DeepEqual(body, want) {
					t.Fatal("unexpected outbound fields or changed/unchanged proxy semantics")
				}
				return jsonResponse(200, map[string]string{"msg": "修改成功"}), nil
			})
			target := Target{Account: "account@example.com", RecordID: "860077", BeforeUpdate: func(_ context.Context, info EditInfo) error {
				guards++
				if info.RecordID != "860077" || info.Account != "account@example.com" || info.Plan != edit.Plan {
					t.Fatal("local guard received wrong identity")
				}
				return nil
			}}
			_, err := c.UpdateAGYAccount(context.Background(), "supplier-user", "private-password-中文", target, edit)
			if err != nil || puts != 1 || guards != 1 || f.reads != 0 {
				t.Fatalf("edit did not use one guarded PUT and zero account reads: %v", err)
			}
		})
	}
}

func TestAGYAccountEditInvalidLocalContractNeverContactsSupplier(t *testing.T) {
	c := &Client{transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid edit reached upstream")
		return nil, nil
	})}
	for _, kind := range []string{"missing-id", "invalid-id", "wrong-provider", "dates", "missing-registration", "invalid-registration", "late-registration", "masked-proxy", "invalid-auth", "no-guard"} {
		t.Run(kind, func(t *testing.T) {
			target := Target{Account: "account@example.com", RecordID: "860077", BeforeUpdate: func(context.Context, EditInfo) error { return nil }}
			edit := agyEditTestValues()
			switch kind {
			case "missing-id":
				target.RecordID = ""
			case "invalid-id":
				target.RecordID = "../41214"
			case "wrong-provider":
				edit.Plan = "claude/cc-max-20x"
			case "dates":
				edit.PlanEndTime = "2020-01-01"
			case "missing-registration":
				edit.RegisterTime = ""
			case "invalid-registration":
				edit.RegisterTime = "2026-02-30"
			case "late-registration":
				edit.RegisterTime = "2026-12-12"
			case "masked-proxy":
				proxy := "http://user:****@proxy.example:8080"
				edit.ProxyURL = &proxy
			case "invalid-auth":
				edit.AuthJSON = json.RawMessage("[]")
			case "no-guard":
				target.BeforeUpdate = nil
			}
			if _, err := c.UpdateAGYAccount(context.Background(), "user", "password", target, edit); err == nil {
				t.Fatal("accepted invalid contract")
			}
		})
	}
}

func TestAGYAccountEditNeverReplaysUncertainOrRejectedWrites(t *testing.T) {
	for _, test := range []struct {
		name, code string
		status     int
		err        error
	}{
		{"expired", CodeUpdateRejected, 401, nil},
		{"server-failure", CodeUpdateUnconfirmed, 503, nil},
		{"lost-response", CodeUpdateUnconfirmed, 0, errors.New("private upstream body")},
	} {
		t.Run(test.name, func(t *testing.T) {
			puts := 0
			c, _ := agyAuthFixtureClient(t, nil, func(*http.Request) (*http.Response, error) {
				puts++
				if test.err != nil {
					return nil, test.err
				}
				return jsonResponse(test.status, map[string]string{"message": "private upstream body"}), nil
			})
			target := Target{Account: "account@example.com", RecordID: "860077", BeforeUpdate: func(context.Context, EditInfo) error { return nil }}
			_, err := c.UpdateAGYAccount(context.Background(), "supplier-user", "private-password-中文", target, agyEditTestValues())
			requireSupplierCode(t, err, test.code)
			if puts != 1 || strings.Contains(err.Error(), "private upstream body") {
				t.Fatal("write replayed or raw upstream error escaped")
			}
		})
	}
}

func TestAGYAccountEditGuardFailurePreventsPUT(t *testing.T) {
	c, _ := agyAuthFixtureClient(t, nil, func(*http.Request) (*http.Response, error) { t.Fatal("stale edit dispatched"); return nil, nil })
	conflict := errors.New("account changed")
	target := Target{Account: "account@example.com", RecordID: "860077", BeforeUpdate: func(context.Context, EditInfo) error { return conflict }}
	if _, err := c.UpdateAGYAccount(context.Background(), "supplier-user", "private-password-中文", target, agyEditTestValues()); !errors.Is(err, conflict) {
		t.Fatal("lost local concurrency failure", err)
	}
}
