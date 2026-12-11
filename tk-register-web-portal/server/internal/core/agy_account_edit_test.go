package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func agyEditInput(form AGYAccountEditForm) AGYAccountEditInput {
	return AGYAccountEditInput{Revision: form.Revision, Plan: form.Plan, PlanStartTime: form.PlanStartTime, PlanEndTime: form.PlanEndTime, Remark: form.Remark}
}

func agyEditForm(t *testing.T, s *Store, target AGYSyncedAccount) AGYAccountEditForm {
	t.Helper()
	form, err := s.AGYAccountEditForm(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	return form
}

func TestAGYAccountEditLocalPrefillAndEncryptedSubmissionFallback(t *testing.T) {
	s, _, target, _, _ := agyAuthUpdateFixture(t)
	ctx := context.Background()
	form := agyEditForm(t, s, target)
	if form.Account != target.Account || form.Plan != "agy/pro" || form.RegisterLocation != "JP" || form.PlanStartTime != "2026-12-01" || form.PlanEndTime != "2027-01-01" || form.Remark != "test remark" || !form.CredentialsEditable || !form.HasAuthJSON || !form.HasProxy || len(form.Revision) != 64 {
		t.Fatalf("unexpected local form: %+v", form)
	}
	encoded, _ := json.Marshal(form)
	for _, secret := range []string{"agy-access-secret", "agy-refresh-secret", "proxy-user", "proxy-p%40ss", "enc:v1:"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatal("form exposed secret", secret)
		}
	}
	if !strings.Contains(form.ProxyURLMasked, "••••:••••@proxy.example.com:3000") {
		t.Fatal("proxy is not safely masked", form.ProxyURLMasked)
	}
	if err := s.DB.Where("account_id = ?", target.ID).Delete(&AGYAccountAuthJSONAudit{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Where("account_id = ?", target.ID).Delete(&AGYAccountProxyURLAudit{}).Error; err != nil {
		t.Fatal(err)
	}
	fallback, err := s.AGYAccountEditForm(ctx, target)
	if err != nil || fallback.AGYAccountEditValues != form.AGYAccountEditValues || fallback.ProxyURLMasked != form.ProxyURLMasked || !fallback.HasAuthJSON {
		t.Fatal("encrypted fallback differs", err)
	}
}

func TestAGYAccountEditPreservesIdentityHistoryAndAppendsChangedSecrets(t *testing.T) {
	s, owner, target, raw, originalAuth := agyAuthUpdateFixture(t)
	ctx := context.Background()
	before := agyUpdateUnchangedTables(t, s)
	form := agyEditForm(t, s, target)
	input := agyEditInput(form)
	input.Plan, input.Remark, input.PlanEndTime = "agy/ultra-5x", "", "2027-06-01"
	operation, err := s.BeginAGYAccountEdit(ctx, target, owner.ID, "agy-edit-metadata", input)
	if err != nil {
		t.Fatal(err)
	}
	if operation.AuthJSON != nil || operation.ProxyURL != nil || operation.Audit.AuthJSONAuditID != nil || operation.Audit.ProxyURLAuditID != nil || operation.Values.RegisterLocation != "JP" {
		t.Fatal("unchanged secrets were included")
	}
	if err := s.CheckAGYAccountEdit(ctx, target, operation.Audit.ID); err != nil {
		t.Fatal(err)
	}
	_, err = s.BeginAGYAccountEdit(ctx, target, owner.ID, "agy-edit-duplicate-pending", input)
	agyRequireCode(t, err, "ACCOUNT_EDIT_RUNNING")
	at := time.Now().UTC()
	current, err := s.FinishAGYAccountEdit(ctx, operation, "updated", *target.RemoteID, "", at)
	if err != nil || !current {
		t.Fatal("finish failed", err)
	}
	afterTables := agyUpdateUnchangedTables(t, s)
	if len(afterTables["agy_account_post_submit_sync_jobs"]) != len(before["agy_account_post_submit_sync_jobs"])+1 {
		t.Fatal("edit did not enqueue exactly one sync job")
	}
	delete(before, "agy_account_post_submit_sync_jobs")
	delete(afterTables, "agy_account_post_submit_sync_jobs")
	if !reflect.DeepEqual(before, afterTables) {
		t.Fatal("metadata edit changed existing submission/usage/Claude/proxy history")
	}
	agyAuthJSONAuditCount(t, s, 1)
	agyProxyURLAuditCount(t, s, 1)
	var after AGYSyncedAccount
	if err := s.DB.First(&after, target.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.Plan != target.Plan || after.IdentityKey != target.IdentityKey || !reflect.DeepEqual(after.CurrentSubmissionID, target.CurrentSubmissionID) || !reflect.DeepEqual(after.RemoteID, target.RemoteID) || !reflect.DeepEqual(after.PlatformAccountID, target.PlatformAccountID) {
		t.Fatal("edit changed identity or projected unobserved plan")
	}
	form2 := agyEditForm(t, s, after)
	if form2.Plan != target.Plan || form2.Remark != "" || form2.PlanEndTime != input.PlanEndTime {
		t.Fatal("form did not retain observed plan and saved metadata")
	}
	_, err = s.BeginAGYAccountEdit(ctx, after, owner.ID, "agy-edit-stale-form", input)
	agyRequireCode(t, err, "ACCOUNT_CHANGED")
	input2 := agyEditInput(form2)
	input2.AuthJSON = raw
	direct := ""
	input2.ProxyURL = &direct
	operation2, err := s.BeginAGYAccountEdit(ctx, after, owner.ID, "agy-edit-secrets", input2)
	if err != nil {
		t.Fatal(err)
	}
	if operation2.Audit.AuthJSONAuditID == nil || operation2.Audit.ProxyURLAuditID == nil || operation2.ProxyURL == nil || *operation2.ProxyURL != "" {
		t.Fatal("missing changed-secret audit")
	}
	if current, err := s.FinishAGYAccountEdit(ctx, operation2, "updated", *target.RemoteID, "", at.Add(time.Second)); err != nil || !current {
		t.Fatal(err)
	}
	if err := s.DB.First(&after, target.ID).Error; err != nil {
		t.Fatal(err)
	}
	form3 := agyEditForm(t, s, after)
	if form3.HasProxy || form3.ProxyURLMasked != "" || after.AuthJSONUpdatedAt != nil || form3.Remark != "" {
		t.Fatal("explicit empty values reverted to submission")
	}
	var auth AGYAccountAuthJSONAudit
	if err := s.DB.First(&auth, *operation2.Audit.AuthJSONAuditID).Error; err != nil {
		t.Fatal(err)
	}
	plain, err := s.decrypt(agyAuthJSONAuditEncryptionKey(auth), auth.AuthJSONCiphertext)
	if err != nil || !reflect.DeepEqual(decodeAGYAuditAuthJSON(t, plain), decodeAGYAuditAuthJSON(t, string(raw))) || auth.Status != "updated" || auth.ExecutionID != nil {
		t.Fatal("updated Auth JSON audit differs", err)
	}
	var proxy AGYAccountProxyURLAudit
	if err := s.DB.First(&proxy, *operation2.Audit.ProxyURLAuditID).Error; err != nil {
		t.Fatal(err)
	}
	plain, err = s.decrypt(agyProxyURLAuditEncryptionKey(proxy), proxy.ProxyURLCiphertext)
	if err != nil || plain != `{"proxy_url":""}` || proxy.ExecutionID != nil || proxy.Status != "updated" {
		t.Fatal("direct connection is not an encrypted explicit empty value", err)
	}
	var unchanged AGYAccountAuthJSONAudit
	if err := s.DB.First(&unchanged, originalAuth.ID).Error; err != nil || !reflect.DeepEqual(originalAuth, unchanged) {
		t.Fatal("original credential audit changed", err)
	}
	var edit AGYAccountEditAudit
	if err := s.DB.First(&edit, operation2.Audit.ID).Error; err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(edit)
	if strings.Contains(string(encoded), "updated-private") || strings.Contains(string(encoded), "proxy-user") {
		t.Fatal("edit metadata audit exposed secret")
	}
	report, err := s.BackfillAGYSubmissionAudits(ctx, true)
	if err != nil || report.AuthJSONExisting != 1 || report.ProxyURLExisting != 1 {
		t.Fatal("edit broke original submission audit reconciliation", err)
	}
	if err := s.EnsureAGYSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.First(&after, target.ID).Error; err != nil || after.Plan != target.Plan || after.IdentityKey != target.IdentityKey {
		t.Fatal("restart reverted current plan or identity", err)
	}
	observedAt := at.Add(2 * time.Second)
	if err := s.RecordAGYAccountSnapshotWithInterval(ctx, target.ID, target.IdentityKey, *target.CurrentSubmissionID, AccountSnapshotValues{}, observedAt, "UTC", 300, input.Plan); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.First(&after, target.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.Plan != input.Plan || after.AuthJSONUpdatedAt == nil || !after.AuthJSONUpdatedAt.Equal(at.Add(time.Second)) {
		t.Fatal("observation did not project real plan and credential update time")
	}
	if form := agyEditForm(t, s, after); form.Plan != input.Plan {
		t.Fatal("editor ignored observed plan")
	}

}

func TestAGYAccountEditFailuresDoNotReplaceLatestSuccessAndUnknownBlocksRetry(t *testing.T) {
	for _, status := range []string{"rejected", "failed", "unknown"} {
		t.Run(status, func(t *testing.T) {
			s, owner, target, raw, _ := agyAuthUpdateFixture(t)
			ctx := context.Background()
			form := agyEditForm(t, s, target)
			input := agyEditInput(form)
			input.Plan, input.AuthJSON = "agy/ultra-20x", raw
			proxy := "https://new-user:new-password@new-proxy.example:9000"
			input.ProxyURL = &proxy
			operation, err := s.BeginAGYAccountEdit(ctx, target, owner.ID, "agy-edit-outcome-"+status, input)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.FinishAGYAccountEdit(ctx, operation, status, "", "UPSTREAM_FAILURE", time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			if _, err := s.FinishAGYAccountEdit(ctx, operation, "updated", *target.RemoteID, "", time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			var audit AGYAccountEditAudit
			if err := s.DB.First(&audit, operation.Audit.ID).Error; err != nil || audit.Status != status {
				t.Fatal("late finish rewrote outcome", err)
			}
			if status == "unknown" {
				_, err = s.AGYAccountEditForm(ctx, target)
				agyRequireCode(t, err, "ACCOUNT_EDIT_UNCONFIRMED")
				_, err = s.BeginAGYAccountEdit(ctx, target, owner.ID, "agy-edit-unsafe-retry", input)
				agyRequireCode(t, err, "ACCOUNT_EDIT_UNCONFIRMED")
			} else {
				after := agyEditForm(t, s, target)
				if after.Revision != form.Revision || after.Plan != form.Plan || after.ProxyURLMasked != form.ProxyURLMasked {
					t.Fatal("failed attempt replaced current data")
				}
			}
		})
	}
}

func TestAGYAccountEditCredentialStatusAndStaleRevision(t *testing.T) {
	for _, status := range []string{"active", "banned", "ban", "offline", "login_failed", "unknown"} {
		t.Run(status, func(t *testing.T) {
			s, owner, target, raw, _ := agyAuthUpdateFixture(t)
			ctx := context.Background()
			if err := s.DB.Model(&target).Updates(map[string]any{"platform_account_id": "41169", "snapshot_status": status}).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.DB.First(&target, target.ID).Error; err != nil {
				t.Fatal(err)
			}
			form := agyEditForm(t, s, target)
			want := enumValue(status, "banned", "ban", "offline", "login_failed")
			if form.CredentialsEditable != want {
				t.Fatal("wrong credential gate", status)
			}
			input := agyEditInput(form)
			input.AuthJSON = raw
			operation, err := s.BeginAGYAccountEdit(ctx, target, owner.ID, "agy-edit-status-"+status, input)
			if want {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.FinishAGYAccountEdit(ctx, operation, "failed", "", "TEST", time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
			} else {
				agyRequireCode(t, err, "ACCOUNT_CREDENTIALS_NOT_EDITABLE")
			}
			input.AuthJSON, input.Remark = nil, "metadata is allowed"
			operation, err = s.BeginAGYAccountEdit(ctx, target, owner.ID, "agy-edit-basic-"+status, input)
			if err != nil {
				t.Fatal("status blocked metadata edit", err)
			}
			if err := s.DB.Model(&target).Update("snapshot_status", "changed").Error; err != nil {
				t.Fatal(err)
			}
			if err := s.CheckAGYAccountEdit(ctx, target, operation.Audit.ID); !errors.Is(err, ErrAccountIdentityChanged) {
				t.Fatal("stale pre-dispatch state accepted", err)
			}
		})
	}
}

func TestAGYAccountEditAuditFinishIsAtomic(t *testing.T) {
	s, owner, target, raw, _ := agyAuthUpdateFixture(t)
	ctx := context.Background()
	input := agyEditInput(agyEditForm(t, s, target))
	input.AuthJSON = raw
	proxy := ""
	input.ProxyURL = &proxy
	operation, err := s.BeginAGYAccountEdit(ctx, target, owner.ID, "agy-edit-atomic-finish", input)
	if err != nil {
		t.Fatal(err)
	}
	const callback = "fail_agy_edit_proxy_finish"
	if err := s.DB.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "agy_account_proxy_url_audits" {
			tx.AddError(fmt.Errorf("test failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishAGYAccountEdit(ctx, operation, "updated", *target.RemoteID, "", time.Now().UTC()); err == nil {
		t.Fatal("injected transaction failure ignored")
	}
	s.DB.Callback().Update().Remove(callback)
	var audit AGYAccountEditAudit
	var auth AGYAccountAuthJSONAudit
	if err := s.DB.First(&audit, operation.Audit.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.First(&auth, *operation.Audit.AuthJSONAuditID).Error; err != nil {
		t.Fatal(err)
	}
	if audit.Status != "pending" || auth.Status != "pending" || audit.FinishedAt != nil || auth.FinishedAt != nil {
		t.Fatal("partial success survived failed transaction")
	}
	if _, err := s.FinishAGYAccountEdit(ctx, operation, "updated", *target.RemoteID, "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
}

func TestAGYAccountEditRejectsMaskedProxyAndInterruptedPending(t *testing.T) {
	s, owner, target, _, _ := agyAuthUpdateFixture(t)
	ctx := context.Background()
	form := agyEditForm(t, s, target)
	for i, proxy := range []string{"http://****:****@host:80", "http://••••:••••@host:80", "http://host?password=value"} {
		input := agyEditInput(form)
		input.ProxyURL = &proxy
		_, err := s.BeginAGYAccountEdit(ctx, target, owner.ID, fmt.Sprintf("agy-edit-invalid-proxy-%d", i), input)
		agyRequireCode(t, err, "INVALID_PARAMETERS")
	}
	input := agyEditInput(form)
	input.Remark = "changed"
	operation, err := s.BeginAGYAccountEdit(ctx, target, owner.ID, "agy-edit-interrupted", input)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Model(&AGYAccountEditAudit{}).Where("id = ?", operation.Audit.ID).Update("created_at", time.Now().UTC().Add(-3*time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	_, err = s.AGYAccountEditForm(ctx, target)
	agyRequireCode(t, err, "ACCOUNT_EDIT_UNCONFIRMED")
}

func TestAGYAccountEditAPIKeepsUnspecifiedConfirmedPlanWhileFormWaitsForSync(t *testing.T) {
	s, owner, target, _, _ := agyAuthUpdateFixture(t)
	ctx := context.Background()
	generated, err := s.GenerateAPIToken(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	tokenID, err := ParseBusinessID(generated.Token.ID)
	if err != nil {
		t.Fatal(err)
	}
	plan := "agy/ultra-5x"
	first, err := s.BeginAGYAccountEditAPI(ctx, target, owner.ID, tokenID, generated.Token.Revision, "api-plan-first", AGYAccountEditPatch{Plan: &plan})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	if _, err := s.FinishAGYAccountEdit(ctx, first, "updated", *target.RemoteID, "", at); err != nil {
		t.Fatal(err)
	}
	form := agyEditForm(t, s, target)
	if form.Plan != target.Plan {
		t.Fatal("form prematurely used an unobserved edit plan")
	}
	remark := "only change remark"
	second, err := s.BeginAGYAccountEditAPI(ctx, target, owner.ID, tokenID, generated.Token.Revision, "api-remark-second", AGYAccountEditPatch{Remark: &remark})
	if err != nil {
		t.Fatal(err)
	}
	if second.Values.Plan != plan || second.Values.PlanStartTime != first.Values.PlanStartTime || second.Values.PlanEndTime != first.Values.PlanEndTime || second.AuthJSON != nil || second.ProxyURL != nil {
		t.Fatal("omitted fields reverted to the stale account snapshot")
	}
	if err := s.CheckAGYAccountEdit(ctx, target, second.Audit.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishAGYAccountEdit(ctx, second, "updated", *target.RemoteID, "", at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordAGYAccountSnapshotWithInterval(ctx, target.ID, target.IdentityKey, *target.CurrentSubmissionID, AccountSnapshotValues{}, at.Add(2*time.Second), "UTC", 300, "agy/ultra-20x"); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.First(&target, target.ID).Error; err != nil {
		t.Fatal(err)
	}
	remark = "after actual observation"
	third, err := s.BeginAGYAccountEditAPI(ctx, target, owner.ID, tokenID, generated.Token.Revision, "api-after-observation", AGYAccountEditPatch{Remark: &remark})
	if err != nil || third.Values.Plan != "agy/ultra-20x" {
		t.Fatal("newer observation must be preserved on omission", err)
	}
}

func TestAGYAccountEditQueueFailureRollsBackSuccessAndChildAudits(t *testing.T) {
	s, owner, target, raw, _ := agyAuthUpdateFixture(t)
	ctx := context.Background()
	input := agyEditInput(agyEditForm(t, s, target))
	input.AuthJSON = raw
	direct := ""
	input.ProxyURL = &direct
	op, err := s.BeginAGYAccountEdit(ctx, target, owner.ID, "edit-enqueue-rollback", input)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Migrator().DropTable(&AGYAccountPostSubmitSyncJob{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishAGYAccountEdit(ctx, op, "updated", *target.RemoteID, "", time.Now().UTC()); err == nil {
		t.Fatal("enqueue failure was hidden")
	}
	var audit AGYAccountEditAudit
	var auth AGYAccountAuthJSONAudit
	var proxy AGYAccountProxyURLAudit
	var account AGYSyncedAccount
	if err := s.DB.First(&audit, op.Audit.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.First(&auth, *op.Audit.AuthJSONAuditID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.First(&proxy, *op.Audit.ProxyURLAuditID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.First(&account, target.ID).Error; err != nil {
		t.Fatal(err)
	}
	if audit.Status != "pending" || auth.Status != "pending" || proxy.Status != "pending" || audit.FinishedAt != nil || auth.FinishedAt != nil || proxy.FinishedAt != nil {
		t.Fatal("success audits were committed without their sync job")
	}
	if !reflect.DeepEqual(account, target) {
		t.Fatal("edit changed projection before observation")
	}
}
