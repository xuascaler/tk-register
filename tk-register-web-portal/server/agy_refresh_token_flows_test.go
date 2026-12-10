package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"goapi-tk-register/server/common"
	"goapi-tk-register/server/internal/agy"
	"goapi-tk-register/server/internal/core"
)

type fakeAGYRefreshTokenClient struct {
	fakeAGYOAuth
	refreshCalls atomic.Int32
	onImport     func(context.Context, string) (agy.Credentials, error)
	onImportPlan func(context.Context, string, string) (agy.Credentials, error)
}

func (f *fakeAGYRefreshTokenClient) ImportRefreshTokenWithPlan(ctx context.Context, token, selection string) (agy.Credentials, error) {
	f.refreshCalls.Add(1)
	if f.onImportPlan != nil {
		return f.onImportPlan(ctx, token, selection)
	}
	if f.onImport != nil {
		return f.onImport(ctx, token)
	}
	return agy.Credentials{Email: "agy-account@example.com", AuthJSON: agyTestAuth(), Plan: "agy/pro"}, nil
}

const agyRTImportRoute = "agy/credential-flows/import-rt"

func TestAGYRefreshTokenImportEncryptedFlowAndSubmission(t *testing.T) {
	for _, selection := range []string{"", "auto", "agy/pro", "agy/ultra-5x", "agy/ultra-20x"} {
		for _, proxyURL := range []string{"", "socks5://proxy-user:proxy-password@8.8.8.8:1080"} {
			t.Run(selection+"/"+map[bool]string{true: "direct", false: "proxy"}[proxyURL == ""], func(t *testing.T) {
				finalPlan := "agy/pro"
				if proxyURL != "" {
					finalPlan = "agy/ultra-20x"
				}
				responsePlan := finalPlan
				if selection != "" && selection != "auto" {
					finalPlan = selection
				}
				a, redis, _ := fixture(t)
				admin, _, _ := vendorSession(t, a, "rt-admin@example.com", "admin")
				owner, cookie, csrf := vendorSession(t, a, "rt-owner@example.com", "member")
				_, otherCookie, otherCSRF := vendorSession(t, a, "rt-other@example.com", "member")
				vendor := configuredVendor(t, a, admin.ID)
				fake := &fakeAGYRefreshTokenClient{}
				fake.onImportPlan = func(_ context.Context, token, receivedSelection string) (agy.Credentials, error) {
					expectedSelection := selection
					if expectedSelection == "" {
						expectedSelection = "auto"
					}
					if receivedSelection != expectedSelection {
						t.Error("wrong plan selection sent to RT client")
					}
					if token != "private-agy-refresh-token" {
						t.Error("refresh token was not forwarded intact")
					}
					return agy.Credentials{Email: "AGY-Account@example.com", AuthJSON: agyTestAuth(), Plan: responsePlan}, nil
				}
				a.agyOAuthClient = func(proxy string) (agyOAuthClient, error) {
					if proxy != proxyURL {
						t.Error("import did not use the selected proxy")
					}
					return fake, nil
				}
				input := map[string]string{"vendor_id": vendor.ID, "refresh_token": " private-agy-refresh-token ", "proxy_url": proxyURL}
				if selection != "" {
					input["plan"] = selection
				}
				requireStatus(t, request(t, a, "POST", agyRTImportRoute, input, nil, ""), 401)
				requireStatus(t, request(t, a, "POST", agyRTImportRoute, input, cookie, ""), 403)
				if fake.refreshCalls.Load() != 0 {
					t.Fatal("unauthenticated request reached Google")
				}
				w := request(t, a, "POST", agyRTImportRoute, input, cookie, csrf)
				requireStatus(t, w, 200)
				assertNoAGYSecrets(t, w.Body.String())
				view := data(t, w)
				id, _ := view["flow_id"].(string)
				if id == "" || view["status"] != "ready" || view["account_email"] != "agy-account@example.com" || view["plan"] != finalPlan || view["expires_at"] == nil || view["auth_json"] != nil || view["auth_url"] != nil {
					t.Fatalf("unexpected RT flow view: %v", view)
				}
				sealed, err := redis.Get(agyFlowKey(owner.ID, id))
				if err != nil || !strings.HasPrefix(sealed, "enc:v1:") {
					t.Fatal("RT credentials not encrypted", err)
				}
				assertNoAGYSecrets(t, sealed)
				if redis.TTL(agyFlowKey(owner.ID, id)) < 29*time.Minute || redis.TTL(agyFlowKey(owner.ID, id)) > 30*time.Minute {
					t.Fatal("wrong RT flow expiry")
				}
				if selection == "" {
					// Simulate the encrypted JSON emitted before SelectedPlan existed;
					// the remainder of this test must still load and submit it.
					plain, err := a.store.OpenAGYFlow(owner.ID, id, sealed)
					if err != nil {
						t.Fatal(err)
					}
					var legacy map[string]json.RawMessage
					if err := json.Unmarshal([]byte(plain), &legacy); err != nil {
						t.Fatal(err)
					}
					delete(legacy, "SelectedPlan")
					encoded, err := json.Marshal(legacy)
					if err != nil {
						t.Fatal(err)
					}
					sealed, err = a.store.SealAGYFlow(owner.ID, id, string(encoded))
					if err != nil {
						t.Fatal(err)
					}
					if err := redis.Set(agyFlowKey(owner.ID, id), sealed); err != nil {
						t.Fatal(err)
					}
					redis.SetTTL(agyFlowKey(owner.ID, id), 30*time.Minute)
				}
				flow, _, err := a.loadAGYFlow(context.Background(), owner, id)
				if err != nil || flow.CredentialSource != "refresh_token" || flow.ProxyURL != proxyURL || flow.AuthVersion != owner.AuthVersion || flow.Purpose != "submit" || flow.Verifier != "" || agyRTFlowPlan(flow) != finalPlan {
					t.Fatal("RT flow binding missing", err)
				}
				if selection == "" || selection == "auto" {
					if flow.DetectedPlan != finalPlan || flow.SelectedPlan != "" {
						t.Fatal("automatic flow lost detected plan")
					}
				} else if flow.SelectedPlan != selection || flow.DetectedPlan != "" {
					t.Fatal("manual selection must be bound independently of detection")
				}
				var before int64
				if err := a.store.DB.Model(&core.AGYSubmission{}).Count(&before).Error; err != nil || before != 0 {
					t.Fatal("verification submitted an account", err)
				}
				requireStatus(t, request(t, a, "GET", "agy/credential-flows/"+id, nil, otherCookie, ""), 404)
				var calls atomic.Int32
				a.vendorTransport = vendorRoundTrip(func(r *http.Request) (*http.Response, error) {
					calls.Add(1)
					if r.URL.Path != core.AGYSubmitPath {
						t.Error("RT import used the wrong supplier endpoint")
					}
					var params map[string]any
					if err := common.DecodeJson(r.Body, &params); err != nil {
						t.Error(err)
					}
					if stringValue(params["proxy_url"]) != proxyURL {
						t.Error("bound proxy lost during submission")
					}
					if params["plan"] != finalPlan {
						t.Error("bound effective plan lost during submission")
					}
					auth, _ := params["auth_json"].(map[string]any)
					if auth["id_token_email"] != "agy-account@example.com" {
						t.Error("verified credentials missing")
					}
					return remoteResponse(200, `{"id":860077,"alias":"agy-温州润晨-20261210001"}`), nil
				})
				params := agyTestParameters()
				delete(params, "auth_json")
				delete(params, "plan")
				body := agySubmissionRequest{VendorID: vendor.ID, CredentialFlowID: id, ClientRequestKey: "agy-rt-submit-request-001", Parameters: params}
				requireStatus(t, request(t, a, "POST", "agy/submissions", body, otherCookie, otherCSRF), 404)
				params["proxy_url"] = "http://8.8.4.4:8080"
				requireStatus(t, request(t, a, "POST", "agy/submissions", body, cookie, csrf), 409)
				delete(params, "proxy_url")
				params["auth_json"] = agyTestAuth()
				requireStatus(t, request(t, a, "POST", "agy/submissions", body, cookie, csrf), 400)
				delete(params, "auth_json")
				params["account"] = "another@example.com"
				requireStatus(t, request(t, a, "POST", "agy/submissions", body, cookie, csrf), 400)
				params["account"] = "agy-account@example.com"
				otherPlan := "agy/ultra-5x"
				if finalPlan == otherPlan {
					otherPlan = "agy/pro"
				}
				for _, invalidPlan := range []any{otherPlan, "agy/ultra", "", nil, 1, map[string]any{"plan": finalPlan}} {
					params["plan"] = invalidPlan
					w = request(t, a, "POST", "agy/submissions", body, cookie, csrf)
					requireStatus(t, w, 409)
					if !strings.Contains(w.Body.String(), "AGY_FLOW_PLAN_MISMATCH") || calls.Load() != 0 {
						t.Fatal("unverified client plan reached the supplier")
					}
				}
				delete(params, "plan")
				w = request(t, a, "POST", "agy/submissions", body, cookie, csrf)
				detail := assertAGYPublicIdentity(t, w, "860077", "agy-xxxx-20261210001")
				if detail.Submission.CredentialSource != "refresh_token" || detail.Submission.Plan != finalPlan {
					t.Fatal("RT provenance or effective plan missing from submission")
				}
				params["plan"] = finalPlan
				requireStatus(t, request(t, a, "POST", "agy/submissions", body, cookie, csrf), 200)
				body.ClientRequestKey = "agy-rt-submit-request-002"
				requireStatus(t, request(t, a, "POST", "agy/submissions", body, cookie, csrf), 409)
				if calls.Load() != 1 || fake.refreshCalls.Load() != 1 || fake.calls.Load() != 0 {
					t.Fatal("submission or RT was replayed, or OAuth exchange used")
				}
				var auth core.AGYAccountAuthJSONAudit
				var proxy core.AGYAccountProxyURLAudit
				if err := a.store.DB.First(&auth).Error; err != nil || auth.CredentialSource != "refresh_token" || auth.Operation != "submit" || auth.Status != "accepted" || auth.OwnerID != owner.ID {
					t.Fatal("RT auth audit missing", err)
				}
				if err := a.store.DB.First(&proxy).Error; err != nil || proxy.CredentialSource != "refresh_token" || proxy.OwnerID != owner.ID {
					t.Fatal("RT proxy audit missing", err)
				}
				for _, table := range []string{"agy_submissions", "agy_protocol_executions", "agy_synced_accounts", "agy_account_auth_json_audits", "agy_account_proxy_url_audits", "agy_account_post_submit_sync_jobs"} {
					var count int64
					if err := a.store.DB.Table(table).Count(&count).Error; err != nil || count != 1 {
						t.Fatalf("AGY %s count=%d err=%v", table, count, err)
					}
				}
				for _, table := range []string{"submissions", "protocol_executions", "synced_accounts", "account_auth_json_audits", "account_post_submit_sync_jobs"} {
					var count int64
					if err := a.store.DB.Table(table).Count(&count).Error; err != nil || count != 0 {
						t.Fatalf("Claude %s changed: count=%d err=%v", table, count, err)
					}
				}
				redis.FastForward(31 * time.Minute)
				if _, _, err := a.loadAGYFlow(context.Background(), owner, id); err == nil {
					t.Fatal("expired RT flow remained usable")
				}
			})
		}
	}
}

