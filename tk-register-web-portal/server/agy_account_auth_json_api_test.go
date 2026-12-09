package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"goapi-tk-register/server/common"
	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

type fakeAGYAuthEditor struct {
	calls, writes int
	checks        int
	eligibility   *supplier.EditInfo
	checkBefore   func(context.Context)
	raw           json.RawMessage
	before        func(context.Context)
	err           error
}

func (f *fakeAGYAuthEditor) CheckAGYAuthJSON(ctx context.Context, _, _ string, target supplier.Target) (supplier.EditInfo, error) {
	f.checks++
	if f.checkBefore != nil {
		f.checkBefore(ctx)
	}
	if f.eligibility != nil {
		return *f.eligibility, nil
	}
	return supplier.EditInfo{RecordID: target.RecordID, Account: target.Account, Plan: "agy/pro", Editable: true}, nil
}

func (f *fakeAGYAuthEditor) UpdateAGYAuthJSON(ctx context.Context, _, _ string, target supplier.Target, raw json.RawMessage) (supplier.EditInfo, error) {
	f.calls++
	info := supplier.EditInfo{RecordID: target.RecordID, Account: target.Account, Plan: "agy/pro", Editable: true}
	if f.before != nil {
		f.before(ctx)
	}
	if target.BeforeUpdate == nil {
		return info, fmt.Errorf("missing pre-dispatch check")
	}
	if err := target.BeforeUpdate(ctx, info); err != nil {
		return info, err
	}
	f.writes++
	f.raw = append(json.RawMessage(nil), raw...)
	return info, f.err
}

