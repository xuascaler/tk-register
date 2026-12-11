package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"goapi-tk-register/server/common"
	"goapi-tk-register/server/internal/agy"
	"goapi-tk-register/server/internal/core"
)

type fakeAGYOAuth struct {
	calls           atomic.Int32
	checks          atomic.Int32
	err             error
	entered, resume chan struct{}
}

func (f *fakeAGYOAuth) Exchange(ctx context.Context, code, verifier string) (agy.Credentials, error) {
	f.calls.Add(1)
	if f.entered != nil {
		close(f.entered)
		select {
		case <-f.resume:
		case <-ctx.Done():
			return agy.Credentials{}, ctx.Err()
		}
	}
	if f.err != nil {
		return agy.Credentials{}, f.err
	}
	return agy.Credentials{Email: "agy-account@example.com", AuthJSON: agyTestAuth()}, nil
}

func (f *fakeAGYOAuth) TestProxy(context.Context) (agy.ProxyCheck, error) {
	f.checks.Add(1)
	return agy.ProxyCheck{OK: true, IP: "8.8.8.8", CheckedAt: time.Now().UTC(), ElapsedMS: 10}, nil
}

func agyTestAuth() map[string]any {
	return map[string]any{"auth_method": "consumer", "id_token_email": "agy-account@example.com", "token": map[string]any{
		"access_token": "private-agy-access-token", "refresh_token": "private-agy-refresh-token", "expiry": "2026-12-20T10:00:00Z",
	}}
}

func agyTestParameters() map[string]any {
	return map[string]any{"account": "agy-account@example.com", "plan": "agy/pro", "register_location": "VN", "register_time": "2026-11-30", "plan_start_time": "2026-12-01", "plan_end_time": "2027-01-01", "auth_json": agyTestAuth()}
}

func agyTestDetail(t *testing.T, w *httptest.ResponseRecorder) core.AGYSubmissionDetail {
	t.Helper()
	var body struct {
		Data core.AGYSubmissionDetail `json:"data"`
	}
	if err := common.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Data
}

func assertNoAGYSecrets(t *testing.T, raw string) {
	t.Helper()
	for _, secret := range []string{"private-agy-access-token", "private-agy-refresh-token", "proxy-password", "mock-platform-access-token"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("secret leaked: %s", secret)
		}
	}
}

func assertNoAGYSupplierName(t *testing.T, raw string) {
	t.Helper()
	if strings.Contains(raw, "温州润晨") || strings.Contains(strings.ToLower(raw), `\u6e29\u5dde\u6da6\u6668`) {
		t.Fatal("upstream supplier name exposed in the AGY response")
	}
}

func assertAGYPublicIdentity(t *testing.T, w *httptest.ResponseRecorder, accountID, alias string) core.AGYSubmissionDetail {
	t.Helper()
	requireStatus(t, w, 200)
	assertNoAGYSecrets(t, w.Body.String())
	assertNoAGYSupplierName(t, w.Body.String())
	detail := agyTestDetail(t, w)
	if detail.Submission.Status != "accepted" || detail.Submission.RemoteID == nil || *detail.Submission.RemoteID != accountID || detail.Submission.RemoteAlias == nil || *detail.Submission.RemoteAlias != alias {
		t.Fatalf("AGY response changed the account ID or alias suffix: %+v", detail.Submission)
	}
	if len(detail.Executions) != 1 {
		t.Fatal("AGY acceptance lost its execution history")
	}
	for _, execution := range detail.Executions {
		if result, ok := execution.Result.(map[string]any); !ok || result["alias"] != alias || result["id"] != accountID {
			t.Fatalf("execution returned a different public identity: %+v", result)
		}
	}
	return detail
}

func startTestAGYFlow(t *testing.T, a *app, cookie *http.Cookie, csrf, vendor string) (string, string) {
	t.Helper()
	w := request(t, a, "POST", "agy/credential-flows", map[string]any{"vendor_id": vendor, "proxy_url": "socks5://proxy-user:proxy-password@8.8.8.8:1080"}, cookie, csrf)
	requireStatus(t, w, 200)
	view := data(t, w)
	authURL, err := url.Parse(view["auth_url"].(string))
	if err != nil {
		t.Fatal(err)
	}
	callback := "http://localhost:8085/callback?" + url.Values{"state": {authURL.Query().Get("state")}, "code": {"private-google-code"}}.Encode()
	return view["flow_id"].(string), callback
}

