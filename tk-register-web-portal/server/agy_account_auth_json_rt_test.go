package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"goapi-tk-register/server/internal/agy"
	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

type fakeAGYAuthJSONRT struct {
	email         string
	calls, checks int
	before        func()
	err           error
}

func (f *fakeAGYAuthJSONRT) RefreshAuthJSON(_ context.Context, token string) (agy.Credentials, error) {
	f.calls++
	if f.before != nil {
		f.before()
	}
	auth := agyTestAuth()
	auth["id_token_email"] = f.email
	return agy.Credentials{Email: f.email, AuthJSON: auth}, f.err
}
func (f *fakeAGYAuthJSONRT) TestProxy(context.Context) (agy.ProxyCheck, error) {
	f.checks++
	return agy.ProxyCheck{OK: true, IP: "8.8.8.8", CheckedAt: time.Now().UTC(), ElapsedMS: 5}, nil
}

func TestAGYAuthJSONRTUpdatesOnceWithoutFlowAndKeepsSavedProxy(t *testing.T) {
	a, owner, cookie, csrf, target, collector := setupAGYAccountSync(t)
	// A real submit audit supplies the saved proxy; it is never exposed to UI.
	params := agyTestParameters()
	params["proxy_url"] = "http://proxy-user:proxy-password@8.8.8.8:8080"
	params["account"] = "rt-saved@example.com"
	params["auth_json"].(map[string]any)["id_token_email"] = params["account"]
	a.vendorTransport = vendorRoundTrip(func(_ *http.Request) (*http.Response, error) {
		return remoteResponse(201, `{"id":860078,"alias":"agy-xxxx-20261210002"}`), nil
	})
	w := request(t, a, "POST", "agy/submissions", agySubmissionRequest{VendorID: fmt.Sprint(target.VendorID), ClientRequestKey: "rt-saved-proxy-fixture", Parameters: params}, cookie, csrf)
	requireStatus(t, w, 200)
	target = core.AGYSyncedAccount{}
	if err := a.store.DB.Where("account = ?", params["account"]).First(&target).Error; err != nil {
		t.Fatal(err)
	}
	path := agyAuthFlowPath(target.ID, "/rt", false)
	editor := &fakeAGYAuthEditor{}
	a.agyAccountAuthEditor = editor
	rt := &fakeAGYAuthJSONRT{email: target.Account}
	var seenProxy string
	a.agyAuthJSONRTClient = func(proxy string) (agyAuthJSONRTClient, error) { seenProxy = proxy; return rt, nil }
	meta := request(t, a, "GET", path, nil, cookie, "")
	requireStatus(t, meta, 200)
	if data(t, meta)["has_proxy"] != true || strings.Contains(meta.Body.String(), "proxy-password") || strings.Contains(meta.Body.String(), "proxy-user") {
		t.Fatal("saved proxy was not masked", meta.Body.String())
	}
	var proxyBefore []core.AGYAccountProxyURLAudit
	a.store.DB.Find(&proxyBefore)
	input := map[string]any{"refresh_token": "private-input-rt", "proxy_mode": "saved"}
	rt.before = func() {
		// A second click is blocked before it can refresh or rotate the RT.
		duplicate := request(t, a, "POST", path, input, cookie, csrf)
		requireStatus(t, duplicate, 409)
		if !strings.Contains(duplicate.Body.String(), "AUTH_JSON_UPDATE_RUNNING") {
			t.Fatal(duplicate.Body.String())
		}
	}
	w = request(t, a, "POST", path, input, cookie, csrf)
	requireStatus(t, w, 200)
	if !reflect.DeepEqual(data(t, w), map[string]any{"updated": true}) || seenProxy != params["proxy_url"] || rt.calls != 1 || editor.writes != 1 || collector.targetCalls != 0 {
		t.Fatal("incorrect RT update contract", w.Body.String())
	}
	rows := agyUpdateAudits(t, a)
	if len(rows) != 1 || rows[0].CredentialSource != "refresh_token" || rows[0].Source != "web" || rows[0].ActorID != owner.ID || rows[0].Status != "updated" || rows[0].RefreshStatus != "queued" {
		t.Fatal("RT audit attribution or sync missing")
	}
	job, err := a.store.AGYAccountAuthJSONSyncJob(context.Background(), target.ID, rows[0].ID)
	if err != nil || job.AuthJSONAuditID == nil || *job.AuthJSONAuditID != rows[0].ID {
		t.Fatal("RT update did not enqueue audit-linked sync", err)
	}
	var proxyAfter []core.AGYAccountProxyURLAudit
	a.store.DB.Find(&proxyAfter)
	if !reflect.DeepEqual(proxyBefore, proxyAfter) {
		t.Fatal("temporary proxy changed saved proxy history")
	}
	keys, err := a.redis.Keys(context.Background(), redisPrefix+"agy-credential-flow:*").Result()
	if err != nil || len(keys) != 0 {
		t.Fatal("RT update created a temporary flow")
	}
}