func TestAGYRefreshTokenRejectsInvalidInputAndUnsafeResults(t *testing.T) {
	a, redis, _ := fixture(t)
	admin, _, _ := vendorSession(t, a, "rt-fail-admin@example.com", "admin")
	owner, cookie, csrf := vendorSession(t, a, "rt-fail-owner@example.com", "member")
	vendor := configuredVendor(t, a, admin.ID)
	fake := &fakeAGYRefreshTokenClient{}
	a.agyOAuthClient = func(string) (agyOAuthClient, error) { return fake, nil }
	for _, token := range []string{"", "   ", "first\nsecond", "contains space", "null\x00token", strings.Repeat("r", 8193)} {
		requireStatus(t, request(t, a, "POST", agyRTImportRoute, map[string]string{"vendor_id": vendor.ID, "refresh_token": token}, cookie, csrf), 400)
	}
	for _, plan := range []any{"Auto", " auto ", "pro", "agy/free", "agy/ultra", "agy/ultra-10x", "unknown", 1, true, []string{"agy/pro"}} {
		w := request(t, a, "POST", agyRTImportRoute, map[string]any{"vendor_id": vendor.ID, "refresh_token": "valid-rt", "plan": plan}, cookie, csrf)
		requireStatus(t, w, 400)
	}
	if fake.refreshCalls.Load() != 0 {
		t.Fatal("invalid token reached Google")
	}
	input := map[string]string{"vendor_id": vendor.ID, "refresh_token": "private-agy-refresh-token"}
	for _, tc := range []struct {
		name string
		fn   func(context.Context, string) (agy.Credentials, error)
	}{
		{"network", func(context.Context, string) (agy.Credentials, error) {
			return agy.Credentials{}, errors.New("private-agy-refresh-token proxy-password")
		}},
		{"email-mismatch", func(context.Context, string) (agy.Credentials, error) {
			return agy.Credentials{Email: "another@example.com", AuthJSON: agyTestAuth()}, nil
		}},
		{"missing-credentials", func(context.Context, string) (agy.Credentials, error) {
			return agy.Credentials{Email: "agy-account@example.com"}, nil
		}},
		{"missing-plan", func(context.Context, string) (agy.Credentials, error) {
			return agy.Credentials{Email: "agy-account@example.com", AuthJSON: agyTestAuth()}, nil
		}},
		{"unsupported-plan", func(context.Context, string) (agy.Credentials, error) {
			return agy.Credentials{Email: "agy-account@example.com", AuthJSON: agyTestAuth(), Plan: "agy/free"}, nil
		}},
		{"retired-plan", func(context.Context, string) (agy.Credentials, error) {
			return agy.Credentials{Email: "agy-account@example.com", AuthJSON: agyTestAuth(), Plan: "agy/ultra"}, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake.onImport = tc.fn
			w := request(t, a, "POST", agyRTImportRoute, input, cookie, csrf)
			requireStatus(t, w, 502)
			assertNoAGYSecrets(t, w.Body.String())
		})
	}
	for _, key := range redis.Keys() {
		if strings.Contains(key, "agy-credential-flow:") {
			t.Fatal("failed verification left a usable credential flow")
		}
	}
	fake.onImport = func(context.Context, string) (agy.Credentials, error) {
		if err := a.store.DB.Model(&core.User{}).Where("id = ?", owner.ID).Update("auth_version", owner.AuthVersion+1).Error; err != nil {
			t.Error(err)
		}
		return agy.Credentials{Email: "agy-account@example.com", AuthJSON: agyTestAuth()}, nil
	}
	requireStatus(t, request(t, a, "POST", agyRTImportRoute, input, cookie, csrf), 401)
	for _, key := range redis.Keys() {
		if strings.Contains(key, "agy-credential-flow:") {
			t.Fatal("revoked login created an RT flow")
		}
	}
}