func agyAuthAPIBody(t *testing.T, username, account string, asString bool) string {
	t.Helper()
	auth := agyTestAuth()
	auth["id_token_email"] = strings.TrimSpace(account)
	auth["extension_number"] = json.Number("9007199254740993")
	var value any = auth
	if asString {
		raw, err := common.Marshal(auth)
		if err != nil {
			t.Fatal(err)
		}
		value = string(raw)
	}
	raw, err := common.Marshal(map[string]any{"username": username, "account": account, "auth_json": value})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func agyUpdateAudits(t *testing.T, a *app) []core.AGYAccountAuthJSONAudit {
	t.Helper()
	var rows []core.AGYAccountAuthJSONAudit
	if err := a.store.DB.Where("operation = ?", "update").Order("id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestAGYAuthJSONAPISuccessAppendsAndPreservesHistory(t *testing.T) {
	a, owner, _, _, target, collector := setupAGYAccountSync(t)
	fake := &fakeAGYAuthEditor{}
	a.agyAccountAuthEditor = fake
	token := lookupToken(t, a, owner.ID)
	before := agyLookupStoredState(t, a)
	var originalAuth []core.AGYAccountAuthJSONAudit
	var originalProxy []core.AGYAccountProxyURLAudit
	if err := a.store.DB.Find(&originalAuth).Error; err != nil {
		t.Fatal(err)
	}
	if err := a.store.DB.Find(&originalProxy).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// AGY writes do not share the Claude mutation or collection lease/budget.
	if err := a.redis.Set(ctx, accountSyncLeaseKey, "claude-running", time.Hour).Err(); err != nil {
		t.Fatal(err)
	}
	if err := a.redis.Set(ctx, redisPrefix+"account-auth-json:rate:POST:"+fmt.Sprint(owner.ID), 100, time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	for i, asString := range []bool{false, true} {
		body := agyAuthAPIBody(t, strings.ToUpper(owner.Email), " "+strings.ToUpper(target.Account)+" ", asString)
		w := apiRequest(t, a, "POST", agyAccountAuthJSONAPIPath, token.PlaintextToken, "application/json; charset=utf-8", body)
		requireStatus(t, w, 200)
		out := authAPIResult(t, w)
		if !out.Updated || out.AuditID == "" || out.UpdatedAt.IsZero() || out.RefreshStatus != "not_requested" || out.Account == nil || out.Account.Account != target.Account || out.Account.Plan != target.Plan || out.Account.Username != owner.Email || out.Account.RemoteID == nil || *out.Account.RemoteID != *target.RemoteID {
			t.Fatal("invalid public AGY update result", w.Body.String())
		}
		if w.Header().Get("X-Auth-JSON-Audit-ID") != out.AuditID || w.Header().Get("X-Request-ID") == "" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("missing private/correlation headers")
		}
		for _, secret := range []string{"private-agy", token.PlaintextToken, "auth_json", "proxy_url", "identity_key", "supplier_record_id", "current_submission_id"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("response leaked credential/internal field", secret)
			}
		}
		rows := agyUpdateAudits(t, a)
		if len(rows) != i+1 {
			t.Fatal("update did not append one audit")
		}
		audit := rows[i]
		if audit.Status != "updated" || audit.Operation != "update" || audit.ExecutionID != nil || audit.SubmissionID != *target.CurrentSubmissionID || audit.Source != "api" || audit.ActorID != owner.ID || audit.APITokenID == nil || fmt.Sprint(*audit.APITokenID) != token.Token.ID || audit.APITokenRevision == nil || *audit.APITokenRevision != token.Token.Revision || audit.RequestID != w.Header().Get("X-Request-ID") || audit.FinishedAt == nil || audit.RefreshStatus != "not_requested" || audit.AuthJSONCiphertext == "" || strings.Contains(audit.AuthJSONCiphertext, "private-agy") {
			t.Fatal("invalid update audit metadata")
		}
	}
	if fake.writes != 2 || collector.targetCalls != 0 || collector.fullCalls != 0 || !strings.Contains(string(fake.raw), "9007199254740993") {
		t.Fatal("update lost extension precision or initiated collection")
	}
	after := agyLookupStoredState(t, a)
	delete(before, "agy_synced_accounts")
	delete(after, "agy_synced_accounts")
	if !reflect.DeepEqual(before, after) {
		t.Fatal("update mutated submissions/jobs/snapshots or Claude data")
	}
	var savedAuth []core.AGYAccountAuthJSONAudit
	var savedProxy []core.AGYAccountProxyURLAudit
	if err := a.store.DB.Where("operation = ?", "submit").Find(&savedAuth).Error; err != nil {
		t.Fatal(err)
	}
	if err := a.store.DB.Find(&savedProxy).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(originalAuth, savedAuth) || !reflect.DeepEqual(originalProxy, savedProxy) {
		t.Fatal("update replaced submit audit or wrote proxy history")
	}
	if a.redis.Exists(ctx, agyAccountSyncLeaseKey).Val() != 0 || a.redis.Get(ctx, accountSyncLeaseKey).Val() != "claude-running" {
		t.Fatal("lease leaked or crossed provider boundary")
	}
}

func TestAGYAuthJSONAPIOwnerAndTokenBoundary(t *testing.T) {
	a, owner, cookie, csrf, target, _ := setupAGYAccountSync(t)
	fake := &fakeAGYAuthEditor{}
	a.agyAccountAuthEditor = fake
	token := lookupToken(t, a, owner.ID)
	admin, _, _ := vendorSession(t, a, "agy-update-admin@example.com", "admin")
	adminToken := lookupToken(t, a, admin.ID)
	body := agyAuthAPIBody(t, owner.Email, target.Account, false)
	for _, raw := range []string{"", "invalid"} {
		requireStatus(t, apiRequest(t, a, "POST", agyAccountAuthJSONAPIPath, raw, "application/json", body), 401)
	}
	requireStatus(t, request(t, a, "POST", strings.TrimPrefix(agyAccountAuthJSONAPIPath, basePath+"/api/"), json.RawMessage(body), cookie, csrf), 401)
	for _, tc := range []struct{ username, account, bearer string }{
		{owner.Email, target.Account, adminToken.PlaintextToken}, {admin.Email, target.Account, adminToken.PlaintextToken},
		{admin.Email, target.Account, token.PlaintextToken}, {owner.Email, "missing@example.com", token.PlaintextToken},
	} {
		w := apiRequest(t, a, "POST", agyAccountAuthJSONAPIPath, tc.bearer, "application/json", agyAuthAPIBody(t, tc.username, tc.account, false))
		requireStatus(t, w, 404)
		if !strings.Contains(w.Body.String(), `"code":"ACCOUNT_NOT_FOUND"`) {
			t.Fatal("unauthorized account response differs", w.Body.String())
		}
	}
	if err := a.store.DB.Model(&core.UserAPIToken{}).Where("user_id = ?", owner.ID).Update("scope", core.AGYSubmitScope+" "+core.AccountsReadScope).Error; err != nil {
		t.Fatal(err)
	}
	w := apiRequest(t, a, "POST", agyAccountAuthJSONAPIPath, token.PlaintextToken, "application/json", body)
	requireStatus(t, w, 403)
	if !strings.Contains(w.Header().Get("WWW-Authenticate"), core.AGYAuthJSONUpdateScope) || fake.calls != 0 || len(agyUpdateAudits(t, a)) != 0 {
		t.Fatal("scope rejection contacted supplier or lacks scope challenge")
	}
}

func TestAGYAuthJSONAPIRejectsInvalidEnvelopeAndCredentials(t *testing.T) {
	a, owner, _, _, target, _ := setupAGYAccountSync(t)
	fake := &fakeAGYAuthEditor{}
	a.agyAccountAuthEditor = fake
	token := lookupToken(t, a, owner.ID)
	body := agyAuthAPIBody(t, owner.Email, target.Account, false)
	for _, tc := range []struct {
		name, method, path, contentType, body string
		status                                int
	}{
		{"method", "GET", agyAccountAuthJSONAPIPath, "application/json", body, 405},
		{"query", "POST", agyAccountAuthJSONAPIPath + "?account=x", "application/json", body, 400},
		{"content-type", "POST", agyAccountAuthJSONAPIPath, "text/plain", body, 415},
		{"duplicate", "POST", agyAccountAuthJSONAPIPath, "application/json", `{"username":"x",` + body[1:], 400},
		{"proxy", "POST", agyAccountAuthJSONAPIPath, "application/json", `{"proxy_url":"",` + body[1:], 400},
		{"plan", "POST", agyAccountAuthJSONAPIPath, "application/json", `{"plan":"agy/ultra",` + body[1:], 400},
		{"multiple", "POST", agyAccountAuthJSONAPIPath, "application/json", body + "{}", 400},
		{"missing-token", "POST", agyAccountAuthJSONAPIPath, "application/json", strings.Replace(body, `"access_token":`, `"other_token":`, 1), 400},
		{"wrong-email", "POST", agyAccountAuthJSONAPIPath, "application/json", strings.Replace(body, `"id_token_email":"`+target.Account+`"`, `"id_token_email":"different@example.com"`, 1), 400},
		{"oversize-auth", "POST", agyAccountAuthJSONAPIPath, "application/json", strings.Replace(body, `"auth_method":"consumer"`, `"padding":"`+strings.Repeat("x", 1<<20)+`","auth_method":"consumer"`, 1), 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireStatus(t, apiRequest(t, a, tc.method, tc.path, token.PlaintextToken, tc.contentType, tc.body), tc.status)
		})
	}
	if fake.calls != 0 || len(agyUpdateAudits(t, a)) != 0 {
		t.Fatal("invalid request reached supplier or persisted audit")
	}
}