func TestAGYAuthJSONRTProxyModesAndReadOnlyTest(t *testing.T) {
	a, _, cookie, csrf, target, _ := setupAGYAccountSync(t)
	path := agyAuthFlowPath(target.ID, "/rt", false)
	rt := &fakeAGYAuthJSONRT{email: target.Account}
	var proxy string
	a.agyAuthJSONRTClient = func(value string) (agyAuthJSONRTClient, error) { proxy = value; return rt, nil }
	for _, tc := range []struct{ mode, url, want string }{{"saved", "", ""}, {"direct", "", ""}, {"custom", "http://test:secret@8.8.8.8:8080", "http://test:secret@8.8.8.8:8080"}} {
		body := map[string]any{"proxy_mode": tc.mode}
		if tc.mode == "custom" {
			body["proxy_url"] = tc.url
		}
		w := request(t, a, "POST", path+"/proxy-test", body, cookie, csrf)
		requireStatus(t, w, 200)
		if data(t, w)["proxy_check"] == nil || proxy != tc.want {
			t.Fatal("proxy choice not respected")
		}
	}
	if rt.calls != 0 || rt.checks != 3 || len(agyUpdateAudits(t, a)) != 0 {
		t.Fatal("proxy test mutated credentials")
	}
}

func TestAGYAuthJSONRTValidationOwnershipAndFailedPreflightNeverRefresh(t *testing.T) {
	a, _, cookie, csrf, target, _ := setupAGYAccountSync(t)
	path := agyAuthFlowPath(target.ID, "/rt", false)
	rt := &fakeAGYAuthJSONRT{email: target.Account}
	a.agyAuthJSONRTClient = func(string) (agyAuthJSONRTClient, error) { return rt, nil }
	editor := &fakeAGYAuthEditor{}
	a.agyAccountAuthEditor = editor
	for _, body := range []string{`{}`, `{"refresh_token":"a\nb","proxy_mode":"saved"}`, `{"refresh_token":"a","proxy_mode":"saved","proxy_url":""}`, `{"refresh_token":"a","proxy_mode":"direct","proxy_mode":"saved"}`, `{"refresh_token":"a","proxy_mode":"direct","flow_id":"unused"}`, `{"refresh_token":null,"proxy_mode":"direct"}`, `{"refresh_token":"a","proxy_mode":"custom"}`, `{"refresh_token":"a","proxy_mode":"custom","proxy_url":""}`, `{"refresh_token":"a","proxy_mode":"custom","proxy_url":"  "}`} {
		requireStatus(t, request(t, a, "POST", path, json.RawMessage(body), cookie, csrf), 400)
	}
	body := map[string]any{"refresh_token": "test-rt", "proxy_mode": "direct"}
	requireStatus(t, request(t, a, "POST", path, body, nil, ""), 401)
	requireStatus(t, request(t, a, "POST", path, body, cookie, ""), 403)
	_, other, otherCSRF := vendorSession(t, a, "rt-other@example.com", "member")
	requireStatus(t, request(t, a, "POST", path, body, other, otherCSRF), 404)
	editor.checkErr = &supplier.Error{Code: supplier.CodeAGYRegistrationDateRequired, RequestNotSent: true}
	w := request(t, a, "POST", path, body, cookie, csrf)
	requireStatus(t, w, 400)
	if !strings.Contains(w.Body.String(), "REGISTRATION_DATE_REQUIRED") {
		t.Fatal(w.Body.String())
	}
	if rt.calls != 0 || editor.writes != 0 || len(agyUpdateAudits(t, a)) != 0 {
		t.Fatal("invalid request reached credentials or upstream")
	}
}

func TestAGYAuthJSONRTMismatchAndUnconfirmedOutcomeDoNotReplay(t *testing.T) {
	for _, mismatch := range []bool{true, false} {
		a, _, cookie, csrf, target, _ := setupAGYAccountSync(t)
		path := agyAuthFlowPath(target.ID, "/rt", false)
		rt := &fakeAGYAuthJSONRT{email: target.Account}
		if mismatch {
			rt.email = "another@example.com"
		}
		a.agyAuthJSONRTClient = func(string) (agyAuthJSONRTClient, error) { return rt, nil }
		editor := &fakeAGYAuthEditor{err: &supplier.Error{Code: supplier.CodeUpdateUnconfirmed}}
		a.agyAccountAuthEditor = editor
		w := request(t, a, "POST", path, map[string]any{"refresh_token": "private-input-rt", "proxy_mode": "direct"}, cookie, csrf)
		if mismatch {
			requireStatus(t, w, 400)
			if !strings.Contains(w.Body.String(), "AGY_ACCOUNT_MISMATCH") || editor.writes != 0 || len(agyUpdateAudits(t, a)) != 0 {
				t.Fatal("wrong email was used")
			}
		} else {
			requireStatus(t, w, 504)
			rows := agyUpdateAudits(t, a)
			if len(rows) != 1 || rows[0].Status != "unknown" || editor.writes != 1 || rows[0].RefreshStatus != "" {
				t.Fatal("uncertain update was retried or queued")
			}
		}
		if rt.calls != 1 || strings.Contains(w.Body.String(), "private-input-rt") {
			t.Fatal("refresh was replayed or leaked")
		}
	}
}