func TestAGYUploadRoutesPersistIdentityWithoutClaudeSideEffects(t *testing.T) {
	a, _, _ := fixture(t)
	admin, adminCookie, _ := vendorSession(t, a, "agy-admin@example.com", "admin")
	owner, cookie, csrf := vendorSession(t, a, "agy-owner@example.com", "member")
	_, otherCookie, _ := vendorSession(t, a, "agy-other@example.com", "member")
	vendor := configuredVendor(t, a, admin.ID)
	if err := a.store.DB.Model(&core.Vendor{}).Where("id = ?", vendor.ID).Update("name", "TK 温州润晨").Error; err != nil {
		t.Fatal(err)
	}
	vendors := request(t, a, "GET", "agy/vendors", nil, cookie, "")
	requireStatus(t, vendors, 200)
	assertNoAGYSupplierName(t, vendors.Body.String())
	if !strings.Contains(vendors.Body.String(), "TK xxxx") {
		t.Fatal("AGY vendor name was not masked")
	}
	var calls atomic.Int32
	a.vendorTransport = vendorRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.URL.Path != core.AGYSubmitPath || r.Header.Get("Authorization") != "Bearer mock-platform-access-token" {
			t.Error("wrong AGY destination or token")
		}
		return remoteResponse(201, `{"id":9007199254740993,"alias":"agy-温州润晨-20261210001","msg":"提交成功"}`), nil
	})
	body := agySubmissionRequest{VendorID: vendor.ID, ClientRequestKey: "agy-upload-request-001", Parameters: agyTestParameters()}
	requireStatus(t, request(t, a, "POST", "agy/submissions", body, cookie, ""), 403)
	w := request(t, a, "POST", "agy/submissions", body, cookie, csrf)
	detail := assertAGYPublicIdentity(t, w, "9007199254740993", "agy-xxxx-20261210001")
	w = request(t, a, "POST", "agy/submissions", body, cookie, csrf)
	replay := assertAGYPublicIdentity(t, w, "9007199254740993", "agy-xxxx-20261210001")
	if replay.Submission.ID != detail.Submission.ID {
		t.Fatal("web replay created a different submission")
	}
	if calls.Load() != 1 {
		t.Fatal("submission replayed upstream")
	}
	for _, table := range []string{"submissions", "protocol_executions", "synced_accounts", "account_post_submit_sync_jobs"} {
		var count int64
		if err := a.store.DB.Table(table).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("Claude table %s changed: %d %v", table, count, err)
		}
	}
	var record core.AGYSubmission
	if err := a.store.DB.First(&record).Error; err != nil || record.UserID != owner.ID {
		t.Fatal("owner missing", err)
	}
	if record.RemoteAlias == nil || *record.RemoteAlias != "agy-温州润晨-20261210001" {
		t.Fatal("original upstream alias was lost from internal history")
	}
	assertNoAGYSecrets(t, record.ParametersJSON+record.SecretParametersCiphertext)
	requireStatus(t, request(t, a, "GET", "agy/submissions/"+detail.Submission.ID, nil, otherCookie, ""), 404)
	requireStatus(t, request(t, a, "GET", "admin/agy/submissions/"+detail.Submission.ID, nil, cookie, ""), 403)
	for _, reader := range []struct {
		prefix string
		cookie *http.Cookie
	}{{"", cookie}, {"admin/", adminCookie}} {
		assertAGYPublicIdentity(t, request(t, a, "GET", reader.prefix+"agy/submissions/"+detail.Submission.ID, nil, reader.cookie, ""), "9007199254740993", "agy-xxxx-20261210001")
		for _, query := range []string{"", "?search=" + url.QueryEscape("agy-xxxx-20261210001")} {
			w = request(t, a, "GET", reader.prefix+"agy/submissions"+query, nil, reader.cookie, "")
			requireStatus(t, w, 200)
			assertNoAGYSupplierName(t, w.Body.String())
			var page struct {
				Data core.AGYSubmissionPage `json:"data"`
			}
			if err := common.Unmarshal(w.Body.Bytes(), &page); err != nil || page.Data.Total != 1 || len(page.Data.Items) != 1 {
				t.Fatal("AGY history or masked alias search failed", w.Body.String())
			}
			item := page.Data.Items[0]
			if item.RemoteID == nil || *item.RemoteID != "9007199254740993" || item.RemoteAlias == nil || *item.RemoteAlias != "agy-xxxx-20261210001" {
				t.Fatalf("history altered the ID or alias suffix: %+v", item)
			}
		}
	}
	if calls.Load() != 1 {
		t.Fatal("reading or searching history sent an upstream request")
	}
}

