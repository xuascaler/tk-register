package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"goapi-tk-register/server/internal/agy"
	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

func agyAuthFlowPath(id uint64, action string, admin bool) string {
	prefix := "agy/accounts/"
	if admin {
		prefix = "admin/" + prefix
	}
	return prefix + fmt.Sprint(id) + "/auth-json" + action
}

func startAGYAuthFlowTest(t *testing.T, a *app, target core.AGYSyncedAccount, cookie *http.Cookie, csrf string, admin bool) (string, string) {
	t.Helper()
	w := request(t, a, "POST", agyAuthFlowPath(target.ID, "/flows/start", admin), map[string]any{"proxy_url": "socks5://proxy-user:proxy-password@8.8.8.8:1080"}, cookie, csrf)
	requireStatus(t, w, 200)
	assertNoAGYSecrets(t, w.Body.String())
	value := data(t, w)
	id, _ := value["flow_id"].(string)
	authorization, err := url.Parse(fmt.Sprint(value["auth_url"]))
	if err != nil || id == "" || authorization.Host != "accounts.google.com" {
		t.Fatal("invalid update flow", w.Body.String())
	}
	q := url.Values{"code": {"private-update-code"}, "state": {authorization.Query().Get("state")}}
	return id, "http://localhost:8085/callback?" + q.Encode()
}

func exchangeAGYAuthFlowTest(t *testing.T, a *app, target core.AGYSyncedAccount, cookie *http.Cookie, csrf string, admin bool, id, callback string) {
	t.Helper()
	w := request(t, a, "POST", agyAuthFlowPath(target.ID, "/flows/"+id+"/exchange", admin), map[string]any{"callback_url": callback}, cookie, csrf)
	requireStatus(t, w, 200)
	assertNoAGYSecrets(t, w.Body.String())
	if data(t, w)["status"] != "ready" || data(t, w)["account_email"] != target.Account {
		t.Fatal(w.Body.String())
	}
}

func TestAGYAuthJSONFlowUpdatesOnceAndRetainsEncryptedHistory(t *testing.T) {
	a, owner, cookie, csrf, target, collector := setupAGYAccountSync(t)
	editor := &fakeAGYAuthEditor{}
	a.agyAccountAuthEditor = editor
	oauth := &fakeAGYOAuth{}
	a.agyOAuthClient = func(proxy string) (agyOAuthClient, error) {
		if proxy != "socks5://proxy-user:proxy-password@8.8.8.8:1080" {
			t.Error("authorization proxy changed")
		}
		return oauth, nil
	}
	before := agyLookupStoredState(t, a)
	var proxyBefore []core.AGYAccountProxyURLAudit
	if err := a.store.DB.Order("id").Find(&proxyBefore).Error; err != nil {
		t.Fatal(err)
	}
	id, callback := startAGYAuthFlowTest(t, a, target, cookie, csrf, false)
	sealed := a.redis.Get(context.Background(), agyFlowKey(owner.ID, id)).Val()
	assertNoAGYSecrets(t, sealed)
	ttl := a.redis.TTL(context.Background(), agyFlowKey(owner.ID, id)).Val()
	if ttl > 30*time.Minute || ttl < 29*time.Minute {
		t.Fatal("invalid update flow lifetime", ttl)
	}
	exchangeAGYAuthFlowTest(t, a, target, cookie, csrf, false, id, callback)
	exchangeAGYAuthFlowTest(t, a, target, cookie, csrf, false, id, callback)
	if oauth.calls.Load() != 1 || oauth.checks.Load() != 1 {
		t.Fatal("OAuth exchange or proxy test replayed")
	}
	w := request(t, a, "POST", agyAuthFlowPath(target.ID, "", false), map[string]any{"flow_id": id}, cookie, csrf)
	requireStatus(t, w, 200)
	assertNoAGYSecrets(t, w.Body.String())
	if data(t, w)["updated"] != true || data(t, w)["refresh_status"] != "not_requested" || editor.writes != 1 || collector.targetCalls != 0 {
		t.Fatal("update or collection contract failed", w.Body.String())
	}
	rows := agyUpdateAudits(t, a)
	if len(rows) != 1 || rows[0].Source != "web" || rows[0].CredentialSource != "oauth" || rows[0].ActorID != owner.ID || rows[0].OwnerID != owner.ID || rows[0].Status != "updated" {
		t.Fatal("incorrect authorization audit", rows)
	}
	view := request(t, a, "GET", agyAuthFlowPath(target.ID, "/flows/"+id, false), nil, cookie, "")
	requireStatus(t, view, 200)
	if data(t, view)["status"] != "updated" || data(t, view)["result"] == nil {
		t.Fatal("cannot restore completed update", view.Body.String())
	}
	assertNoAGYSecrets(t, view.Body.String())
	f, _, err := a.loadAGYFlow(context.Background(), owner, id)
	if err != nil || f.AuthJSON != nil || f.ProxyURL != "" || f.Verifier != "" {
		t.Fatal("completed flow retained temporary credentials", err)
	}
	requireStatus(t, request(t, a, "POST", agyAuthFlowPath(target.ID, "", false), map[string]any{"flow_id": id}, cookie, csrf), 409)
	requireStatus(t, request(t, a, "POST", agyAuthFlowPath(target.ID, "/flows/"+id+"/exchange", false), map[string]any{"callback_url": callback}, cookie, csrf), 409)
	if editor.writes != 1 || len(agyUpdateAudits(t, a)) != 1 || oauth.calls.Load() != 1 {
		t.Fatal("finished flow replayed")
	}
	after := agyLookupStoredState(t, a)
	for _, table := range []string{"agy_submissions", "agy_protocol_executions", "agy_account_snapshots", "agy_account_post_submit_sync_jobs"} {
		if !reflect.DeepEqual(before[table], after[table]) {
			t.Fatal("update changed unrelated history", table)
		}
	}
	var proxyAfter []core.AGYAccountProxyURLAudit
	if err := a.store.DB.Order("id").Find(&proxyAfter).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(proxyBefore, proxyAfter) {
		t.Fatal("authorization proxy changed stored account proxy history")
	}
}

