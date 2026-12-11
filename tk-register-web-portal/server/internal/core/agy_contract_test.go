package core

import (
	"encoding/json"
	"strings"
	"testing"

	"goapi-tk-register/server/common"
)

func agyValidParameters() map[string]any {
	return map[string]any{"plan": "agy/pro", "account": "agy@example.com", "register_location": "JP", "register_time": "2026-11-30", "plan_start_time": "2026-12-01", "plan_end_time": "2027-01-01",
		"auth_json": map[string]any{"auth_method": "consumer", "id_token_email": "agy@example.com", "token": map[string]any{"access_token": "access-value", "refresh_token": "refresh-value", "expiry": "2027-01-01T00:00:00Z"}}}
}

func TestAGYParameterContractIsIndependentAndPreservesAuth(t *testing.T) {
	params := agyValidParameters()
	auth := params["auth_json"].(map[string]any)
	auth["auth_method"] = "future-enterprise-method"
	auth["extra_property"] = map[string]any{"retain": true}
	raw, _ := common.Marshal(auth)
	params["auth_json"] = string(raw)
	params["account"] = " AGY@EXAMPLE.COM "
	params["proxy_url"] = "socks5://name:pass@127.0.0.1:3000"
	params["plan"] = "agy/ultra-20x"
	normalized, safe, err := ValidateAGYSubmissionInput(params)
	if err != nil {
		t.Fatal(err)
	}
	if normalized["account"] != "agy@example.com" || normalized["auth_json"].(map[string]any)["auth_method"] != "future-enterprise-method" || normalized["auth_json"].(map[string]any)["extra_property"] == nil || safe["auth_json"] != "[REDACTED]" || safe["proxy_url"] != "[REDACTED]" {
		t.Fatal("normalization dropped independent AGY fields or exposed secrets")
	}
	params["auth_json"] = strings.TrimSuffix(string(raw), "}") + `,"large_extension_id":9007199254740993}`
	normalized, _, err = ValidateAGYSubmissionInput(params)
	if err != nil || normalized["auth_json"].(map[string]any)["large_extension_id"] != json.Number("9007199254740993") {
		t.Fatal("Auth JSON extension lost integer precision")
	}
	// The token can be expired while the refresh token remains useful. Validation
	// checks its format, not a speculative upstream freshness policy.
	params = agyValidParameters()
	params["auth_json"].(map[string]any)["token"].(map[string]any)["expiry"] = "2020-01-01T00:00:00+08:00"
	for _, location := range AGYRegistrationLocations() {
		params["register_location"] = location
		if _, _, err := ValidateAGYSubmissionInput(params); err != nil {
			t.Fatalf("documented AGY location %s rejected: %v", location, err)
		}
	}
}

func TestAGYSubmissionPlansPreserveUltraMultipliers(t *testing.T) {
	for _, plan := range []string{"agy/pro", "agy/ultra-5x", "agy/ultra-20x"} {
		t.Run(plan, func(t *testing.T) {
			params := agyValidParameters()
			params["plan"] = plan
			normalized, safe, err := ValidateAGYSubmissionInput(params)
			if err != nil {
				t.Fatal(err)
			}
			if normalized["plan"] != plan || safe["plan"] != plan {
				t.Fatal("the submitted plan multiplier was changed")
			}
		})
	}
}

func TestAGYRegistrationDateIsPreservedAndMayEqualPlanStart(t *testing.T) {
	for _, date := range []string{"2026-11-30", "2026-12-01"} {
		params := agyValidParameters()
		params["register_time"] = date
		normalized, safe, err := ValidateAGYSubmissionInput(params)
		if err != nil || normalized["register_time"] != date || safe["register_time"] != date {
			t.Fatalf("registration date was rejected or changed: %s, %v", date, err)
		}
	}
}