func TestAGYFlowEncryptionBindingAndOneExchange(t *testing.T) {
	a, redis, _ := fixture(t)
	admin, _, _ := vendorSession(t, a, "agy-flow-admin@example.com", "admin")
	owner, cookie, csrf := vendorSession(t, a, "agy-flow-owner@example.com", "member")
	_, otherCookie, otherCSRF := vendorSession(t, a, "agy-flow-other@example.com", "member")
	vendor := configuredVendor(t, a, admin.ID)
	fake := &fakeAGYOAuth{}
	a.agyOAuthClient = func(proxy string) (agyOAuthClient, error) {
		if proxy != "socks5://proxy-user:proxy-password@8.8.8.8:1080" {
			t.Error("proxy changed")
		}
		return fake, nil
	}
	id, callback := startTestAGYFlow(t, a, cookie, csrf, vendor.ID)
	key := agyFlowKey(owner.ID, id)
	sealed, err := redis.Get(key)
	if err != nil {
		t.Fatal(err)
	}
	assertNoAGYSecrets(t, sealed)
	if redis.TTL(key) > 30*time.Minute || redis.TTL(key) < 29*time.Minute {
		t.Fatal("wrong flow expiry")
	}
	requireStatus(t, request(t, a, "POST", "agy/credential-flows/"+id+"/exchange", map[string]string{"callback_url": callback}, otherCookie, otherCSRF), 404)
	badCallback, _ := url.Parse(callback)
	q := badCallback.Query()
	q.Set("state", "incorrect")
	badCallback.RawQuery = q.Encode()
	requireStatus(t, request(t, a, "POST", "agy/credential-flows/"+id+"/exchange", map[string]string{"callback_url": badCallback.String()}, cookie, csrf), 400)
	if fake.calls.Load() != 0 {
		t.Fatal("invalid callback reached Google")
	}
	redis.FastForward(10 * time.Minute)
	for i := 0; i < 2; i++ {
		w := request(t, a, "POST", "agy/credential-flows/"+id+"/exchange", map[string]string{"callback_url": callback}, cookie, csrf)
		requireStatus(t, w, 200)
		assertNoAGYSecrets(t, w.Body.String())
		if data(t, w)["account_email"] != "agy-account@example.com" {
			t.Fatal("Google email missing")
		}
	}
	if fake.calls.Load() != 1 || fake.checks.Load() != 1 {
		t.Fatal("exchange or proxy test repeated")
	}
	if redis.TTL(key) > 20*time.Minute {
		t.Fatal("flow lifetime extended")
	}
	sealed, _ = redis.Get(key)
	assertNoAGYSecrets(t, sealed)
	f, _, err := a.loadAGYFlow(context.Background(), owner, id)
	if err != nil || f.AuthJSON == nil || f.Verifier != "" {
		t.Fatal("ready credentials not encrypted/persisted", err)
	}
	changedUser := *owner
	changedUser.AuthVersion++
	if _, _, err := a.loadAGYFlow(context.Background(), &changedUser, id); err == nil {
		t.Fatal("stale auth version accepted")
	}
	redis.FastForward(21 * time.Minute)
	requireStatus(t, request(t, a, "GET", "agy/credential-flows/"+id, nil, cookie, ""), 404)
}

