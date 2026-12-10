package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gorm.io/gorm"
)

func agyBackfillFixture(t *testing.T) (*AGYService, User, map[string]any, *int) {
	t.Helper()
	service, owner, parameters := agyFixture(t)
	calls := new(int)
	service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
		*calls++
		return apiRemoteResponse(201, fmt.Sprintf(`{"id":%d,"alias":"agy-safe-20261210"}`, 860000+*calls)), nil
	})
	parameters["auth_json"].(map[string]any)["extension"] = map[string]any{"large_counter": json.Number("9007199254740993"), "nested": []any{true, nil, "saved-private-extension"}}
	return service, owner, parameters, calls
}

func agyBackfillSubmit(t *testing.T, service *AGYService, owner User, parameters map[string]any, key string) AGYSubmission {
	t.Helper()
	result, err := service.Create(context.Background(), owner.ID, agyInput(parameters, key), "web", nil)
	if err != nil || result.Submission.Status != "accepted" {
		t.Fatal("backfill fixture submission failed", err)
	}
	var row AGYSubmission
	if err := service.Store.DB.First(&row, result.Submission.ID).Error; err != nil {
		t.Fatal(err)
	}
	return row
}

func agyBackfillDeleteAudits(t *testing.T, s *Store) {
	t.Helper()
	for _, model := range []any{&AGYAccountAuthJSONAudit{}, &AGYAccountProxyURLAudit{}} {
		if err := s.DB.Where("1 = 1").Delete(model).Error; err != nil {
			t.Fatal(err)
		}
	}
}

func agyBackfillBusinessState(t *testing.T, s *Store) map[string][]map[string]any {
	t.Helper()
	state := agyAuditClaudeState(t, s)
	for _, table := range []string{"agy_submissions", "agy_protocol_executions", "agy_synced_accounts", "agy_account_snapshots", "agy_account_post_submit_sync_jobs"} {
		var rows []map[string]any
		if err := s.DB.Table(table).Order("id").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		state[table] = rows
	}
	return state
}

