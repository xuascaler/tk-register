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

	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

func agyWebAuthBody(t *testing.T, account string) json.RawMessage {
	t.Helper()
	auth := agyTestAuth()
	auth["id_token_email"] = account
	auth["large_extension"] = json.Number("9007199254740993")
	raw, err := json.Marshal(map[string]any{"auth_json": auth})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestAGYAuthJSONWebAcceptsEquivalentObjectAndString(t *testing.T) {
	a, _, cookie, csrf, target, _ := setupAGYAccountSync(t)
	fake := &fakeAGYAuthEditor{}
	a.agyAccountAuthEditor = fake
	base := fmt.Sprintf("agy/accounts/%d/auth-json", target.ID)
	body := agyWebAuthBody(t, target.Account)
	requireStatus(t, request(t, a, "POST", base, body, cookie, csrf), 200)
	objectResult := string(fake.raw)
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatal(err)
	}
	stringBody := map[string]any{"auth_json": string(envelope["auth_json"])}
	requireStatus(t, request(t, a, "POST", base, stringBody, cookie, csrf), 200)
	if fake.writes != 2 || string(fake.raw) != objectResult || !strings.Contains(objectResult, "9007199254740993") {
		t.Fatal("object and original JSON string must preserve the same complete credentials")
	}
	if len(agyUpdateAudits(t, a)) != 2 {
		t.Fatal("each successful representation must append an audit")
	}
}