func TestAGYFlowSubmitCannotOverrideIdentityProxyOrCredentials(t *testing.T) {
	a, _, _ := fixture(t)
	admin, _, _ := vendorSession(t, a, "agy-submit-admin@example.com", "admin")
	_, cookie, csrf := vendorSession(t, a, "agy-submit-owner@example.com", "member")
	vendor := configuredVendor(t, a, admin.ID)
	fake := &fakeAGYOAuth{}
	a.agyOAuthClient = func(string) (agyOAuthClient, error) { return fake, nil }
	id, callback := startTestAGYFlow(t, a, cookie, csrf, vendor.ID)
	requireStatus(t, request(t, a, "POST", "agy/credential-flows/"+id+"/exchange", map[string]string{"callback_url": callback}, cookie, csrf), 200)
	var calls atomic.Int32
	a.vendorTransport = vendorRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		var params map[string]any
		if err := common.DecodeJson(r.Body, &params); err != nil {
			t.Error(err)
		}
		if params["proxy_url"] != "socks5://proxy-user:proxy-password@8.8.8.8:1080" {
			t.Error("bound proxy not forwarded")
		}
		auth, _ := params["auth_json"].(map[string]any)
		if auth["id_token_email"] != "agy-account@example.com" {
			t.Error("bound credentials missing")
		}
		return remoteResponse(200, `{"id":12345,"alias":"agy-a1b2c3","msg":"提交成功"}`), nil
	})
	params := agyTestParameters()
	body := agySubmissionRequest{VendorID: vendor.ID, CredentialFlowID: id, ClientRequestKey: "agy-flow-submit-request-001", Parameters: params}
	requireStatus(t, request(t, a, "POST", "agy/submissions", body, cookie, csrf), 400) // client credentials cannot override.
	delete(params, "auth_json")
	params["account"] = "different@example.com"
	requireStatus(t, request(t, a, "POST", "agy/submissions", body, cookie, csrf), 400)
	params["account"] = "agy-account@example.com"
	params["proxy_url"] = "http://8.8.4.4:8080"
	requireStatus(t, request(t, a, "POST", "agy/submissions", body, cookie, csrf), 409)
	delete(params, "proxy_url")
	params["plan"] = "claude/cc-max-20x"
	requireStatus(t, request(t, a, "POST", "agy/submissions", body, cookie, csrf), 400)
	if calls.Load() != 0 {
		t.Fatal("invalid submission reached vendor")
	}
	params["plan"] = "agy/pro"
	w := request(t, a, "POST", "agy/submissions", body, cookie, csrf)
	requireStatus(t, w, 200)
	if agyTestDetail(t, w).Submission.CredentialSource != "oauth" {
		t.Fatal("OAuth provenance missing")
	}
	requireStatus(t, request(t, a, "POST", "agy/submissions", body, cookie, csrf), 200)
	body.ClientRequestKey = "agy-flow-submit-request-002"
	requireStatus(t, request(t, a, "POST", "agy/submissions", body, cookie, csrf), 409)
	if calls.Load() != 1 {
		t.Fatal("flow resubmitted")
	}
}

func TestAGYConcurrentAndUncertainExchangesAreNotRepeated(t *testing.T) {
	a, _, _ := fixture(t)
	admin, _, _ := vendorSession(t, a, "agy-concurrent-admin@example.com", "admin")
	_, cookie, csrf := vendorSession(t, a, "agy-concurrent-owner@example.com", "member")
	vendor := configuredVendor(t, a, admin.ID)
	fake := &fakeAGYOAuth{entered: make(chan struct{}), resume: make(chan struct{}), err: errors.New("exchange response lost")}
	a.agyOAuthClient = func(string) (agyOAuthClient, error) { return fake, nil }
	id, callback := startTestAGYFlow(t, a, cookie, csrf, vendor.ID)
	route := "agy/credential-flows/" + id + "/exchange"
	body := map[string]string{"callback_url": callback}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- request(t, a, "POST", route, body, cookie, csrf) }()
	select {
	case <-fake.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("exchange not started")
	}
	w := request(t, a, "POST", route, body, cookie, csrf)
	close(fake.resume)
	requireStatus(t, w, 409)
	requireStatus(t, <-done, 502)
	requireStatus(t, request(t, a, "POST", route, body, cookie, csrf), 409)
	if fake.calls.Load() != 1 {
		t.Fatal("uncertain exchange retried")
	}
}

