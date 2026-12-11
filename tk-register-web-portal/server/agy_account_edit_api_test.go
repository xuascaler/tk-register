package main

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

func agyEditAPIBody(t *testing.T, username, account string, fields map[string]any) string {
	t.Helper()
	values := map[string]any{"username": username, "account": account}
	for key, value := range fields {
		values[key] = value
	}
	raw, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func agyEditAudits(t *testing.T, a *app) []core.AGYAccountEditAudit {
	t.Helper()
	var rows []core.AGYAccountEditAudit
	if err := a.store.DB.Order("id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestAGYAccountEditAPIPartialUpdatesQueueWithoutChangingObservedData(t *testing.T) {
	a, owner, cookie, _, target, collector := setupAGYAccountSync(t)
	fake := &fakeAGYEditor{}
	a.agyAccountEditor = fake
	token := lookupToken(t, a, owner.ID)
	form := agyEditForm(t, a, cookie, fmt.Sprintf("agy/accounts/%d/edit", target.ID))
	before := agyLookupStoredState(t, a)
	ctx := context.Background()
	if err := a.redis.Set(ctx, accountSyncLeaseKey, "claude-collector", time.Hour).Err(); err != nil {
		t.Fatal(err)
	}
	for i, changes := range []map[string]any{{"plan": "agy/ultra-5x"}, {"remark": "only this remark"}} {
		w := apiRequest(t, a, "POST", agyAccountEditAPIPath, token.PlaintextToken, "application/json; charset=utf-8", agyEditAPIBody(t, strings.ToUpper(owner.Email), " "+strings.ToUpper(target.Account)+" ", changes))
		requireStatus(t, w, 200)
		var response struct {
			Success bool `json:"success"`
			Data    struct {
				Updated       bool                `json:"updated"`
				LocalSaved    bool                `json:"local_saved"`
				AuditID       string              `json:"audit_id"`
				SyncJobID     string              `json:"sync_job_id"`
				RefreshStatus string              `json:"refresh_status"`
				Account       accountLookupResult `json:"account"`
			} `json:"data"`
		}
		if json.Unmarshal(w.Body.Bytes(), &response) != nil || !response.Success || !response.Data.Updated || !response.Data.LocalSaved || response.Data.RefreshStatus != "queued" || response.Data.SyncJobID == "" || response.Data.AuditID == "" || response.Data.Account.Plan != form.Plan || response.Data.Account.Username != owner.Email || response.Data.Account.Vendor != "tk-register-0" {
			t.Fatal("edit result did not preserve observed plan or queue sync", w.Body.String())
		}
		if w.Header().Get("X-Account-Edit-Audit-ID") != response.Data.AuditID || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("missing private/correlation headers")
		}
		if fake.edit.Plan != "agy/ultra-5x" || fake.edit.RegisterLocation != form.RegisterLocation || fake.edit.PlanStartTime != form.PlanStartTime || fake.edit.PlanEndTime != form.PlanEndTime || fake.edit.ProxyURL != nil || len(fake.edit.AuthJSON) != 0 {
			t.Fatal("omitted fields did not preserve current configuration")
		}
		if i == 1 && fake.edit.Remark != "only this remark" {
			t.Fatal("partial remark update was not sent")
		}
		rows := agyEditAudits(t, a)
		if len(rows) != i+1 {
			t.Fatal("edit audit did not append")
		}
		audit := rows[i]
		if audit.Status != "updated" || audit.Source != "api" || audit.ActorID != owner.ID || audit.APITokenID == nil || fmt.Sprint(*audit.APITokenID) != token.Token.ID || audit.APITokenRevision == nil || *audit.APITokenRevision != token.Token.Revision || audit.AuthJSONAuditID != nil || audit.ProxyURLAuditID != nil {
			t.Fatal("incorrect API audit or unchanged secret audit")
		}
		jobID, err := strconv.ParseUint(response.Data.SyncJobID, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		job := readAGYSyncJob(t, a, jobID)
		if job.Source != "edit" || job.EditAuditID == nil || *job.EditAuditID != audit.ID || job.SubmissionTriggerID != nil || job.SubmissionID != *target.CurrentSubmissionID || job.Status != "pending" {
			t.Fatal("edit job lost audit/binding or collided with submit job")
		}
		for _, secret := range []string{token.PlaintextToken, "identity_key", `"auth_json":`, `"proxy_url":`, "supplier_record_id"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("edit response leaked secret/internal field", secret)
			}
		}
	}
	after := agyLookupStoredState(t, a)
	delete(before, "agy_account_post_submit_sync_jobs")
	delete(after, "agy_account_post_submit_sync_jobs")
	if !reflect.DeepEqual(before, after) || fake.writes != 2 || collector.targetCalls != 0 || collector.fullCalls != 0 {
		t.Fatal("edit changed observed account/history or performed immediate collection")
	}
	if a.redis.Exists(ctx, agyAccountSyncLeaseKey).Val() != 0 || a.redis.Get(ctx, accountSyncLeaseKey).Val() != "claude-collector" {
		t.Fatal("edit leaked AGY lease or touched Claude lease")
	}
}

func TestAGYAccountEditAPIExplicitClearsAndAuthAppendEncryptedAudits(t *testing.T) {
	a, owner, _, _, target, _ := setupAGYAccountSync(t)
	fake := &fakeAGYEditor{}
	a.agyAccountEditor = fake
	token := lookupToken(t, a, owner.ID)
	auth := agyTestAuth()
	auth["id_token_email"] = target.Account
	auth["extension"] = json.Number("9007199254740993")
	raw, _ := json.Marshal(auth)
	w := apiRequest(t, a, "POST", agyAccountEditAPIPath, token.PlaintextToken, "application/json", agyEditAPIBody(t, owner.Email, target.Account, map[string]any{"auth_json": string(raw), "proxy_url": "", "remark": ""}))
	requireStatus(t, w, 200)
	if fake.edit.ProxyURL == nil || *fake.edit.ProxyURL != "" || fake.edit.Remark != "" || !strings.Contains(string(fake.edit.AuthJSON), "9007199254740993") {
		t.Fatal("explicit clears or auth document precision lost")
	}
	audit := agyEditAudits(t, a)[0]
	if audit.AuthJSONAuditID == nil || audit.ProxyURLAuditID == nil {
		t.Fatal("missing child audit")
	}
	var authAudit core.AGYAccountAuthJSONAudit
	var proxyAudit core.AGYAccountProxyURLAudit
	if err := a.store.DB.First(&authAudit, *audit.AuthJSONAuditID).Error; err != nil {
		t.Fatal(err)
	}
	if err := a.store.DB.First(&proxyAudit, *audit.ProxyURLAuditID).Error; err != nil {
		t.Fatal(err)
	}
	if authAudit.Source != "api" || proxyAudit.Source != "api" || authAudit.Status != "updated" || proxyAudit.Status != "updated" || authAudit.APITokenID == nil || proxyAudit.APITokenID == nil || authAudit.APITokenRevision == nil || authAudit.AuthJSONCiphertext == "" || proxyAudit.ProxyURLCiphertext == "" {
		t.Fatal("child audits lack API attribution, encryption or result")
	}
	if strings.Contains(authAudit.AuthJSONCiphertext, "access_token") || strings.Contains(proxyAudit.ProxyURLCiphertext, "proxy_url") || strings.Contains(audit.AfterJSON, "refresh_token") {
		t.Fatal("plaintext credentials persisted in public audit fields")
	}
}

func TestAGYAccountEditAPIEnvelopeOwnershipAndValidation(t *testing.T) {
	a, owner, cookie, csrf, target, _ := setupAGYAccountSync(t)
	fake := &fakeAGYEditor{}
	a.agyAccountEditor = fake
	token := lookupToken(t, a, owner.ID)
	body := agyEditAPIBody(t, owner.Email, target.Account, map[string]any{"remark": "edit"})
	for _, bearer := range []string{"", "invalid"} {
		requireStatus(t, apiRequest(t, a, "POST", agyAccountEditAPIPath, bearer, "application/json", body), 401)
	}
	requireStatus(t, request(t, a, "POST", strings.TrimPrefix(agyAccountEditAPIPath, basePath+"/api/"), json.RawMessage(body), cookie, csrf), 401)
	admin, _, _ := vendorSession(t, a, "agy-edit-api-admin@example.com", "admin")
	adminToken := lookupToken(t, a, admin.ID)
	for _, username := range []string{owner.Email, admin.Email} {
		requireStatus(t, apiRequest(t, a, "POST", agyAccountEditAPIPath, adminToken.PlaintextToken, "application/json", agyEditAPIBody(t, username, target.Account, map[string]any{"remark": "edit"})), 404)
	}
	for _, tc := range []struct {
		method, path, contentType, body string
		status                          int
	}{
		{"GET", agyAccountEditAPIPath, "application/json", body, 405},
		{"POST", agyAccountEditAPIPath + "?plan=agy/pro", "application/json", body, 400},
		{"POST", agyAccountEditAPIPath, "text/plain", body, 415},
		{"POST", agyAccountEditAPIPath, "application/json", body + "{}", 400},
		{"POST", agyAccountEditAPIPath, "application/json", `{"remark":"duplicate",` + body[1:], 400},
	} {
		requireStatus(t, apiRequest(t, a, tc.method, tc.path, token.PlaintextToken, tc.contentType, tc.body), tc.status)
	}
	invalid := []map[string]any{
		{}, {"revision": "not-required"}, {"register_location": "JP"}, {"account_id": "41169"},
		{"plan": ""}, {"plan": "unsupported"}, {"plan_start_time": ""}, {"plan_end_time": ""}, {"plan_start_time": "2099-01-01"},
		{"auth_json": ""}, {"auth_json": "null"}, {"auth_json": map[string]any{}}, {"proxy_url": "not a proxy"},
	}
	for _, field := range []string{"plan", "plan_start_time", "plan_end_time", "remark", "auth_json", "proxy_url", "username", "account"} {
		invalid = append(invalid, map[string]any{"remark": "edit", field: nil})
	}
	for _, fields := range invalid {
		requireStatus(t, apiRequest(t, a, "POST", agyAccountEditAPIPath, token.PlaintextToken, "application/json", agyEditAPIBody(t, owner.Email, target.Account, fields)), 400)
	}
	if err := a.store.DB.Model(&core.UserAPIToken{}).Where("user_id = ?", owner.ID).UpdateColumn("scope", core.AGYSubmitScope).Error; err != nil {
		t.Fatal(err)
	}
	w := apiRequest(t, a, "POST", agyAccountEditAPIPath, token.PlaintextToken, "application/json", body)
	requireStatus(t, w, 403)
	if !strings.Contains(w.Header().Get("WWW-Authenticate"), core.AGYAccountEditScope) || fake.calls != 0 || len(agyEditAudits(t, a)) != 0 {
		t.Fatal("invalid request dispatched or missing scope challenge")
	}
}

func TestAGYAccountEditAPIRechecksTokenAndBindingBeforeWrite(t *testing.T) {
	for _, kind := range []string{"revoked", "scope", "revision", "submission"} {
		t.Run(kind, func(t *testing.T) {
			a, owner, _, _, target, _ := setupAGYAccountSync(t)
			token := lookupToken(t, a, owner.ID)
			fake := &fakeAGYEditor{before: func() {
				var err error
				switch kind {
				case "revoked":
					err = a.store.DB.Model(&core.UserAPIToken{}).Where("user_id = ?", owner.ID).UpdateColumn("revoked_at", time.Now().UTC()).Error
				case "scope":
					err = a.store.DB.Model(&core.UserAPIToken{}).Where("user_id = ?", owner.ID).UpdateColumn("scope", core.AGYSubmitScope).Error
				case "revision":
					err = a.store.DB.Model(&core.UserAPIToken{}).Where("user_id = ?", owner.ID).UpdateColumn("revision", token.Token.Revision+1).Error
				case "submission":
					err = a.store.DB.Model(&core.AGYSyncedAccount{}).Where("id = ?", target.ID).UpdateColumn("current_submission_id", *target.CurrentSubmissionID+99).Error
				}
				if err != nil {
					t.Fatal(err)
				}
			}}
			a.agyAccountEditor = fake
			w := apiRequest(t, a, "POST", agyAccountEditAPIPath, token.PlaintextToken, "application/json", agyEditAPIBody(t, owner.Email, target.Account, map[string]any{"remark": "edit"}))
			requireStatus(t, w, map[string]int{"revoked": 401, "scope": 403, "revision": 401, "submission": 409}[kind])
			rows := agyEditAudits(t, a)
			if fake.writes != 0 || len(rows) != 1 || rows[0].Status != "failed" {
				t.Fatal("invalidated request wrote upstream or lost audit")
			}
			var jobs int64
			if err := a.store.DB.Model(&core.AGYAccountPostSubmitSyncJob{}).Where("source = ?", "edit").Count(&jobs).Error; err != nil || jobs != 0 {
				t.Fatal("failed edit created sync job", err)
			}
		})
	}
}

func TestAGYAccountEditAPIUnknownOutcomeAndRateLimit(t *testing.T) {
	a, owner, _, _, target, collector := setupAGYAccountSync(t)
	fake := &fakeAGYEditor{err: &supplier.Error{Code: supplier.CodeUpdateUnconfirmed, Message: "private-supplier-body"}}
	a.agyAccountEditor = fake
	token := lookupToken(t, a, owner.ID)
	body := agyEditAPIBody(t, owner.Email, target.Account, map[string]any{"remark": "edit"})
	ctx := context.Background()
	rateKey := redisPrefix + "vendor-action:agy-account-edit-api:" + fmt.Sprint(owner.ID)
	a.redis.Set(ctx, rateKey, 100, time.Minute)
	w := apiRequest(t, a, "POST", agyAccountEditAPIPath, token.PlaintextToken, "application/json", body)
	requireStatus(t, w, 429)
	if w.Header().Get("Retry-After") == "" || fake.calls != 0 {
		t.Fatal("rate limit did not block dispatch")
	}
	a.redis.Del(ctx, rateKey)
	before := agyLookupStoredState(t, a)
	w = apiRequest(t, a, "POST", agyAccountEditAPIPath, token.PlaintextToken, "application/json", body)
	requireStatus(t, w, 504)
	if !strings.Contains(w.Body.String(), "ACCOUNT_EDIT_UNCONFIRMED") || strings.Contains(w.Body.String(), "private-supplier-body") {
		t.Fatal("unknown outcome mislabeled or leaked body")
	}
	rows := agyEditAudits(t, a)
	if fake.writes != 1 || len(rows) != 1 || rows[0].Status != "unknown" || !reflect.DeepEqual(before, agyLookupStoredState(t, a)) || collector.targetCalls != 0 {
		t.Fatal("uncertain write changed projection, queued sync or retried")
	}
	requireStatus(t, apiRequest(t, a, "POST", agyAccountEditAPIPath, token.PlaintextToken, "application/json", body), 409)
	if fake.writes != 1 {
		t.Fatal("unconfirmed edit was blindly repeated")
	}
}

func TestAGYAccountEditAPIDecoderRejectsIncompleteAndNullEnvelopes(t *testing.T) {
	for _, raw := range []string{`null`, `[]`, `{"username":`, `{} null`, `{"username":"member@example.com","account":"agy@example.com"}`} {
		if _, err := decodeAGYAccountEditAPIInput(strings.NewReader(raw)); err == nil {
			t.Fatal("accepted invalid request", raw)
		}
	}
}

func TestAGYAccountEditAPISupplierCooldownAuditMatchesResponse(t *testing.T) {
	a, owner, _, _, target, _ := setupAGYAccountSync(t)
	a.agyAccountEditor = &fakeAGYEditor{err: &supplier.Error{
		Code: supplier.CodeRateLimited, Message: "private-upstream-cooldown", Stage: "login",
		RetryAfterSeconds: 80, RetryAt: time.Now().UTC().Add(80 * time.Second), Deferred: true,
	}}
	token := lookupToken(t, a, owner.ID)
	w := apiRequest(t, a, "POST", agyAccountEditAPIPath, token.PlaintextToken, "application/json", agyEditAPIBody(t, owner.Email, target.Account, map[string]any{"remark": "edit"}))
	requireStatus(t, w, 429)
	if w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), "SUPPLIER_RATE_LIMITED") || strings.Contains(w.Body.String(), "private-upstream-cooldown") {
		t.Fatal("supplier cooldown response lost retry metadata or leaked response")
	}
	rows := agyEditAudits(t, a)
	if len(rows) != 1 || rows[0].Status != "failed" || rows[0].ErrorCode != "SUPPLIER_RATE_LIMITED" {
		t.Fatal("supplier cooldown audit disagrees with response")
	}
	var count int64
	if err := a.store.DB.Model(&core.AGYAccountPostSubmitSyncJob{}).Where("source = ?", "edit").Count(&count).Error; err != nil || count != 0 {
		t.Fatal("supplier cooldown created success sync job", err)
	}
}