func TestAGYAuthJSONAPILocksRateAndAuditFailureBlockDispatch(t *testing.T) {
	a, owner, _, _, target, _ := setupAGYAccountSync(t)
	fake := &fakeAGYAuthEditor{}
	a.agyAccountAuthEditor = fake
	token := lookupToken(t, a, owner.ID)
	body := agyAuthAPIBody(t, owner.Email, target.Account, false)
	ctx := context.Background()
	accountKey := redisPrefix + "agy-account-auth-json:lease:" + digest(fmt.Sprint(target.VendorID)+":"+core.NormalizeEmail(target.Account))
	for _, key := range []string{accountKey, agyAccountSyncLeaseKey} {
		if err := a.redis.Set(ctx, key, "busy", time.Minute).Err(); err != nil {
			t.Fatal(err)
		}
		requireStatus(t, apiRequest(t, a, "POST", agyAccountAuthJSONAPIPath, token.PlaintextToken, "application/json", body), 409)
		if a.redis.Get(ctx, key).Val() != "busy" {
			t.Fatal("released another operation's lease")
		}
		a.redis.Del(ctx, key)
	}
	rateKey := redisPrefix + "agy-account-auth-json:rate:POST:" + fmt.Sprint(owner.ID)
	a.redis.Set(ctx, rateKey, 100, time.Minute)
	w := apiRequest(t, a, "POST", agyAccountAuthJSONAPIPath, token.PlaintextToken, "application/json", body)
	requireStatus(t, w, 429)
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("rate failure lacks retry delay")
	}
	a.redis.Del(ctx, rateKey)
	if err := a.store.DB.Exec("CREATE TRIGGER reject_agy_update_audit BEFORE INSERT ON agy_account_auth_json_audits WHEN NEW.operation = 'update' BEGIN SELECT RAISE(ABORT, 'audit unavailable'); END").Error; err != nil {
		t.Fatal(err)
	}
	w = apiRequest(t, a, "POST", agyAccountAuthJSONAPIPath, token.PlaintextToken, "application/json", body)
	requireStatus(t, w, 503)
	if fake.calls != 0 || len(agyUpdateAudits(t, a)) != 0 || a.redis.Exists(ctx, accountKey, agyAccountSyncLeaseKey).Val() != 0 {
		t.Fatal("gate failure dispatched write, leaked locks or reported success")
	}
}

