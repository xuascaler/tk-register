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

type fakeAGYEditor struct {
	calls, writes int
	edit          supplier.AGYAccountEdit
	before        func()
	err           error
}

func (f *fakeAGYEditor) UpdateAGYAccount(ctx context.Context, _, _ string, target supplier.Target, edit supplier.AGYAccountEdit) (supplier.EditInfo, error) {
	f.calls++
	info := supplier.EditInfo{RecordID: target.RecordID, Account: target.Account, Plan: edit.Plan}
	if f.before != nil {
		f.before()
	}
	if target.BeforeUpdate == nil {
		return info, fmt.Errorf("missing pre-dispatch guard")
	}
	if err := target.BeforeUpdate(ctx, info); err != nil {
		return info, err
	}
	f.writes++
	f.edit = edit
	return info, f.err
}

func agyEditForm(t *testing.T, a *app, cookie *http.Cookie, path string) core.AGYAccountEditForm {
	t.Helper()
	w := request(t, a, "GET", path, nil, cookie, "")
	requireStatus(t, w, 200)
	var body struct {
		Data core.AGYAccountEditForm `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Data
}

func agyEditBody(form core.AGYAccountEditForm) map[string]any {
	return map[string]any{"revision": form.Revision, "plan": form.Plan, "plan_start_time": form.PlanStartTime, "plan_end_time": form.PlanEndTime, "remark": form.Remark + " edited"}
}

func TestAGYAccountEditLocalPrefillAndMetadataSavePreserveHistory(t *testing.T) {
	a, _, cookie, csrf, target, collector := setupAGYAccountSync(t)
	fake := &fakeAGYEditor{}
	a.agyAccountEditor = fake
	path := fmt.Sprintf("agy/accounts/%d/edit", target.ID)
	before := agyLookupStoredState(t, a)
	form := agyEditForm(t, a, cookie, path)
	if form.Account != target.Account || form.Plan != target.Plan || !form.HasAuthJSON || len(form.Revision) != 64 || fake.calls != 0 || collector.targetCalls != 0 {
		t.Fatal("prefill did not use local current data")
	}
	body := agyEditBody(form)
	body["plan"] = "agy/ultra-5x"
	w := request(t, a, "POST", path, body, cookie, csrf)
	requireStatus(t, w, 200)
	if fake.writes != 1 || fake.edit.Plan != "agy/ultra-5x" || fake.edit.RegisterLocation != form.RegisterLocation || fake.edit.ProxyURL != nil || len(fake.edit.AuthJSON) != 0 || collector.targetCalls != 0 || collector.fullCalls != 0 {
		t.Fatal("edit changed untouched secrets or started collection")
	}
	var response struct {
		Data struct {
			Updated       bool   `json:"updated"`
			LocalSaved    bool   `json:"local_saved"`
			RefreshStatus string `json:"refresh_status"`
			SyncJobID     string `json:"sync_job_id"`
			Account       core.AccountDTO
		}
	}
	if json.Unmarshal(w.Body.Bytes(), &response) != nil || !response.Data.Updated || response.Data.Account.Plan != target.Plan || !response.Data.LocalSaved || response.Data.RefreshStatus != "queued" || response.Data.SyncJobID == "" {
		t.Fatal("queued edit should retain the observed account projection", w.Body.String())
	}
	var after core.AGYSyncedAccount
	if err := a.store.DB.First(&after, target.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.IdentityKey != target.IdentityKey || !reflect.DeepEqual(after.CurrentSubmissionID, target.CurrentSubmissionID) || !reflect.DeepEqual(after.RemoteID, target.RemoteID) || !reflect.DeepEqual(after.PlatformAccountID, target.PlatformAccountID) {
		t.Fatal("editing metadata changed account/history binding")
	}
	savedState := agyLookupStoredState(t, a)
	if len(savedState["agy_account_post_submit_sync_jobs"]) != len(before["agy_account_post_submit_sync_jobs"])+1 {
		t.Fatal("missing edit sync job")
	}
	delete(before, "agy_account_post_submit_sync_jobs")
	delete(savedState, "agy_account_post_submit_sync_jobs")
	if !reflect.DeepEqual(before, savedState) {
		t.Fatal("editing modified existing submissions, usage, or other history")
	}
	fresh := agyEditForm(t, a, cookie, path)
	if fresh.Plan != target.Plan || fresh.Remark != body["remark"] || fresh.Revision == form.Revision {
		t.Fatal("editor must retain observed plan and latest non-plan metadata")
	}
	requireStatus(t, request(t, a, "POST", path, body, cookie, csrf), 409)
	if fake.writes != 1 {
		t.Fatal("stale edit revision overwrote newer values")
	}
}

func TestAGYAccountEditAppendsOnlyChangedCredentialAudits(t *testing.T) {
	a, owner, cookie, csrf, target, _ := setupAGYAccountSync(t)
	fake := &fakeAGYEditor{}
	a.agyAccountEditor = fake
	path := fmt.Sprintf("agy/accounts/%d/edit", target.ID)
	form := agyEditForm(t, a, cookie, path)
	body := agyEditBody(form)
	auth := agyTestAuth()
	auth["id_token_email"] = target.Account
	auth["extension"] = json.Number("9007199254740993")
	raw, _ := json.Marshal(auth)
	body["auth_json"], body["proxy_url"] = string(raw), ""
	w := request(t, a, "POST", path, body, cookie, csrf)
	requireStatus(t, w, 200)
	if fake.edit.ProxyURL == nil || *fake.edit.ProxyURL != "" || !strings.Contains(string(fake.edit.AuthJSON), "9007199254740993") {
		t.Fatal("explicit direct connection or full auth precision lost")
	}
	var edit core.AGYAccountEditAudit
	if err := a.store.DB.Where("account_id = ?", target.ID).First(&edit).Error; err != nil {
		t.Fatal(err)
	}
	if edit.Status != "updated" || edit.ActorID != owner.ID || edit.AuthJSONAuditID == nil || edit.ProxyURLAuditID == nil {
		t.Fatal("missing linked audit outcomes")
	}
	var authAudit core.AGYAccountAuthJSONAudit
	var proxyAudit core.AGYAccountProxyURLAudit
	if err := a.store.DB.First(&authAudit, *edit.AuthJSONAuditID).Error; err != nil {
		t.Fatal(err)
	}
	if err := a.store.DB.First(&proxyAudit, *edit.ProxyURLAuditID).Error; err != nil {
		t.Fatal(err)
	}
	if authAudit.Status != "updated" || proxyAudit.Status != "updated" || authAudit.Operation != "update" || proxyAudit.Operation != "update" || authAudit.AuthJSONCiphertext == "" || proxyAudit.ProxyURLCiphertext == "" {
		t.Fatal("credentials were not encrypted and appended")
	}
	for _, public := range []string{w.Body.String(), edit.BeforeJSON, edit.AfterJSON} {
		if strings.Contains(public, "access_token") || strings.Contains(public, "refresh_token") {
			t.Fatal("credential document escaped into public metadata")
		}
	}
}

func TestAGYAccountEditAuthorizationValidationAndSharedLeases(t *testing.T) {
	a, _, cookie, csrf, target, _ := setupAGYAccountSync(t)
	fake := &fakeAGYEditor{}
	a.agyAccountEditor = fake
	path := fmt.Sprintf("agy/accounts/%d/edit", target.ID)
	_, other, otherCSRF := vendorSession(t, a, "agy-edit-other@example.com", "member")
	requireStatus(t, request(t, a, "GET", path, nil, nil, ""), 401)
	requireStatus(t, request(t, a, "GET", path, nil, other, ""), 404)
	requireStatus(t, request(t, a, "GET", "admin/"+path, nil, other, ""), 403)
	form := agyEditForm(t, a, cookie, path)
	body := agyEditBody(form)
	requireStatus(t, request(t, a, "POST", path, body, cookie, ""), 403)
	requireStatus(t, request(t, a, "POST", path, body, other, otherCSRF), 404)
	for _, extra := range []string{"account", "account_id", "register_location", "supplier_record_id"} {
		invalid := agyEditBody(form)
		invalid[extra] = "other"
		requireStatus(t, request(t, a, "POST", path, invalid, cookie, csrf), 400)
	}
	for _, raw := range []string{`{}`, `null`, `[]`, `{"plan":"agy/pro","plan":"agy/ultra-5x"}`, `{"remark":null}`} {
		requireStatus(t, request(t, a, "POST", path, json.RawMessage(raw), cookie, csrf), 400)
	}
	for _, key := range []string{agyAccountSyncLeaseKey, redisPrefix + "agy-account-auth-json:lease:" + digest(fmt.Sprint(target.VendorID)+":"+core.NormalizeEmail(target.Account))} {
		a.redis.Set(context.Background(), key, "other-operation", time.Minute)
		requireStatus(t, request(t, a, "POST", path, body, cookie, csrf), 409)
		a.redis.Del(context.Background(), key)
	}
	if fake.calls != 0 {
		t.Fatal("invalid request/lease conflict reached upstream")
	}
	_, adminCookie, adminCSRF := vendorSession(t, a, "agy-edit-admin@example.com", "admin")
	requireStatus(t, request(t, a, "GET", path, nil, adminCookie, ""), 404)
	requireStatus(t, request(t, a, "POST", "admin/"+path, body, adminCookie, adminCSRF), 200)
}

func TestAGYAccountEditDecoderRejectsTrailingOrIncompleteJSON(t *testing.T) {
	for _, raw := range []string{`{} {}`, `{} null`, `{"plan":`, `{"revision":"abc","plan":"agy/pro","plan_start_time":"2026-12-11","plan_end_time":"2027-06-11","remark":""} {}`} {
		if _, err := decodeAGYAccountEdit(strings.NewReader(raw)); err == nil {
			t.Fatal("accepted invalid trailing or incomplete JSON")
		}
	}
}

func TestAGYAccountEditRechecksSessionBeforeDispatchAndAuditsUncertainty(t *testing.T) {
	for _, scenario := range []string{"revoked-session", "identity", "unknown"} {
		t.Run(scenario, func(t *testing.T) {
			a, owner, cookie, csrf, target, _ := setupAGYAccountSync(t)
			fake := &fakeAGYEditor{}
			a.agyAccountEditor = fake
			path := fmt.Sprintf("agy/accounts/%d/edit", target.ID)
			body := agyEditBody(agyEditForm(t, a, cookie, path))
			wantStatus, outcome := 401, "failed"
			switch scenario {
			case "revoked-session":
				fake.before = func() {
					a.store.DB.Model(&core.User{}).Where("id = ?", owner.ID).UpdateColumn("auth_version", owner.AuthVersion+1)
				}
			case "identity":
				fake.before = func() {
					a.store.DB.Model(&core.AGYSyncedAccount{}).Where("id = ?", target.ID).UpdateColumn("identity_key", "changed")
				}
				wantStatus = 409
			case "unknown":
				fake.err = &supplier.Error{Code: supplier.CodeUpdateUnconfirmed}
				wantStatus, outcome = 504, "unknown"
			}
			requireStatus(t, request(t, a, "POST", path, body, cookie, csrf), wantStatus)
			var audit core.AGYAccountEditAudit
			if err := a.store.DB.Where("account_id = ?", target.ID).First(&audit).Error; err != nil {
				t.Fatal(err)
			}
			if audit.Status != outcome {
				t.Fatal("operation outcome not retained", audit.Status)
			}
			if scenario != "unknown" && fake.writes != 0 {
				t.Fatal("stale session/identity was allowed to mutate upstream")
			}
			if scenario == "unknown" {
				requireStatus(t, request(t, a, "GET", path, nil, cookie, ""), 409)
				requireStatus(t, request(t, a, "POST", path, body, cookie, csrf), 409)
				if fake.writes != 1 {
					t.Fatal("uncertain edit was replayed")
				}
			}
		})
	}
}

func TestAGYWebEditUnchangedObservedPlanDoesNotUndoPendingPlanEdit(t *testing.T) {
	a, _, cookie, csrf, target, _ := setupAGYAccountSync(t)
	fake := &fakeAGYEditor{}
	a.agyAccountEditor = fake
	path := fmt.Sprintf("agy/accounts/%d/edit", target.ID)
	form := agyEditForm(t, a, cookie, path)
	body := agyEditBody(form)
	body["plan"] = "agy/ultra-5x"
	requireStatus(t, request(t, a, "POST", path, body, cookie, csrf), 200)
	form = agyEditForm(t, a, cookie, path)
	if form.Plan != target.Plan {
		t.Fatal("editor must wait for an observed plan")
	}
	requireStatus(t, request(t, a, "POST", path, agyEditBody(form), cookie, csrf), 200)
	if fake.edit.Plan != "agy/ultra-5x" || fake.writes != 2 {
		t.Fatal("remark-only edit reverted the confirmed unobserved plan")
	}
	form = agyEditForm(t, a, cookie, path)
	unchanged := agyEditBody(form)
	unchanged["remark"] = form.Remark
	requireStatus(t, request(t, a, "POST", path, unchanged, cookie, csrf), 400)
	if fake.writes != 2 {
		t.Fatal("unchanged form sent a supplier write")
	}
}

func TestAGYWebEditAcceptedButLocalQueueFailureIsNotReportedQueued(t *testing.T) {
	a, _, cookie, csrf, target, _ := setupAGYAccountSync(t)
	fake := &fakeAGYEditor{}
	a.agyAccountEditor = fake
	path := fmt.Sprintf("agy/accounts/%d/edit", target.ID)
	body := agyEditBody(agyEditForm(t, a, cookie, path))
	fake.before = func() {
		if err := a.store.DB.Migrator().DropTable(&core.AGYAccountPostSubmitSyncJob{}); err != nil {
			t.Fatal(err)
		}
	}
	w := request(t, a, "POST", path, body, cookie, csrf)
	requireStatus(t, w, 200)
	var response struct {
		Data struct {
			Updated       bool    `json:"updated"`
			LocalSaved    bool    `json:"local_saved"`
			RefreshStatus string  `json:"refresh_status"`
			SyncJobID     *string `json:"sync_job_id"`
		} `json:"data"`
	}
	if json.Unmarshal(w.Body.Bytes(), &response) != nil || !response.Data.Updated || response.Data.LocalSaved || response.Data.RefreshStatus != "unconfirmed" || response.Data.SyncJobID != nil {
		t.Fatal("uncommitted job was presented as queued", w.Body.String())
	}
	requireStatus(t, request(t, a, "POST", path, body, cookie, csrf), 409)
	if fake.writes != 1 {
		t.Fatal("accepted edit was replayed after local persistence failure")
	}
}