func TestAGYAuditBackfillPreviewApplyAndReplay(t *testing.T) {
	service, owner, params, calls := agyBackfillFixture(t)
	s, ctx := service.Store, context.Background()
	first := agyBackfillSubmit(t, service, owner, params, "agy-backfill-first-request")
	params["account"] = "direct-agy@example.com"
	params["auth_json"].(map[string]any)["id_token_email"] = params["account"]
	delete(params, "proxy_url")
	second := agyBackfillSubmit(t, service, owner, params, "agy-backfill-direct-request")
	var existing AGYAccountAuthJSONAudit
	if err := s.DB.Where("submission_id = ?", first.ID).First(&existing).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Where("submission_id = ?", second.ID).Delete(&AGYAccountAuthJSONAudit{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Where("1 = 1").Delete(&AGYAccountProxyURLAudit{}).Error; err != nil {
		t.Fatal(err)
	}
	before := agyBackfillBusinessState(t, s)
	preview, err := s.BackfillAGYSubmissionAudits(ctx, true)
	if err != nil || !preview.DryRun || preview.AcceptedSubmissions != 2 || preview.AuthJSONExisting != 1 || preview.ProxyURLExisting != 0 || preview.AuthJSONMissing != 1 || preview.ProxyURLMissing != 2 || preview.AuthJSONInserted != 0 || preview.ProxyURLInserted != 0 {
		t.Fatalf("wrong preview: %+v err=%v", preview, err)
	}
	agyAuthJSONAuditCount(t, s, 1)
	var proxyCount int64
	if err := s.DB.Model(&AGYAccountProxyURLAudit{}).Count(&proxyCount).Error; err != nil || proxyCount != 0 {
		t.Fatal("preview wrote proxy audits", err, proxyCount)
	}
	result, err := s.BackfillAGYSubmissionAudits(ctx, false)
	if err != nil || result.AuthJSONInserted != 1 || result.ProxyURLInserted != 2 || result.DryRun {
		t.Fatalf("wrong apply: %+v err=%v", result, err)
	}
	var savedExisting AGYAccountAuthJSONAudit
	if err := s.DB.First(&savedExisting, existing.ID).Error; err != nil || !reflect.DeepEqual(savedExisting, existing) {
		t.Fatal("backfill overwrote existing audit", err)
	}
	var auths []AGYAccountAuthJSONAudit
	var proxies []AGYAccountProxyURLAudit
	if err := s.DB.Order("id").Find(&auths).Error; err != nil || len(auths) != 2 {
		t.Fatal(err, len(auths))
	}
	if err := s.DB.Order("id").Find(&proxies).Error; err != nil || len(proxies) != 2 {
		t.Fatal(err, len(proxies))
	}
	for _, sub := range []AGYSubmission{first, second} {
		raw, err := s.decrypt(agySubmissionSecretKey(sub.UserID, sub.ClientRequestKey), sub.SecretParametersCiphertext)
		if err != nil {
			t.Fatal(err)
		}
		original, _ := agyBackfillObject(raw)
		for _, audit := range auths {
			if audit.SubmissionID != sub.ID {
				continue
			}
			plain, err := s.decrypt(agyAuthJSONAuditEncryptionKey(audit), audit.AuthJSONCiphertext)
			decoded, decodeErr := agyBackfillObject(plain)
			if err != nil || decodeErr != nil || !reflect.DeepEqual(decoded, original["auth_json"]) || !audit.CreatedAt.Equal(*sub.FinishedAt) || !audit.FinishedAt.Equal(*sub.FinishedAt) {
				t.Fatal("Auth JSON backfill lost payload or original completion time", err, decodeErr)
			}
		}
		for _, audit := range proxies {
			if audit.SubmissionID != sub.ID {
				continue
			}
			plain, err := s.decrypt(agyProxyURLAuditEncryptionKey(audit), audit.ProxyURLCiphertext)
			decoded, decodeErr := agyBackfillObject(plain)
			proxy := original["proxy_url"]
			if proxy == nil {
				proxy = ""
			}
			if err != nil || decodeErr != nil || !strings.HasPrefix(audit.ProxyURLCiphertext, "enc:v1:") || !reflect.DeepEqual(decoded, map[string]any{"proxy_url": proxy}) || !audit.FinishedAt.Equal(*sub.FinishedAt) {
				t.Fatal("proxy backfill lost exact URL, encrypted direct connection or original time", err, decodeErr)
			}
		}
	}
	replay, err := s.BackfillAGYSubmissionAudits(ctx, false)
	if err != nil || replay.AuthJSONInserted != 0 || replay.ProxyURLInserted != 0 || replay.AuthJSONExisting != 2 || replay.ProxyURLExisting != 2 {
		t.Fatalf("replay was not idempotent: %+v %v", replay, err)
	}
	var afterAuths []AGYAccountAuthJSONAudit
	var afterProxies []AGYAccountProxyURLAudit
	s.DB.Order("id").Find(&afterAuths)
	s.DB.Order("id").Find(&afterProxies)
	if !reflect.DeepEqual(auths, afterAuths) || !reflect.DeepEqual(proxies, afterProxies) || !reflect.DeepEqual(before, agyBackfillBusinessState(t, s)) || *calls != 2 {
		t.Fatal("backfill changed existing ciphertext, business rows, Claude data or contacted upstream")
	}
}

func TestAGYAuditBackfillBadHistoryAbortsBeforeAnyInsert(t *testing.T) {
	for _, corruption := range []string{"secret", "proxy-whitespace", "execution", "existing-content", "job-identity"} {
		t.Run(corruption, func(t *testing.T) {
			service, owner, params, _ := agyBackfillFixture(t)
			s := service.Store
			first := agyBackfillSubmit(t, service, owner, params, "agy-backfill-valid-request")
			params["account"] = "later-agy@example.com"
			params["auth_json"].(map[string]any)["id_token_email"] = params["account"]
			second := agyBackfillSubmit(t, service, owner, params, "agy-backfill-invalid-request")
			if err := s.DB.Where("submission_id = ?", first.ID).Delete(&AGYAccountAuthJSONAudit{}).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.DB.Where("submission_id = ?", first.ID).Delete(&AGYAccountProxyURLAudit{}).Error; err != nil {
				t.Fatal(err)
			}
			var err error
			switch corruption {
			case "secret":
				err = s.DB.Model(&second).Update("secret_parameters_ciphertext", "invalid-private-credential").Error
			case "proxy-whitespace":
				raw, _ := jsonText(map[string]any{"auth_json": params["auth_json"], "proxy_url": " "})
				cipher, cipherErr := s.encrypt(agySubmissionSecretKey(second.UserID, second.ClientRequestKey), raw)
				if cipherErr != nil {
					t.Fatal(cipherErr)
				}
				err = s.DB.Model(&second).Update("secret_parameters_ciphertext", cipher).Error
			case "execution":
				err = s.DB.Model(&AGYProtocolExecution{}).Where("submission_id = ?", second.ID).Update("http_status", 500).Error
			case "existing-content":
				var audit AGYAccountProxyURLAudit
				if err := s.DB.Where("submission_id = ?", second.ID).First(&audit).Error; err != nil {
					t.Fatal(err)
				}
				cipher, cipherErr := s.encrypt(agyProxyURLAuditEncryptionKey(audit), `{"proxy_url":"http://private-user:private-password@wrong.example:80"}`)
				if cipherErr != nil {
					t.Fatal(cipherErr)
				}
				err = s.DB.Model(&audit).Update("proxy_url_ciphertext", cipher).Error
			case "job-identity":
				err = s.DB.Model(&AGYAccountPostSubmitSyncJob{}).Where("submission_id = ?", second.ID).Update("identity_key", strings.Repeat("f", 64)).Error
			}
			if err != nil {
				t.Fatal(err)
			}
			writes := 0
			callback := "agy_backfill_no_partial_insert"
			if err := s.DB.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
				if tx.Statement.Table == "agy_account_auth_json_audits" || tx.Statement.Table == "agy_account_proxy_url_audits" {
					writes++
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.DB.Callback().Create().Remove(callback) })
			for _, dry := range []bool{true, false} {
				_, err := s.BackfillAGYSubmissionAudits(context.Background(), dry)
				if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("submission %d", second.ID)) || strings.Contains(err.Error(), "private-") || strings.Contains(err.Error(), "agy-access-secret") {
					t.Fatal("bad historical data was accepted or unsafe error returned", err)
				}
			}
			if writes != 0 {
				t.Fatal("backfill began writes before every target passed preflight", writes)
			}
			agyAuthJSONAuditCount(t, s, 1)
		})
	}
}