func TestAGYAuthJSONAPIRechecksBeforeWrite(t *testing.T) {
	for _, kind := range []string{"revoked", "scope", "submission"} {
		t.Run(kind, func(t *testing.T) {
			a, owner, _, _, target, _ := setupAGYAccountSync(t)
			token := lookupToken(t, a, owner.ID)
			fake := &fakeAGYAuthEditor{before: func(ctx context.Context) {
				var err error
				switch kind {
				case "revoked":
					err = a.store.DB.Model(&core.UserAPIToken{}).Where("user_id = ?", owner.ID).Update("revoked_at", time.Now().UTC()).Error
				case "scope":
					err = a.store.DB.Model(&core.UserAPIToken{}).Where("user_id = ?", owner.ID).Update("scope", core.AGYSubmitScope).Error
				case "submission":
					err = a.store.DB.Model(&core.AGYSyncedAccount{}).Where("id = ?", target.ID).Update("current_submission_id", *target.CurrentSubmissionID+100).Error
				}
				if err != nil {
					t.Fatal(err)
				}
			}}
			a.agyAccountAuthEditor = fake
			w := apiRequest(t, a, "POST", agyAccountAuthJSONAPIPath, token.PlaintextToken, "application/json", agyAuthAPIBody(t, owner.Email, target.Account, false))
			want := map[string]int{"revoked": 401, "scope": 403, "submission": 409}[kind]
			requireStatus(t, w, want)
			rows := agyUpdateAudits(t, a)
			if fake.writes != 0 || len(rows) != 1 || rows[0].Status != "failed" || rows[0].FinishedAt == nil {
				t.Fatal("pre-dispatch change allowed a write or lost audit")
			}
		})
	}
}

func TestAGYAuthJSONAPIUnknownOutcomeRetainsSavedData(t *testing.T) {
	a, owner, _, _, target, collector := setupAGYAccountSync(t)
	fake := &fakeAGYAuthEditor{err: &supplier.Error{Code: supplier.CodeUpdateUnconfirmed, Message: "private-upstream-body"}}
	a.agyAccountAuthEditor = fake
	token := lookupToken(t, a, owner.ID)
	before := agyLookupStoredState(t, a)
	w := apiRequest(t, a, "POST", agyAccountAuthJSONAPIPath, token.PlaintextToken, "application/json", agyAuthAPIBody(t, owner.Email, target.Account, false))
	requireStatus(t, w, 504)
	if !strings.Contains(w.Body.String(), "AUTH_JSON_UPDATE_UNCONFIRMED") || strings.Contains(w.Body.String(), "private-upstream-body") {
		t.Fatal("uncertain result was mislabeled or leaked supplier body")
	}
	rows := agyUpdateAudits(t, a)
	if fake.writes != 1 || len(rows) != 1 || rows[0].Status != "unknown" || rows[0].FinishedAt == nil || collector.targetCalls != 0 || !reflect.DeepEqual(before, agyLookupStoredState(t, a)) {
		t.Fatal("unknown outcome retried or changed saved account data")
	}
}

func TestAGYAuthJSONAPIFinishesAfterCallerDisconnects(t *testing.T) {
	a, owner, _, _, target, _ := setupAGYAccountSync(t)
	token := lookupToken(t, a, owner.ID)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake := &fakeAGYAuthEditor{before: func(writeCtx context.Context) {
		cancel()
		if writeCtx.Err() != nil {
			t.Fatal("authorized write inherited caller cancellation")
		}
	}}
	a.agyAccountAuthEditor = fake
	r := httptest.NewRequest(http.MethodPost, agyAccountAuthJSONAPIPath, strings.NewReader(agyAuthAPIBody(t, owner.Email, target.Account, false))).WithContext(ctx)
	r.Header.Set("Authorization", "Bearer "+token.PlaintextToken)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	requireStatus(t, w, 200)
	rows := agyUpdateAudits(t, a)
	if fake.writes != 1 || len(rows) != 1 || rows[0].Status != "updated" {
		t.Fatal("caller cancellation lost update outcome")
	}
}
