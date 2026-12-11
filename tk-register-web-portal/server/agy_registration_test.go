package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

func TestAGYRegistrationDateIsRequiredBeforeWebOrAPISubmission(t *testing.T) {
	a, _, _ := fixture(t)
	admin, _, _ := vendorSession(t, a, "agy-registration-admin@example.com", "admin")
	owner, cookie, csrf := vendorSession(t, a, "agy-registration-owner@example.com", "member")
	vendor := configuredVendor(t, a, admin.ID)
	token := lookupToken(t, a, owner.ID)
	calls := 0
	a.vendorTransport = vendorRoundTrip(func(*http.Request) (*http.Response, error) {
		calls++
		return remoteResponse(200, `{"id":12345,"alias":"agy-safe-12345"}`), nil
	})
	params := agyTestParameters()
	delete(params, "register_time")
	w := request(t, a, "POST", "agy/submissions", agySubmissionRequest{VendorID: vendor.ID, ClientRequestKey: "agy-missing-registration-web", Parameters: params}, cookie, csrf)
	requireStatus(t, w, 400)
	if dataErrorCode(t, w) != "INVALID_PARAMETERS" || !strings.Contains(w.Body.String(), "register_time") {
		t.Fatal("web request did not identify the missing registration date", w.Body.String())
	}
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	w = apiRequest(t, a, "POST", agyAccountsAPIPath, token.PlaintextToken, "application/json", string(raw))
	requireStatus(t, w, 400)
	if dataErrorCode(t, w) != "INVALID_PARAMETERS" || !strings.Contains(w.Body.String(), "register_time") || calls != 0 {
		t.Fatal("invalid API request contacted upstream or lost its validation error", w.Body.String())
	}
}

func TestAGYRegistrationDateLegacyEditAPIAndWebPreserveSavedDate(t *testing.T) {
	for _, useAPI := range []bool{false, true} {
		t.Run(fmt.Sprintf("api=%t", useAPI), func(t *testing.T) {
			a, owner, cookie, csrf, target, _ := setupAGYAccountSync(t)
			fake := &fakeAGYEditor{}
			a.agyAccountEditor = fake
			token := lookupToken(t, a, owner.ID)
			var original core.AGYSubmission
			if err := a.store.DB.First(&original, *target.CurrentSubmissionID).Error; err != nil {
				t.Fatal(err)
			}
			var params map[string]any
			if err := json.Unmarshal([]byte(original.ParametersJSON), &params); err != nil {
				t.Fatal(err)
			}
			delete(params, "register_time")
			legacy, err := json.Marshal(params)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.store.DB.Model(&original).Update("parameters_json", string(legacy)).Error; err != nil {
				t.Fatal(err)
			}
			path := fmt.Sprintf("agy/accounts/%d/edit", target.ID)
			form := agyEditForm(t, a, cookie, path)
			if form.RegisterTime != "" {
				t.Fatal("legacy GET invented a registration date")
			}
			history := request(t, a, "GET", fmt.Sprintf("agy/submissions/%d", original.ID), nil, cookie, "")
			requireStatus(t, history, 200)
			changes := map[string]any{"remark": "edited legacy account"}
			var register any
			// The same lifecycle covers the web decoder and public API patch merge.
			for step := 0; step < 4; step++ {
				fields := map[string]any{}
				for key, value := range changes {
					fields[key] = value
				}
				if step == 1 {
					register = "2026-11-15"
				}
				if step == 2 {
					register = nil
					fields["remark"] = "second edit"
				}
				if step == 3 {
					register = "2026-11-14"
				}
				if register != nil {
					fields["register_time"] = register
				}
				if !useAPI {
					form = agyEditForm(t, a, cookie, path)
					body := agyEditBody(form)
					for key, value := range fields {
						body[key] = value
					}
					fields = body
				}
				var status, code int
				var responseCode string
				if useAPI {
					w := apiRequest(t, a, "POST", agyAccountEditAPIPath, token.PlaintextToken, "application/json", agyEditAPIBody(t, owner.Email, target.Account, fields))
					status = w.Code
					if status != 200 {
						responseCode = dataErrorCode(t, w)
					}
				} else {
					w := request(t, a, "POST", path, fields, cookie, csrf)
					status = w.Code
					if status != 200 {
						responseCode = dataErrorCode(t, w)
					}
				}
				code = 200
				if step == 0 || step == 3 {
					code = 400
				}
				if status != code {
					t.Fatalf("step %d: got HTTP %d (%s), expected %d", step, status, responseCode, code)
				}
				if step == 0 && (responseCode != "REGISTRATION_DATE_REQUIRED" || fake.calls != 0 || len(agyEditAudits(t, a)) != 0) {
					t.Fatal("missing legacy date was not rejected before upstream/audit")
				}
				if step == 1 || step == 2 {
					fresh := agyEditForm(t, a, cookie, path)
					if fresh.RegisterTime != "2026-11-15" || fake.edit.RegisterTime != fresh.RegisterTime {
						t.Fatal("registration date did not survive outgoing update and fresh GET")
					}
				}
			}
			if fake.writes != 2 || len(agyEditAudits(t, a)) != 2 {
				t.Fatal("immutable registration date was changed or requests were retried")
			}
			var saved core.AGYSubmission
			if err := a.store.DB.First(&saved, original.ID).Error; err != nil || saved.ParametersJSON != string(legacy) {
				t.Fatal("legacy submission history was overwritten", err)
			}
		})
	}
}

func TestAGYMissingUpstreamRegistrationDateIsAnActionableError(t *testing.T) {
	p := agyAuthJSONProblem(&supplier.Error{Code: supplier.CodeAGYRegistrationDateRequired})
	if p.status != 400 || p.code != "REGISTRATION_DATE_REQUIRED" || !strings.Contains(p.message, "register_time") {
		t.Fatalf("missing registration date was treated as an uncertain write: %+v", p)
	}
}