func TestAGYAuthJSONFlowCannotCrossSubmissionOwnerOrManagementSurface(t *testing.T) {
	a, owner, cookie, csrf, target, _ := setupAGYAccountSync(t)
	a.agyAccountAuthEditor = &fakeAGYAuthEditor{}
	oauth := &fakeAGYOAuth{}
	a.agyOAuthClient = func(string) (agyOAuthClient, error) { return oauth, nil }
	id, callback := startAGYAuthFlowTest(t, a, target, cookie, csrf, false)
	_, other, otherCSRF := vendorSession(t, a, "agy-update-other@example.com", "member")
	_, adminCookie, adminCSRF := vendorSession(t, a, "agy-update-admin@example.com", "admin")
	requireStatus(t, request(t, a, "GET", "agy/credential-flows/"+id, nil, cookie, ""), 404)
	requireStatus(t, request(t, a, "POST", "agy/credential-flows/"+id+"/exchange", map[string]any{"callback_url": callback}, cookie, csrf), 404)
	requireStatus(t, request(t, a, "GET", agyAuthFlowPath(target.ID, "/flows/"+id, false), nil, other, ""), 404)
	requireStatus(t, request(t, a, "POST", agyAuthFlowPath(target.ID, "/flows/"+id+"/exchange", false), map[string]any{"callback_url": callback}, other, otherCSRF), 404)
	requireStatus(t, request(t, a, "GET", agyAuthFlowPath(target.ID, "/flows/"+id, true), nil, adminCookie, ""), 404)
	exchangeAGYAuthFlowTest(t, a, target, cookie, csrf, false, id, callback)
	requireStatus(t, request(t, a, "POST", "agy/submissions", agySubmissionRequest{VendorID: fmt.Sprint(target.VendorID), ClientRequestKey: "update-cannot-submit-agy", CredentialFlowID: id, Parameters: agyTestParameters()}, cookie, csrf), 404)
	// A normal submit authorization cannot be imported into an account update.
	submitID, submitCallback := startTestAGYFlow(t, a, cookie, csrf, fmt.Sprint(target.VendorID))
	requireStatus(t, request(t, a, "POST", agyAuthFlowPath(target.ID, "/flows/"+submitID+"/exchange", false), map[string]any{"callback_url": submitCallback}, cookie, csrf), 404)
	requireStatus(t, request(t, a, "POST", agyAuthFlowPath(target.ID, "", false), map[string]any{"flow_id": submitID}, cookie, csrf), 404)
	// An admin's authorization is bound to that administrator and admin route.
	adminID, adminCallback := startAGYAuthFlowTest(t, a, target, adminCookie, adminCSRF, true)
	requireStatus(t, request(t, a, "GET", agyAuthFlowPath(target.ID, "/flows/"+adminID, false), nil, cookie, ""), 404)
	exchangeAGYAuthFlowTest(t, a, target, adminCookie, adminCSRF, true, adminID, adminCallback)
	w := request(t, a, "POST", agyAuthFlowPath(target.ID, "", true), map[string]any{"flow_id": adminID}, adminCookie, adminCSRF)
	requireStatus(t, w, 200)
	rows := agyUpdateAudits(t, a)
	if len(rows) != 1 || rows[0].OwnerID != owner.ID || rows[0].ActorID == owner.ID || rows[0].CredentialSource != "oauth" {
		t.Fatal("admin attribution lost", rows)
	}
}