func TestAGYAuditBackfillPreservesRefreshTokenSource(t *testing.T) {
	service, owner, params, calls := agyBackfillFixture(t)
	input := agyInput(params, "agy-rt-backfill-request")
	input.CredentialSource = "refresh_token"
	if result, err := service.Create(context.Background(), owner.ID, input, "web", nil); err != nil || result.Submission.Status != "accepted" {
		t.Fatal("RT fixture did not submit", err)
	}
	agyBackfillDeleteAudits(t, service.Store)
	result, err := service.Store.BackfillAGYSubmissionAudits(context.Background(), false)
	if err != nil || result.AuthJSONInserted != 1 || result.ProxyURLInserted != 1 || *calls != 1 {
		t.Fatalf("RT backfill failed: %+v %v", result, err)
	}
	var auth AGYAccountAuthJSONAudit
	var proxy AGYAccountProxyURLAudit
	if err := service.Store.DB.First(&auth).Error; err != nil || auth.CredentialSource != "refresh_token" {
		t.Fatal("RT Auth JSON provenance lost", err)
	}
	if err := service.Store.DB.First(&proxy).Error; err != nil || proxy.CredentialSource != "refresh_token" {
		t.Fatal("RT proxy provenance lost", err)
	}
}

func TestAGYAuditBackfillWriteFailureRollsBackBothTables(t *testing.T) {
	service, owner, params, calls := agyBackfillFixture(t)
	s := service.Store
	agyBackfillSubmit(t, service, owner, params, "agy-backfill-rollback-request")
	agyBackfillDeleteAudits(t, s)
	before := agyBackfillBusinessState(t, s)
	callback := "agy_backfill_proxy_insert_failure"
	if err := s.DB.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "agy_account_proxy_url_audits" {
			tx.AddError(errors.New("SQL failure containing private-password"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.DB.Callback().Create().Remove(callback) })
	result, err := s.BackfillAGYSubmissionAudits(context.Background(), false)
	if err == nil || strings.Contains(err.Error(), "private-password") || result.AuthJSONInserted != 0 || result.ProxyURLInserted != 0 {
		t.Fatal("failed insert exposed diagnostics or claimed committed writes", err, result)
	}
	agyAuthJSONAuditCount(t, s, 0)
	var count int64
	if err := s.DB.Model(&AGYAccountProxyURLAudit{}).Count(&count).Error; err != nil || count != 0 || !reflect.DeepEqual(before, agyBackfillBusinessState(t, s)) || *calls != 1 {
		t.Fatal("failed insertion committed partial backfill or touched business records", err)
	}
}

func TestAGYAuditBackfillHistoricalIdentityRequiresEvidence(t *testing.T) {
	service, owner, params, _ := agyBackfillFixture(t)
	s := service.Store
	first := agyBackfillSubmit(t, service, owner, params, "agy-backfill-old-binding-request")
	oldAccount := agyOnlyAccount(t, s, owner)
	if err := s.DB.Model(&first).Update("active_account_key", nil).Error; err != nil {
		t.Fatal(err)
	}
	agyBackfillSubmit(t, service, owner, params, "agy-backfill-new-binding-request")
	newAccount := agyOnlyAccount(t, s, owner)
	if oldAccount.ID != newAccount.ID || oldAccount.IdentityKey == newAccount.IdentityKey {
		t.Fatal("fixture did not create two historical bindings")
	}
	agyBackfillDeleteAudits(t, s)
	result, err := s.BackfillAGYSubmissionAudits(context.Background(), false)
	if err != nil || result.AuthJSONInserted != 2 || result.ProxyURLInserted != 2 {
		t.Fatal("historical job identity was not accepted", result, err)
	}
	var oldAudit AGYAccountAuthJSONAudit
	if err := s.DB.Where("submission_id = ?", first.ID).First(&oldAudit).Error; err != nil || oldAudit.IdentityKey != oldAccount.IdentityKey {
		t.Fatal("old credentials were bound to the current account lifetime", err)
	}
	agyBackfillDeleteAudits(t, s)
	if err := s.DB.Where("submission_id = ?", first.ID).Delete(&AGYAccountPostSubmitSyncJob{}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.BackfillAGYSubmissionAudits(context.Background(), false); err == nil {
		t.Fatal("missing historical identity was guessed")
	}
	agyAuthJSONAuditCount(t, s, 0)
}

func TestAGYAuditMaintenancePreviewDoesNotMigrateAndCanDecrypt(t *testing.T) {
	empty, err := OpenAGYAuditMaintenance("sqlite", filepath.Join(t.TempDir(), "empty.sqlite"), strings.Repeat("g", 32))
	if err != nil {
		t.Fatal(err)
	}
	var tableCount int64
	if err := empty.DB.Table("sqlite_master").Where("type = ? AND name NOT LIKE ?", "table", "sqlite_%").Count(&tableCount).Error; err != nil || tableCount != 0 {
		t.Fatal("maintenance constructor migrated or seeded tables", err, tableCount)
	}
	empty.Close()
	service, owner, params, _ := agyBackfillFixture(t)
	s := service.Store
	agyBackfillSubmit(t, service, owner, params, "agy-backfill-readonly-request")
	for _, model := range []any{&AGYAccountAuthJSONAudit{}, &AGYAccountProxyURLAudit{}} {
		if err := s.DB.Migrator().DropTable(model); err != nil {
			t.Fatal(err)
		}
	}
	var databases []struct{ Name, File string }
	if err := s.DB.Raw("PRAGMA database_list").Scan(&databases).Error; err != nil {
		t.Fatal(err)
	}
	path := ""
	for _, db := range databases {
		if db.Name == "main" {
			path = db.File
		}
	}
	if path == "" {
		t.Fatal("missing fixture database path")
	}
	maintenance, err := OpenAGYAuditMaintenance("sqlite", path, strings.Repeat("g", 32))
	if err != nil {
		t.Fatal(err)
	}
	defer maintenance.Close()
	preview, err := maintenance.BackfillAGYSubmissionAudits(context.Background(), true)
	if err != nil || preview.AcceptedSubmissions != 1 || preview.AuthJSONMissing != 1 || preview.ProxyURLMissing != 1 {
		t.Fatal("read-only maintenance could not decrypt and preview existing history", preview, err)
	}
	if maintenance.DB.Migrator().HasTable(&AGYAccountAuthJSONAudit{}) || maintenance.DB.Migrator().HasTable(&AGYAccountProxyURLAudit{}) {
		t.Fatal("dry run created missing audit tables")
	}
	if _, err := maintenance.BackfillAGYSubmissionAudits(context.Background(), false); err == nil {
		t.Fatal("apply silently migrated missing audit tables")
	}
}