func TestAGYInvalidParametersFailBeforeSubmission(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"Claude plan", func(p map[string]any) { p["plan"] = "claude/cc-max-20x" }},
		{"retired unspecific Ultra plan", func(p map[string]any) { p["plan"] = "agy/ultra" }},
		{"unsupported Ultra multiplier", func(p map[string]any) { p["plan"] = "agy/ultra-10x" }},
		{"Claude password", func(p map[string]any) { p["password"] = "never-needed" }},
		{"missing registration date", func(p map[string]any) { delete(p, "register_time") }},
		{"empty registration date", func(p map[string]any) { p["register_time"] = "" }},
		{"invalid registration date", func(p map[string]any) { p["register_time"] = "2026-02-30" }},
		{"registration timestamp", func(p map[string]any) { p["register_time"] = "2026-11-30T00:00:00Z" }},
		{"registration after plan start", func(p map[string]any) { p["register_time"] = "2026-12-02" }},
		{"bad location", func(p map[string]any) { p["register_location"] = "XX" }},
		{"invalid email", func(p map[string]any) { p["account"] = "not-an-email" }},
		{"mismatched email", func(p map[string]any) { p["account"] = "other@example.com" }},
		{"bad date", func(p map[string]any) { p["plan_start_time"] = "2026-02-31" }},
		{"equal dates", func(p map[string]any) { p["plan_end_time"] = p["plan_start_time"] }},
		{"reverse dates", func(p map[string]any) { p["plan_end_time"] = "2020-01-01" }},
		{"empty auth", func(p map[string]any) { p["auth_json"] = nil }},
		{"auth array", func(p map[string]any) { p["auth_json"] = []any{} }},
		{"auth string malformed", func(p map[string]any) { p["auth_json"] = "{" }},
		{"auth method missing", func(p map[string]any) { delete(p["auth_json"].(map[string]any), "auth_method") }},
		{"token object missing", func(p map[string]any) { delete(p["auth_json"].(map[string]any), "token") }},
		{"access missing", func(p map[string]any) {
			delete(p["auth_json"].(map[string]any)["token"].(map[string]any), "access_token")
		}},
		{"refresh missing", func(p map[string]any) {
			delete(p["auth_json"].(map[string]any)["token"].(map[string]any), "refresh_token")
		}},
		{"expiry wrong format", func(p map[string]any) {
			p["auth_json"].(map[string]any)["token"].(map[string]any)["expiry"] = "2027-01-01"
		}},
		{"auth too large", func(p map[string]any) { p["auth_json"].(map[string]any)["extra"] = strings.Repeat("x", 1<<20) }},
		{"wrong proxy scheme", func(p map[string]any) { p["proxy_url"] = "file:///etc/passwd" }},
		{"proxy query", func(p map[string]any) { p["proxy_url"] = "http://example.com:80?token=value" }},
		{"proxy bad port", func(p map[string]any) { p["proxy_url"] = "socks5://example.com:99999" }},
		{"remark too large", func(p map[string]any) { p["remark"] = strings.Repeat("x", 2001) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			params := agyValidParameters()
			tc.mutate(params)
			_, _, err := ValidateAGYSubmissionInput(params)
			agyRequireCode(t, err, "INVALID_PARAMETERS")
		})
	}
}

func TestAGYAcceptanceRequiresTopLevelValidIDAndAlias(t *testing.T) {
	valid := []string{`{"id":12345,"alias":"agy-a1b2c3","msg":"提交成功"}`, `{"id":"18446744073709551615","alias":"agy-温州润晨-20261210"}`}
	for _, raw := range valid {
		id, alias, ok := parseAGYAcceptance([]byte(raw))
		if !ok || id == "" || alias == "" {
			t.Fatalf("valid AGY result rejected: %s", raw)
		}
	}
	invalid := []string{`null`, `{}`, `{"msg":"提交成功"}`, `{"data":{"id":1,"alias":"agy-one"}}`,
		`{"id":-1,"alias":"agy-one"}`, `{"id":0,"alias":"agy-one"}`, `{"id":1.5,"alias":"agy-one"}`, `{"id":true,"alias":"agy-one"}`,
		`{"id":1e3,"alias":"agy-one"}`, `{"id":"01","alias":"agy-one"}`, `{"id":"","alias":"agy-one"}`, `{"id":18446744073709551616,"alias":"agy-one"}`,
		`{"id":1}`, `{"id":1,"alias":null}`, `{"id":1,"alias":42}`, `{"id":1,"alias":" "}`, `{"id":1,"alias":"agy\nnew"}`}
	for _, raw := range invalid {
		if _, _, ok := parseAGYAcceptance([]byte(raw)); ok {
			t.Fatalf("invalid AGY response accepted: %s", raw)
		}
	}
	raw, _ := json.Marshal(map[string]any{"id": 1, "alias": strings.Repeat("a", 161)})
	if _, _, ok := parseAGYAcceptance(raw); ok {
		t.Fatal("oversized alias accepted")
	}
}