type wrongEmailAGYAuthFlowClient struct{ fakeAGYOAuth }

func (f *wrongEmailAGYAuthFlowClient) Exchange(ctx context.Context, code, verifier string) (agy.Credentials, error) {
	value, err := f.fakeAGYOAuth.Exchange(ctx, code, verifier)
	value.Email = "another-google@example.com"
	value.AuthJSON["id_token_email"] = value.Email
	return value, err
}

func TestAGYAuthJSONFlowWrongGoogleIdentityAndInvalidCallbackNeverWrite(t *testing.T) {
	a, owner, cookie, csrf, target, _ := setupAGYAccountSync(t)
	editor := &fakeAGYAuthEditor{}
	a.agyAccountAuthEditor = editor
	oauth := &wrongEmailAGYAuthFlowClient{}
	a.agyOAuthClient = func(string) (agyOAuthClient, error) { return oauth, nil }
	id, callback := startAGYAuthFlowTest(t, a, target, cookie, csrf, false)
	path := agyAuthFlowPath(target.ID, "/flows/"+id+"/exchange", false)
	bad, _ := url.Parse(callback)
	q := bad.Query()
	q.Set("state", "wrong")
	bad.RawQuery = q.Encode()
	requireStatus(t, request(t, a, "POST", path, map[string]any{"callback_url": bad.String()}, cookie, csrf), 400)
	requireStatus(t, request(t, a, "POST", path, map[string]any{"callback_url": callback, "proxy_url": "http://8.8.4.4:1080"}, cookie, csrf), 400)
	if oauth.calls.Load() != 0 {
		t.Fatal("invalid request exchanged Google code")
	}
	w := request(t, a, "POST", path, map[string]any{"callback_url": callback}, cookie, csrf)
	requireStatus(t, w, 400)
	if !strings.Contains(w.Body.String(), "AGY_ACCOUNT_MISMATCH") {
		t.Fatal(w.Body.String())
	}
	f, _, err := a.loadAGYFlow(context.Background(), owner, id)
	if err != nil || f.Status != "exchange_failed" || f.AuthJSON != nil || f.Verifier != "" {
		t.Fatal("wrong identity became usable", err)
	}
	requireStatus(t, request(t, a, "POST", path, map[string]any{"callback_url": callback}, cookie, csrf), 409)
	requireStatus(t, request(t, a, "POST", agyAuthFlowPath(target.ID, "", false), map[string]any{"flow_id": id}, cookie, csrf), 409)
	if editor.writes != 0 || len(agyUpdateAudits(t, a)) != 0 || oauth.calls.Load() != 1 {
		t.Fatal("invalid flow dispatched")
	}
}

func TestAGYAuthJSONFlowUnknownResultIsRecoverableAndNeverReplayed(t *testing.T) {
	a, _, cookie, csrf, target, _ := setupAGYAccountSync(t)
	editor := &fakeAGYAuthEditor{err: &supplier.Error{Code: supplier.CodeUpdateUnconfirmed}}
	a.agyAccountAuthEditor = editor
	a.agyOAuthClient = func(string) (agyOAuthClient, error) { return &fakeAGYOAuth{}, nil }
	id, callback := startAGYAuthFlowTest(t, a, target, cookie, csrf, false)
	exchangeAGYAuthFlowTest(t, a, target, cookie, csrf, false, id, callback)
	w := request(t, a, "POST", agyAuthFlowPath(target.ID, "", false), map[string]any{"flow_id": id}, cookie, csrf)
	requireStatus(t, w, 504)
	view := request(t, a, "GET", agyAuthFlowPath(target.ID, "/flows/"+id, false), nil, cookie, "")
	requireStatus(t, view, 200)
	if data(t, view)["status"] != "unknown" {
		t.Fatal("unknown write not retained", view.Body.String())
	}
	requireStatus(t, request(t, a, "POST", agyAuthFlowPath(target.ID, "", false), map[string]any{"flow_id": id}, cookie, csrf), 409)
	rows := agyUpdateAudits(t, a)
	if editor.writes != 1 || len(rows) != 1 || rows[0].Status != "unknown" {
		t.Fatal("ambiguous write replayed", rows)
	}
}