// An unverified or retired flow plan must not use a replacement supplied by
// either an old browser or a forged request. A fresh validation is required.
func TestAGYRefreshTokenRejectsUnverifiedPlanFlows(t *testing.T) {
	a, _, _ := fixture(t)
	admin, _, _ := vendorSession(t, a, "rt-old-admin@example.com", "admin")
	owner, cookie, csrf := vendorSession(t, a, "rt-old-owner@example.com", "member")
	vendor := configuredVendor(t, a, admin.ID)
	var calls atomic.Int32
	a.vendorTransport = vendorRoundTrip(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return remoteResponse(200, `{"id":860077,"alias":"agy-test-20261210001"}`), nil
	})
	for _, binding := range []struct{ detected, selected string }{
		{"", ""},
		{"agy/free", ""},
		{"agy/ultra", ""},
		{"unknown", ""},
		{"pro", ""},
		{"agy/pro", "agy/ultra"},
		{"agy/ultra-20x", "agy/ultra"},
	} {
		id, err := randomToken()
		if err != nil {
			t.Fatal(err)
		}
		flow := agyFlow{
			ID: id, Provider: "agy", Purpose: "submit", CredentialSource: "refresh_token",
			OwnerID: owner.ID, AuthVersion: owner.AuthVersion, VendorID: vendor.ID,
			ExpiresAt: time.Now().UTC().Add(agyFlowLifetime), Status: "ready",
			AccountEmail: "agy-account@example.com", AuthJSON: agyTestAuth(),
			DetectedPlan: binding.detected, SelectedPlan: binding.selected,
		}
		if err := a.saveAGYFlow(context.Background(), flow, ""); err != nil {
			t.Fatal(err)
		}
		params := agyTestParameters()
		delete(params, "auth_json")
		body := agySubmissionRequest{VendorID: vendor.ID, CredentialFlowID: id, ClientRequestKey: "agy-rt-old-plan-submit-001", Parameters: params}
		w := request(t, a, "POST", "agy/submissions", body, cookie, csrf)
		requireStatus(t, w, 409)
		if !strings.Contains(w.Body.String(), "AGY_PLAN_NOT_DETECTED") {
			t.Fatal("missing detection should require fresh RT validation")
		}
		loaded, _, err := a.loadAGYFlow(context.Background(), owner, id)
		if err != nil || loaded.SubmissionKey != "" {
			t.Fatal("rejected plan consumed the credential flow", err)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("a flow without a detected plan reached the supplier")
	}
	for _, table := range []string{"agy_submissions", "agy_protocol_executions", "agy_account_auth_json_audits", "agy_account_post_submit_sync_jobs"} {
		var count int64
		if err := a.store.DB.Table(table).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("invalid plan created %s data: count=%d err=%v", table, count, err)
		}
	}
}