func TestAGYAuthJSONWebOwnerAdminAuditAndNoSynchronization(t *testing.T) {
	a, owner, cookie, csrf, target, collector := setupAGYAccountSync(t)
	fake := &fakeAGYAuthEditor{}
	a.agyAccountAuthEditor = fake
	base := fmt.Sprintf("agy/accounts/%d/auth-json", target.ID)
	before := agyLookupStoredState(t, a)
	get := request(t, a, "GET", base, nil, cookie, "")
	requireStatus(t, get, 200)
	if !strings.Contains(get.Body.String(), `"editable":true`) || fake.checks != 1 || len(agyUpdateAudits(t, a)) != 0 {
		t.Fatal("preflight should be read-only", get.Body.String())
	}
	requireStatus(t, request(t, a, "POST", base, agyWebAuthBody(t, target.Account), cookie, csrf), 200)
	admin, adminCookie, adminCSRF := vendorSession(t, a, "agy-web-auth-admin@example.com", "admin")
	// A personal route is owner-only even when the viewer is an administrator.
	requireStatus(t, request(t, a, "POST", base, agyWebAuthBody(t, target.Account), adminCookie, adminCSRF), 404)
	w := request(t, a, "POST", "admin/"+base, agyWebAuthBody(t, target.Account), adminCookie, adminCSRF)
	requireStatus(t, w, 200)
	var result struct {
		Data struct {
			Updated       bool            `json:"updated"`
			Account       core.AccountDTO `json:"account"`
			RefreshStatus string          `json:"refresh_status"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !result.Data.Updated || result.Data.RefreshStatus != "not_requested" || result.Data.Account.ID != fmt.Sprint(target.ID) || result.Data.Account.AuthJSONUpdatedAt == nil {
		t.Fatal("web response not suitable for account detail", w.Body.String())
	}
	rows := agyUpdateAudits(t, a)
	if len(rows) != 2 || rows[0].ActorID != owner.ID || rows[1].ActorID != admin.ID || rows[1].OwnerID != owner.ID {
		t.Fatal("incorrect owner/actor audit attribution", rows)
	}
	for _, row := range rows {
		if row.Source != "web" || row.Status != "updated" || row.CredentialSource != "json" || row.APITokenID != nil || row.APITokenRevision != nil || row.ExecutionID != nil || row.AuthJSONCiphertext == "" {
			t.Fatal("invalid website audit", row.ID)
		}
	}
	if fake.writes != 2 || collector.targetCalls != 0 || collector.fullCalls != 0 || !strings.Contains(string(fake.raw), "9007199254740993") {
		t.Fatal("unexpected sync or lost credential precision")
	}
	after := agyLookupStoredState(t, a)
	delete(before, "agy_synced_accounts")
	delete(after, "agy_synced_accounts")
	if !reflect.DeepEqual(before, after) {
		t.Fatal("web update changed source/submission/usage/proxy state")
	}
	for _, secret := range []string{"private-agy", "access_token", "refresh_token", "proxy_url"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatal("web result leaked credentials")
		}
	}
}

func TestAGYAuthJSONWebAuthenticationAndInputBoundaries(t *testing.T) {
	a, _, cookie, csrf, target, _ := setupAGYAccountSync(t)
	fake := &fakeAGYAuthEditor{}
	a.agyAccountAuthEditor = fake
	base := fmt.Sprintf("agy/accounts/%d/auth-json", target.ID)
	_, other, otherCSRF := vendorSession(t, a, "agy-auth-other@example.com", "member")
	requireStatus(t, request(t, a, "GET", base, nil, nil, ""), 401)
	requireStatus(t, request(t, a, "GET", base, nil, other, ""), 404)
	requireStatus(t, request(t, a, "POST", base, agyWebAuthBody(t, target.Account), cookie, ""), 403)
	requireStatus(t, request(t, a, "POST", "admin/"+base, agyWebAuthBody(t, target.Account), other, otherCSRF), 403)
	for _, raw := range []string{`{}`, `{"auth_json":{},"auth_json":{}}`, `{"auth_json":{},"flow_id":"1234567890abcdef"}`, `{"auth_json":{},"proxy_url":""}`, `{"auth_json":{},"account":"another@example.com"}`, `{"flow_id":12}`} {
		requireStatus(t, request(t, a, "POST", base, json.RawMessage(raw), cookie, csrf), 400)
	}
	requireStatus(t, request(t, a, "POST", base, agyWebAuthBody(t, "wrong@example.com"), cookie, csrf), 400)
	requireStatus(t, request(t, a, "POST", base+"?extra=true", agyWebAuthBody(t, target.Account), cookie, csrf), 400)
	if fake.calls != 0 || fake.checks != 0 || len(agyUpdateAudits(t, a)) != 0 {
		t.Fatal("invalid request reached supplier or audit")
	}
}

func TestAGYAuthJSONWebPreflightReflectsLatestEligibility(t *testing.T) {
	a, _, cookie, _, target, _ := setupAGYAccountSync(t)
	fake := &fakeAGYAuthEditor{eligibility: &supplier.EditInfo{RecordID: *target.RemoteID, Account: target.Account, Plan: "agy/ultra", Editable: false, Reason: "The supplier has locked this account. Auth JSON cannot be updated."}}
	a.agyAccountAuthEditor = fake
	base := fmt.Sprintf("agy/accounts/%d/auth-json", target.ID)
	w := request(t, a, "GET", base, nil, cookie, "")
	requireStatus(t, w, 200)
	if !strings.Contains(w.Body.String(), `"editable":false`) || !strings.Contains(w.Body.String(), "agy/ultra") || !strings.Contains(w.Body.String(), "locked") || len(agyUpdateAudits(t, a)) != 0 {
		t.Fatal("latest eligibility not returned safely")
	}
	fake.eligibility.RecordID = "999999"
	requireStatus(t, request(t, a, "GET", base, nil, cookie, ""), 409)
}

func TestAGYAuthJSONWebRechecksSessionAndAdminBeforeWrite(t *testing.T) {
	for _, change := range []string{"auth-version", "admin-role", "identity"} {
		t.Run(change, func(t *testing.T) {
			a, owner, cookie, csrf, target, _ := setupAGYAccountSync(t)
			actor := owner
			prefix := ""
			if change == "admin-role" {
				actor, cookie, csrf = vendorSession(t, a, "agy-auth-role@example.com", "admin")
				prefix = "admin/"
			}
			fake := &fakeAGYAuthEditor{before: func(ctx context.Context) {
				switch change {
				case "auth-version":
					if err := a.store.DB.Model(&core.User{}).Where("id = ?", actor.ID).UpdateColumn("auth_version", actor.AuthVersion+1).Error; err != nil {
						t.Fatal(err)
					}
				case "admin-role":
					if err := a.store.DB.Model(&core.User{}).Where("id = ?", actor.ID).UpdateColumn("role", "member").Error; err != nil {
						t.Fatal(err)
					}
				case "identity":
					if err := a.store.DB.Model(&core.AGYSyncedAccount{}).Where("id = ?", target.ID).UpdateColumn("identity_key", "changed").Error; err != nil {
						t.Fatal(err)
					}
				}
			}}
			a.agyAccountAuthEditor = fake
			status := 401
			if change == "identity" {
				status = 409
			}
			w := request(t, a, "POST", fmt.Sprintf("%sagy/accounts/%d/auth-json", prefix, target.ID), agyWebAuthBody(t, target.Account), cookie, csrf)
			requireStatus(t, w, status)
			rows := agyUpdateAudits(t, a)
			if fake.writes != 0 || len(rows) != 1 || rows[0].Status != "failed" {
				t.Fatal("stale session/target dispatched or lost failed audit")
			}
		})
	}
}

func TestAGYAuthJSONWebSharesAPIBudgetAndHandlesUncertainOutcome(t *testing.T) {
	a, owner, cookie, csrf, target, _ := setupAGYAccountSync(t)
	fake := &fakeAGYAuthEditor{}
	a.agyAccountAuthEditor = fake
	base := fmt.Sprintf("agy/accounts/%d/auth-json", target.ID)
	key := redisPrefix + "agy-account-auth-json:rate:POST:" + fmt.Sprint(owner.ID)
	a.redis.Set(context.Background(), key, 100, time.Minute)
	requireStatus(t, request(t, a, "POST", base, agyWebAuthBody(t, target.Account), cookie, csrf), http.StatusTooManyRequests)
	if fake.calls != 0 || len(agyUpdateAudits(t, a)) != 0 {
		t.Fatal("rate limit must precede audit/upstream")
	}
	a.redis.Del(context.Background(), key)
	fake.err = &supplier.Error{Code: supplier.CodeUpdateUnconfirmed}
	requireStatus(t, request(t, a, "POST", base, agyWebAuthBody(t, target.Account), cookie, csrf), 504)
	rows := agyUpdateAudits(t, a)
	if len(rows) != 1 || rows[0].Status != "unknown" {
		t.Fatal("unknown update not audited")
	}
	var saved core.AGYSyncedAccount
	if err := a.store.DB.First(&saved, target.ID).Error; err != nil {
		t.Fatal(err)
	}
	if saved.AuthJSONUpdatedAt != nil {
		t.Fatal("uncertain result stamped successful metadata")
	}
}

func TestAGYAuthJSONWebDecoderRejectsTrailingJSON(t *testing.T) {
	for _, raw := range []string{`{"auth_json":{}} {}`, `{"auth_json":{}} null`, `{"flow_id":"1234567890abcdef"`} {
		if _, _, err := decodeAGYWebAuthJSON(strings.NewReader(raw)); err == nil {
			t.Fatal("accepted malformed or trailing JSON")
		}
	}
}