func TestAGYPublicAPIBindsOwnerAndDoesNotUseClientIdempotencyKey(t *testing.T) {
	a, _, _ := fixture(t)
	admin, _, _ := vendorSession(t, a, "agy-api-admin@example.com", "admin")
	owner, cookie, csrf := vendorSession(t, a, "agy-api-owner@example.com", "member")
	configuredVendor(t, a, admin.ID)
	token, err := a.store.GenerateAPIToken(context.Background(), owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	a.vendorTransport = vendorRoundTrip(func(r *http.Request) (*http.Response, error) {
		attempt := calls.Add(1)
		if r.URL.Path != core.AGYSubmitPath {
			t.Error("AGY API sent to the wrong vendor endpoint")
		}
		if r.Header.Get("Authorization") == "Bearer "+token.PlaintextToken {
			t.Error("user token forwarded")
		}
		if len(r.Header.Values("Idempotency-Key")) != 0 {
			t.Error("client idempotency key forwarded upstream")
		}
		return remoteResponse(200, fmt.Sprintf(`{"id":%d,"alias":"agy-温州润晨-20261210%03d"}`, 12344+attempt, attempt)), nil
	})
	params := agyTestParameters()
	call := func(parameters map[string]any, key string) *httptest.ResponseRecorder {
		raw, err := json.Marshal(parameters)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", agyAccountsAPIPath, strings.NewReader(string(raw)))
		r.Header.Set("Authorization", "Bearer "+token.PlaintextToken)
		r.Header.Set("Content-Type", "application/json")
		if key != "" {
			r.Header.Set("Idempotency-Key", key)
		}
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		return w
	}
	requireStatus(t, request(t, a, "POST", "v1/vendors/tk-register-0/agy/accounts", params, cookie, csrf), 401)
	if err := a.store.DB.Model(&core.UserAPIToken{}).Where("user_id = ?", owner.ID).Update("scope", core.ClaudeSubmitScope).Error; err != nil {
		t.Fatal(err)
	}
	requireStatus(t, call(params, ""), 403)
	if calls.Load() != 0 {
		t.Fatal("unauthorized API request reached upstream")
	}
	if err := a.store.DB.Model(&core.UserAPIToken{}).Where("user_id = ?", owner.ID).Update("scope", core.DefaultAPITokenScope).Error; err != nil {
		t.Fatal(err)
	}
	submissions := map[string]bool{}
	for i, tc := range []struct{ account, key string }{
		{"agy-account@example.com", ""},
		{"agy-second@example.com", "agy-api-shared-client-key"},
		{"agy-third@example.com", "agy-api-shared-client-key"},
	} {
		parameters := agyTestParameters()
		parameters["account"] = tc.account
		parameters["auth_json"].(map[string]any)["id_token_email"] = tc.account
		w := call(parameters, tc.key)
		detail := assertAGYPublicIdentity(t, w, fmt.Sprint(12345+i), fmt.Sprintf("agy-xxxx-20261210%03d", i+1))
		if detail.Submission.Account != tc.account || submissions[detail.Submission.ID] {
			t.Fatal("distinct API requests reused a submission or account")
		}
		submissions[detail.Submission.ID] = true
		if w.Header().Get("X-Submission-ID") != detail.Submission.ID {
			t.Fatal("missing or incorrect submission identifier")
		}
		duplicate := call(parameters, tc.key)
		requireStatus(t, duplicate, 409)
		if dataErrorCode(t, duplicate) != "ACCOUNT_ALREADY_SUBMITTED" {
			t.Fatal("accepted account was replayed or rejected for the client key instead of account occupancy")
		}
		if calls.Load() != int32(i+1) {
			t.Fatal("duplicate accepted account was sent upstream")
		}
	}
	var saved []core.AGYSubmission
	if err := a.store.DB.Find(&saved).Error; err != nil || len(saved) != 3 {
		t.Fatal("API did not save one submission for each distinct account", err)
	}
	for _, record := range saved {
		if record.UserID != owner.ID || record.APITokenID == nil || fmt.Sprint(*record.APITokenID) != token.Token.ID || record.Source != "api" {
			t.Fatal("API owner or token attribution missing")
		}
	}
	for _, table := range []string{"submissions", "protocol_executions", "synced_accounts", "account_post_submit_sync_jobs"} {
		var count int64
		if err := a.store.DB.Table(table).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("AGY API changed Claude table %s: %d %v", table, count, err)
		}
	}
}