func TestAGYAuthJSONFlowBindingRecheckedBeforeSupplierWrite(t *testing.T) {
	a, owner, cookie, csrf, target, _ := setupAGYAccountSync(t)
	a.agyAccountAuthEditor = &fakeAGYAuthEditor{}
	a.agyOAuthClient = func(string) (agyOAuthClient, error) { return &fakeAGYOAuth{}, nil }
	id, callback := startAGYAuthFlowTest(t, a, target, cookie, csrf, false)
	exchangeAGYAuthFlowTest(t, a, target, cookie, csrf, false, id, callback)
	resolved, err := a.resolveAGYAuthJSONFlow(context.Background(), owner, target, false, id)
	if err != nil {
		t.Fatal(err)
	}
	defer resolved.release()
	if err := a.store.DB.Model(&core.AGYSyncedAccount{}).Where("id = ?", target.ID).UpdateColumn("identity_key", "changed-identity").Error; err != nil {
		t.Fatal(err)
	}
	if err := resolved.beforeWrite(context.Background(), a, owner); err == nil {
		t.Fatal("stale binding accepted")
	}
	f, _, err := a.loadAGYFlow(context.Background(), owner, id)
	if err != nil || f.Status != "ready" {
		t.Fatal("failed preflight consumed authorization", err)
	}
}

func TestAGYAuthJSONFlowInterruptedDispatchCannotBeReopened(t *testing.T) {
	a, owner, cookie, csrf, target, _ := setupAGYAccountSync(t)
	a.agyAccountAuthEditor = &fakeAGYAuthEditor{}
	a.agyOAuthClient = func(string) (agyOAuthClient, error) { return &fakeAGYOAuth{}, nil }
	id, callback := startAGYAuthFlowTest(t, a, target, cookie, csrf, false)
	exchangeAGYAuthFlowTest(t, a, target, cookie, csrf, false, id, callback)
	resolved, err := a.resolveAGYAuthJSONFlow(context.Background(), owner, target, false, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := resolved.beforeWrite(context.Background(), a, owner); err != nil {
		resolved.release()
		t.Fatal(err)
	}
	// Simulate process interruption after dispatch was persisted, before finish.
	resolved.release()
	view := request(t, a, "GET", agyAuthFlowPath(target.ID, "/flows/"+id, false), nil, cookie, "")
	requireStatus(t, view, 200)
	if data(t, view)["status"] != "updating" {
		t.Fatal("interrupted dispatch became ready", view.Body.String())
	}
	requireStatus(t, request(t, a, "POST", agyAuthFlowPath(target.ID, "", false), map[string]any{"flow_id": id}, cookie, csrf), 409)
	requireStatus(t, request(t, a, "POST", agyAuthFlowPath(target.ID, "/flows/"+id+"/exchange", false), map[string]any{"callback_url": callback}, cookie, csrf), 409)
}

func TestAGYAuthJSONFlowSessionRevocationBlocksDispatch(t *testing.T) {
	a, owner, cookie, csrf, target, _ := setupAGYAccountSync(t)
	a.agyAccountAuthEditor = &fakeAGYAuthEditor{}
	a.agyOAuthClient = func(string) (agyOAuthClient, error) { return &fakeAGYOAuth{}, nil }
	id, callback := startAGYAuthFlowTest(t, a, target, cookie, csrf, false)
	exchangeAGYAuthFlowTest(t, a, target, cookie, csrf, false, id, callback)
	resolved, err := a.resolveAGYAuthJSONFlow(context.Background(), owner, target, false, id)
	if err != nil {
		t.Fatal(err)
	}
	defer resolved.release()
	if err := a.store.DB.Model(&core.User{}).Where("id = ?", owner.ID).UpdateColumn("auth_version", owner.AuthVersion+1).Error; err != nil {
		t.Fatal(err)
	}
	if err := resolved.beforeWrite(context.Background(), a, owner); err == nil {
		t.Fatal("revoked session dispatched update")
	}
	f, _, err := a.loadAGYFlow(context.Background(), owner, id)
	if err != nil || f.Status != "ready" {
		t.Fatal("revoked session consumed update flow", err)
	}
}