func TestAGYPublicAPINewAttemptsRetainAccountResultProtection(t *testing.T) {
	for _, tc := range []struct {
		name           string
		upstreamStatus int
		firstStatus    string
		canRetry       bool
	}{
		{"definite rejection", 400, "failed", true},
		{"unconfirmed result", 503, "unknown", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _, _ := fixture(t)
			admin, _, _ := vendorSession(t, a, "agy-retry-admin@example.com", "admin")
			owner, _, _ := vendorSession(t, a, "agy-retry-owner@example.com", "member")
			configuredVendor(t, a, admin.ID)
			token, err := a.store.GenerateAPIToken(context.Background(), owner.ID)
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			a.vendorTransport = vendorRoundTrip(func(r *http.Request) (*http.Response, error) {
				if len(r.Header.Values("Idempotency-Key")) != 0 {
					t.Error("client idempotency key forwarded upstream")
				}
				if calls.Add(1) == 1 {
					return remoteResponse(tc.upstreamStatus, `{"error":"submission unavailable"}`), nil
				}
				return remoteResponse(200, `{"id":12345,"alias":"agy-温州润晨-20261210999"}`), nil
			})
			raw, err := json.Marshal(agyTestParameters())
			if err != nil {
				t.Fatal(err)
			}
			call := func() *httptest.ResponseRecorder {
				r := httptest.NewRequest("POST", agyAccountsAPIPath, strings.NewReader(string(raw)))
				r.Header.Set("Authorization", "Bearer "+token.PlaintextToken)
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Idempotency-Key", "agy-api-unchanged-client-key")
				w := httptest.NewRecorder()
				a.Handler().ServeHTTP(w, r)
				return w
			}
			first := call()
			requireStatus(t, first, 200)
			initial := agyTestDetail(t, first)
			if initial.Submission.Status != tc.firstStatus || calls.Load() != 1 {
				t.Fatalf("unexpected initial API result: %s", initial.Submission.Status)
			}
			second := call()
			wantSubmissions := int64(1)
			if tc.canRetry {
				retried := assertAGYPublicIdentity(t, second, "12345", "agy-xxxx-20261210999")
				if retried.Submission.ID == initial.Submission.ID || calls.Load() != 2 {
					t.Fatal("explicit retry after rejection reused the failed submission")
				}
				wantSubmissions = 2
			} else {
				requireStatus(t, second, 409)
				if dataErrorCode(t, second) != "AGY_RESULT_UNCONFIRMED" || calls.Load() != 1 {
					t.Fatal("unconfirmed account was sent again or its saved result replayed")
				}
			}
			var count int64
			if err := a.store.DB.Model(&core.AGYSubmission{}).Count(&count).Error; err != nil || count != wantSubmissions {
				t.Fatalf("unexpected saved submission count: %d, error: %v", count, err)
			}
		})
	}
}

func TestAGYExchangeRechecksRevocationBeforeSavingCredentials(t *testing.T) {
	a, redis, _ := fixture(t)
	admin, _, _ := vendorSession(t, a, "agy-revocation-admin@example.com", "admin")
	owner, cookie, csrf := vendorSession(t, a, "agy-revocation-owner@example.com", "member")
	vendor := configuredVendor(t, a, admin.ID)
	fake := &fakeAGYOAuth{entered: make(chan struct{}), resume: make(chan struct{})}
	a.agyOAuthClient = func(string) (agyOAuthClient, error) { return fake, nil }
	id, callback := startTestAGYFlow(t, a, cookie, csrf, vendor.ID)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- request(t, a, "POST", "agy/credential-flows/"+id+"/exchange", map[string]string{"callback_url": callback}, cookie, csrf)
	}()
	select {
	case <-fake.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("exchange not started")
	}
	err := a.store.DB.Model(&core.User{}).Where("id = ?", owner.ID).Update("auth_version", owner.AuthVersion+1).Error
	close(fake.resume)
	if err != nil {
		t.Fatal(err)
	}
	requireStatus(t, <-done, 401)
	sealed, err := redis.Get(agyFlowKey(owner.ID, id))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := a.store.OpenAGYFlow(owner.ID, id, sealed)
	if err != nil {
		t.Fatal(err)
	}
	var stored agyFlow
	if err := json.Unmarshal([]byte(plain), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Status == "ready" || stored.AuthJSON != nil {
		t.Fatal("revoked request retained usable credentials")
	}
	if fake.calls.Load() != 1 {
		t.Fatal("authorization was repeated")
	}
}

func TestAGYCallbackValidation(t *testing.T) {
	for _, callback := range []string{
		"bare-code", "https://evil.example/callback?code=x&state=correct", "http://localhost:8085/callback?code=x&state=wrong",
		"http://localhost:8085/callback?code=x&code=y&state=correct", "http://localhost:8085/callback?code=x&state=correct&state=correct",
		"http://user@localhost:8085/callback?code=x&state=correct", "http://localhost:8085/callback?code=x&state=correct#fragment",
	} {
		if _, err := agyCallback(callback, "correct"); err == nil {
			t.Fatalf("invalid callback accepted: %s", callback)
		}
	}
	code, err := agyCallback("http://localhost:8085/callback?code=valid-code&state=correct&scope=email", "correct")
	if err != nil || code != "valid-code" {
		t.Fatal("valid callback rejected", err)
	}
}
