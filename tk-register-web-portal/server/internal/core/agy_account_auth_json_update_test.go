package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func agyAuthUpdateFixture(t *testing.T) (*Store, User, AGYSyncedAccount, json.RawMessage, AGYAccountAuthJSONAudit) {
	t.Helper()
	service, owner, params := agyFixture(t)
	service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
		return apiRemoteResponse(http.StatusCreated, `{"id":860077,"alias":"agy-test-20261210"}`), nil
	})
	if _, err := service.Create(context.Background(), owner.ID, agyInput(params, "agy-update-fixture-submit"), "web", nil); err != nil {
		t.Fatal(err)
	}
	target, err := service.Store.AGYAccountAuthJSONTarget(context.Background(), owner.ID, "tk-register-0", params["account"].(string))
	if err != nil {
		t.Fatal(err)
	}
	var submit AGYAccountAuthJSONAudit
	if err = service.Store.DB.First(&submit).Error; err != nil {
		t.Fatal(err)
	}
	auth := params["auth_json"].(map[string]any)
	auth["token"].(map[string]any)["access_token"] = "updated-private-access-token"
	auth["extension"] = map[string]any{"large": json.Number("9007199254740993"), "nested": []any{nil, "updated-private-extension", true}}
	raw, err := json.Marshal(auth)
	if err != nil {
		t.Fatal(err)
	}
	return service.Store, owner, target, raw, submit
}

func agyUpdateUnchangedTables(t *testing.T, s *Store) map[string][]map[string]any {
	t.Helper()
	out := agyAuditClaudeState(t, s)
	for _, table := range []string{"agy_submissions", "agy_protocol_executions", "agy_account_snapshots", "agy_account_post_submit_sync_jobs", "agy_account_proxy_url_audits"} {
		var rows []map[string]any
		if err := s.DB.Table(table).Order("id").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		out[table] = rows
	}
	return out
}

func TestAGYAuthJSONUpdateAppendsEncryptedHistoryAndPreservesBusinessState(t *testing.T) {
	s, owner, target, raw, original := agyAuthUpdateFixture(t)
	ctx := context.Background()
	before := agyUpdateUnchangedTables(t, s)
	generated, err := s.GenerateAPIToken(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	tokenID, _ := ParseBusinessID(generated.Token.ID)
	revision := generated.Token.Revision
	var previous AGYAccountAuthJSONAudit
	for i, source := range []string{"web", "api"} {
		var id, rev *uint64
		if source == "api" {
			id, rev = &tokenID, &revision
		}
		audit, err := s.BeginAGYAuthJSONUpdate(ctx, target, owner.ID, fmt.Sprintf("agy-update-success-%d", i), source, id, rev, raw)
		if err != nil {
			t.Fatal(err)
		}
		if audit.Operation != "update" || audit.Status != "pending" || audit.ExecutionID != nil || audit.FinishedAt != nil || audit.SubmissionID != original.SubmissionID || audit.RemoteID != original.RemoteID || !reflect.DeepEqual(audit.APITokenID, id) || !reflect.DeepEqual(audit.APITokenRevision, rev) {
			t.Fatal("new update audit has wrong attribution", audit)
		}
		plain, err := s.decrypt(agyAuthJSONAuditEncryptionKey(audit), audit.AuthJSONCiphertext)
		if err != nil || !reflect.DeepEqual(decodeAGYAuditAuthJSON(t, plain), decodeAGYAuditAuthJSON(t, string(raw))) {
			t.Fatal("encrypted update lost complete credentials", err)
		}
		encoded, _ := json.Marshal(audit)
		if !strings.HasPrefix(audit.AuthJSONCiphertext, "enc:v1:") || strings.Contains(string(encoded), audit.AuthJSONCiphertext) || strings.Contains(string(encoded)+audit.AuthJSONCiphertext, "updated-private") {
			t.Fatal("update audit exposes credentials")
		}
		if err = s.CheckAGYAuthJSONUpdate(ctx, target, audit.ID, "860077"); err != nil {
			t.Fatal(err)
		}
		if previous.ID != 0 {
			if err = s.CheckAGYAuthJSONUpdate(ctx, target, previous.ID, "860077"); !errors.Is(err, ErrAccountIdentityChanged) {
				t.Fatal("old audit can dispatch again", err)
			}
		}
		at := time.Now().UTC().Add(time.Duration(i) * time.Second)
		current, err := s.FinishAGYAuthJSONUpdate(ctx, audit, "updated", "860077", "", at)
		if err != nil || !current {
			t.Fatal("successful update was not recorded", err)
		}
		var saved AGYAccountAuthJSONAudit
		if err = s.DB.First(&saved, audit.ID).Error; err != nil {
			t.Fatal(err)
		}
		if saved.Status != "updated" || saved.RefreshStatus != "queued" || saved.FinishedAt == nil || !saved.FinishedAt.Equal(at) || saved.AuthJSONCiphertext != audit.AuthJSONCiphertext || saved.SupplierRecordID != "860077" {
			t.Fatal("completion changed encrypted payload or lost result")
		}
		previous = saved
		if current, err = s.FinishAGYAuthJSONUpdate(ctx, audit, "failed", "", "LATE_FAILURE", at.Add(time.Second)); err != nil || current {
			t.Fatal("duplicate completion altered update", err)
		}
	}
	var originalAfter AGYAccountAuthJSONAudit
	if err := s.DB.First(&originalAfter, original.ID).Error; err != nil || !reflect.DeepEqual(original, originalAfter) {
		t.Fatal("update rewrote prior submit credentials", err)
	}
	afterTables := agyUpdateUnchangedTables(t, s)
	if len(afterTables["agy_account_post_submit_sync_jobs"]) != len(before["agy_account_post_submit_sync_jobs"])+2 || !reflect.DeepEqual(before["agy_account_post_submit_sync_jobs"], afterTables["agy_account_post_submit_sync_jobs"][:len(before["agy_account_post_submit_sync_jobs"])]) {
		t.Fatal("credential updates did not append exactly two jobs while preserving existing jobs")
	}
	delete(before, "agy_account_post_submit_sync_jobs")
	delete(afterTables, "agy_account_post_submit_sync_jobs")
	if !reflect.DeepEqual(before, afterTables) {
		t.Fatal("credential update changed submissions, usage, proxy audit or Claude data")
	}
	after := agyOnlyAccount(t, s, owner)
	if after.AuthJSONUpdatedAt == nil || !after.AuthJSONUpdatedAt.Equal(*previous.FinishedAt) || after.CurrentSubmissionID == nil || *after.CurrentSubmissionID != *target.CurrentSubmissionID || after.PlatformAccountID != nil || after.IdentityKey != target.IdentityKey || !reflect.DeepEqual(after.RemoteAlias, target.RemoteAlias) {
		t.Fatal("credential update replaced account binding/history")
	}
	report, err := s.BackfillAGYSubmissionAudits(ctx, true)
	if err != nil || report.AuthJSONExisting != 1 || report.AuthJSONMissing != 0 || report.ProxyURLExisting != 1 {
		t.Fatal("update audit rows broke historical submit backfill", report, err)
	}
}

func TestAGYAuthJSONUpdateRejectsIdentityOwnershipAndTokenChanges(t *testing.T) {
	for _, mode := range []string{"wrong-email", "other-owner", "changed-submission", "changed-return", "rotated-token", "revoked-token", "expired-token", "missing-scope", "disabled-vendor", "inactive-user"} {
		t.Run(mode, func(t *testing.T) {
			s, owner, target, raw, _ := agyAuthUpdateFixture(t)
			ctx := context.Background()
			generated, err := s.GenerateAPIToken(ctx, owner.ID)
			if err != nil {
				t.Fatal(err)
			}
			tokenID, _ := ParseBusinessID(generated.Token.ID)
			revision := generated.Token.Revision
			if mode == "wrong-email" {
				obj := decodeAGYAuditAuthJSON(t, string(raw))
				obj["id_token_email"] = "another@example.com"
				raw, _ = json.Marshal(obj)
			}
			var mutationErr error
			switch mode {
			case "other-owner":
				other := tokenUser(t, s, "agy-update-other@example.com")
				var sub AGYSubmission
				s.DB.First(&sub, *target.CurrentSubmissionID)
				sub.ID, sub.UserID, sub.ClientRequestKey, sub.ActiveAccountKey = 0, other.ID, "agy-update-conflicting-owner", nil
				mutationErr = s.DB.Create(&sub).Error
			case "changed-submission":
				mutationErr = s.DB.Model(&target).Update("current_submission_id", *target.CurrentSubmissionID+1).Error
			case "changed-return":
				mutationErr = s.DB.Model(&target).Update("remote_id", "860099").Error
			case "rotated-token":
				_, mutationErr = s.RotateAPIToken(ctx, owner.ID, tokenID, revision)
			case "revoked-token":
				_, mutationErr = s.RevokeAPIToken(ctx, owner.ID, tokenID, revision)
			case "expired-token":
				mutationErr = s.DB.Model(&UserAPIToken{}).Where("id = ?", tokenID).Update("expires_at", time.Now().Add(-time.Minute)).Error
			case "missing-scope":
				mutationErr = s.DB.Model(&UserAPIToken{}).Where("id = ?", tokenID).Update("scope", AGYSubmitScope).Error
			case "disabled-vendor":
				mutationErr = s.DB.Model(&Vendor{}).Where("id = ?", target.VendorID).Update("enabled", false).Error
			case "inactive-user":
				mutationErr = s.DB.Model(&owner).Update("status", "disabled").Error
			}
			if mutationErr != nil {
				t.Fatal(mutationErr)
			}
			if _, err = s.BeginAGYAuthJSONUpdate(ctx, target, owner.ID, "agy-update-reject", "api", &tokenID, &revision, raw); err == nil {
				t.Fatal("invalid update accepted")
			}
			agyAuthJSONAuditCount(t, s, 1)
		})
	}
}

func TestAGYAuthJSONUpdateChecksAgainBeforeDispatch(t *testing.T) {
	for _, mode := range []string{"rotated-token", "inactive-user", "vendor-origin", "newer-audit", "wrong-website-id", "changed-submission"} {
		t.Run(mode, func(t *testing.T) {
			s, owner, target, raw, _ := agyAuthUpdateFixture(t)
			ctx := context.Background()
			generated, err := s.GenerateAPIToken(ctx, owner.ID)
			if err != nil {
				t.Fatal(err)
			}
			id, _ := ParseBusinessID(generated.Token.ID)
			revision := generated.Token.Revision
			audit, err := s.BeginAGYAuthJSONUpdate(ctx, target, owner.ID, "agy-update-before-dispatch", "api", &id, &revision, raw)
			if err != nil {
				t.Fatal(err)
			}
			recordID := "860077"
			switch mode {
			case "rotated-token":
				_, err = s.RotateAPIToken(ctx, owner.ID, id, revision)
			case "inactive-user":
				err = s.DB.Model(&owner).Update("status", "disabled").Error
			case "vendor-origin":
				err = s.DB.Model(&Vendor{}).Where("id = ?", target.VendorID).Update("base_url", "https://other.invalid").Error
			case "newer-audit":
				_, err = s.BeginAGYAuthJSONUpdate(ctx, target, owner.ID, "agy-update-newer", "api", &id, &revision, raw)
			case "wrong-website-id":
				recordID = "41169"
			case "changed-submission":
				err = s.DB.Model(&target).Update("current_submission_id", *target.CurrentSubmissionID+1).Error
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = s.CheckAGYAuthJSONUpdate(ctx, target, audit.ID, recordID); err == nil {
				t.Fatal("stale operation may dispatch")
			}
		})
	}
}

func TestAGYAuthJSONUpdateOutcomesNeverInventNewAccountState(t *testing.T) {
	for _, mode := range []string{"rejected", "unknown", "failed", "newer-success", "changed-binding", "transaction-failure"} {
		t.Run(mode, func(t *testing.T) {
			s, owner, target, raw, _ := agyAuthUpdateFixture(t)
			ctx := context.Background()
			audit, err := s.BeginAGYAuthJSONUpdate(ctx, target, owner.ID, "agy-update-outcome-old", "web", nil, nil, raw)
			if err != nil {
				t.Fatal(err)
			}
			at := time.Now().UTC()
			status := mode
			switch mode {
			case "newer-success":
				newer, e := s.BeginAGYAuthJSONUpdate(ctx, target, owner.ID, "agy-update-outcome-new", "web", nil, nil, raw)
				if e != nil {
					t.Fatal(e)
				}
				if _, e = s.FinishAGYAuthJSONUpdate(ctx, newer, "updated", "860077", "", at); e != nil {
					t.Fatal(e)
				}
				status = "updated"
			case "changed-binding":
				err = s.DB.Model(&target).Updates(map[string]any{"identity_key": "new-binding", "remote_id": "860099"}).Error
				status = "updated"
			case "transaction-failure":
				err = s.DB.Callback().Update().Before("gorm:update").Register("agy_auth_update_fail", func(tx *gorm.DB) {
					if tx.Statement.Table == "agy_synced_accounts" {
						tx.AddError(errors.New("injected account metadata failure"))
					}
				})
				t.Cleanup(func() { s.DB.Callback().Update().Remove("agy_auth_update_fail") })
				status = "updated"
			}
			if err != nil {
				t.Fatal(err)
			}
			before := agyOnlyAccount(t, s, owner)
			current, err := s.FinishAGYAuthJSONUpdate(ctx, audit, status, "860077", "", at.Add(time.Minute))
			if mode == "transaction-failure" {
				if err == nil {
					t.Fatal("partial update succeeded")
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if (mode == "newer-success" || mode == "changed-binding") && current {
				t.Fatal("old operation overwrote newer state")
			}
			after := agyOnlyAccount(t, s, owner)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("unsuccessful or stale completion changed account")
			}
			var saved AGYAccountAuthJSONAudit
			if err = s.DB.First(&saved, audit.ID).Error; err != nil {
				t.Fatal(err)
			}
			if mode == "transaction-failure" {
				if saved.Status != "pending" || saved.FinishedAt != nil {
					t.Fatal("failed transaction partially completed audit")
				}
			} else if saved.Status != status || saved.FinishedAt == nil || saved.AuthJSONCiphertext != audit.AuthJSONCiphertext {
				t.Fatal("outcome or credential snapshot lost")
			}
		})
	}
}

// The deployed v1 schema had non-null submission execution and finish columns.
// Keep the original schema shape here to exercise migration of real ciphertext.
type agyAuthAuditV1 struct {
	ID                 uint64  `gorm:"primaryKey;index:idx_agy_auth_history_lifetime,priority:3"`
	AccountID          uint64  `gorm:"not null;index:idx_agy_auth_history_lifetime,priority:1"`
	SubmissionID       uint64  `gorm:"not null;index;index:idx_agy_auth_history_lifetime,priority:2"`
	ExecutionID        uint64  `gorm:"not null;uniqueIndex:idx_agy_auth_audit_execution"`
	OwnerID            uint64  `gorm:"not null;index"`
	ActorID            uint64  `gorm:"not null;index"`
	VendorID           uint64  `gorm:"not null;index"`
	IdentityKey        string  `gorm:"size:64;not null"`
	RequestID          string  `gorm:"size:64;not null;uniqueIndex:idx_agy_auth_audit_request"`
	Source             string  `gorm:"size:16;not null"`
	CredentialSource   string  `gorm:"size:16;not null"`
	APITokenID         *uint64 `gorm:"index"`
	Operation          string  `gorm:"size:24;not null"`
	Status             string  `gorm:"size:24;not null"`
	RemoteID           string  `gorm:"size:32;not null"`
	AuthJSONCiphertext string  `gorm:"type:longtext;not null" json:"-"`
	CreatedAt          time.Time
	FinishedAt         time.Time `gorm:"not null"`
}

func (agyAuthAuditV1) TableName() string { return "agy_account_auth_json_audits" }

func TestAGYAuthJSONUpdateMigrationPreservesDeployedSubmitCiphertext(t *testing.T) {
	s, owner, target, raw, original := agyAuthUpdateFixture(t)
	ctx := context.Background()
	legacy := agyAuthAuditV1{ID: original.ID, AccountID: original.AccountID, SubmissionID: original.SubmissionID, ExecutionID: *original.ExecutionID,
		OwnerID: original.OwnerID, ActorID: original.ActorID, VendorID: original.VendorID, IdentityKey: original.IdentityKey, RequestID: original.RequestID,
		Source: original.Source, CredentialSource: original.CredentialSource, APITokenID: original.APITokenID, Operation: original.Operation, Status: original.Status,
		RemoteID: original.RemoteID, AuthJSONCiphertext: original.AuthJSONCiphertext, CreatedAt: original.CreatedAt, FinishedAt: *original.FinishedAt}
	legacyAAD := "agy-auth-json-history:" + accountDigest(idString(legacy.AccountID), idString(legacy.OwnerID), idString(legacy.VendorID), legacy.IdentityKey, idString(legacy.SubmissionID), idString(legacy.ExecutionID), legacy.RequestID, legacy.Operation, legacy.RemoteID)
	plain, err := s.decrypt(legacyAAD, legacy.AuthJSONCiphertext)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.DB.Migrator().DropTable(&AGYAccountAuthJSONAudit{}); err != nil {
		t.Fatal(err)
	}
	if err = s.DB.AutoMigrate(&agyAuthAuditV1{}); err != nil {
		t.Fatal(err)
	}
	if err = s.DB.Create(&legacy).Error; err != nil {
		t.Fatal(err)
	}
	claudeBefore := agyAuditClaudeState(t, s)
	if err = s.EnsureAGYSchema(ctx); err != nil {
		t.Fatal(err)
	}
	var migrated AGYAccountAuthJSONAudit
	if err = s.DB.First(&migrated, original.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(original, migrated) {
		t.Fatal("schema migration altered accepted submit audit", migrated)
	}
	decoded, err := s.decrypt(agyAuthJSONAuditEncryptionKey(migrated), migrated.AuthJSONCiphertext)
	if err != nil || decoded != plain {
		t.Fatal("schema migration broke original AAD", err)
	}
	var columns []struct {
		Name    string
		NotNull bool `gorm:"column:notnull"`
	}
	if err = s.DB.Raw("PRAGMA table_info(agy_account_auth_json_audits)").Scan(&columns).Error; err != nil {
		t.Fatal(err)
	}
	for _, column := range columns {
		if (column.Name == "execution_id" || column.Name == "finished_at") && column.NotNull {
			t.Fatal("old non-null constraint remains", column.Name)
		}
	}
	for _, index := range []string{"idx_agy_auth_audit_execution", "idx_agy_auth_audit_request", "idx_agy_auth_history_lifetime"} {
		if !s.DB.Migrator().HasIndex(&AGYAccountAuthJSONAudit{}, index) {
			t.Fatal("migration dropped audit index", index)
		}
	}
	for i := 0; i < 2; i++ {
		if _, err = s.BeginAGYAuthJSONUpdate(ctx, target, owner.ID, fmt.Sprintf("agy-migrated-update-%d", i), "web", nil, nil, raw); err != nil {
			t.Fatal("cannot append independent update audit after migration", err)
		}
	}
	if _, err = s.BackfillAGYSubmissionAudits(ctx, true); err != nil {
		t.Fatal("migration/update broke backfill", err)
	}
	if after := agyAuditClaudeState(t, s); !reflect.DeepEqual(claudeBefore, after) {
		t.Fatal("AGY migration changed Claude data/schema")
	}
}

func TestAGYAuthJSONUpdateTargetUsesOwnerOnlyAndAcceptedSubmission(t *testing.T) {
	s, owner, target, _, _ := agyAuthUpdateFixture(t)
	ctx := context.Background()
	other := tokenUser(t, s, "agy-lookup-other@example.com")
	if _, err := s.AGYAccountAuthJSONTarget(ctx, other.ID, "tk-register-0", target.Account); !errors.Is(err, ErrNotFound) {
		t.Fatal("other token owner gained target", err)
	}
	submissionID := *target.CurrentSubmissionID
	if err := s.DB.Model(&target).Update("current_submission_id", nil).Error; err != nil {
		t.Fatal(err)
	}
	_, err := s.AGYAccountAuthJSONTarget(ctx, owner.ID, "tk-register-0", target.Account)
	agyRequireCode(t, err, "ACCOUNT_NOT_ACCEPTED")
	if err = s.DB.Model(&target).Update("current_submission_id", submissionID).Error; err != nil {
		t.Fatal(err)
	}
	if err = s.DB.Model(&Vendor{}).Where("id = ?", target.VendorID).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	_, err = s.AGYAccountAuthJSONTarget(ctx, owner.ID, "tk-register-0", target.Account)
	agyRequireCode(t, err, "AUTH_JSON_UNSUPPORTED")
}

func TestAGYAuthJSONUpdateMySQLNullableMigrationDDL(t *testing.T) {
	s, _, _, _, _ := agyAuthUpdateFixture(t)
	conn, err := s.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	db, err := gorm.Open(mysql.New(mysql.Config{Conn: conn, SkipInitializeWithVersion: true}), &gorm.Config{DryRun: true, DisableAutomaticPing: true, SkipDefaultTransaction: true, Logger: logger.New(log.New(&output, "", 0), logger.Config{LogLevel: logger.Info})})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"ExecutionID", "FinishedAt"} {
		if err = db.Migrator().AlterColumn(&AGYAccountAuthJSONAudit{}, field); err != nil {
			t.Fatal(err)
		}
	}
	sql := output.String()
	if !strings.Contains(sql, "ALTER TABLE `agy_account_auth_json_audits` MODIFY COLUMN `execution_id` bigint unsigned") || !strings.Contains(sql, "ALTER TABLE `agy_account_auth_json_audits` MODIFY COLUMN `finished_at` datetime") || strings.Contains(sql, "NOT NULL") {
		t.Fatal("MySQL audit migration does not relax nullable constraints", sql)
	}
}

func TestAGYAuthJSONUpdateTimestampTracksAccountIdentity(t *testing.T) {
	s, owner, target, raw, _ := agyAuthUpdateFixture(t)
	ctx := context.Background()
	audit, err := s.BeginAGYAuthJSONUpdate(ctx, target, owner.ID, "agy-update-timestamp", "web", nil, nil, raw)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	if _, err = s.FinishAGYAuthJSONUpdate(ctx, audit, "updated", *target.RemoteID, "", at); err != nil {
		t.Fatal(err)
	}
	// An accepted repeat for the same binding retains credential history.
	agyAccountFixtureSubmission(t, s, owner, target.Account, *target.RemoteID, "accepted", at.Add(time.Minute))
	current := agyOnlyAccount(t, s, owner)
	if current.AuthJSONUpdatedAt == nil || !current.AuthJSONUpdatedAt.Equal(at) {
		t.Fatal("same binding lost credential update timestamp")
	}
	// A genuinely different upstream identity cannot inherit that timestamp.
	agyAccountFixtureSubmission(t, s, owner, target.Account, "860099", "accepted", at.Add(2*time.Minute))
	current = agyOnlyAccount(t, s, owner)
	if current.IdentityKey == target.IdentityKey || current.AuthJSONUpdatedAt != nil {
		t.Fatal("new account identity inherited old credential timestamp")
	}
}

func TestAGYAuthJSONUpdateBackfillStillRejectsSubmitAuditKeyConflicts(t *testing.T) {
	s, _, _, _, original := agyAuthUpdateFixture(t)
	// A malformed row reusing a submit's execution/request IDs must not be
	// mistaken for a legitimate update merely because its operation changed.
	if err := s.DB.Model(&original).Update("operation", "update").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.BackfillAGYSubmissionAudits(context.Background(), true); err == nil {
		t.Fatal("backfill ignored a conflicting submit audit key")
	}
}

func TestAGYAuthJSONWebCoreSeparatesOwnerAdministratorAndAPIToken(t *testing.T) {
	s, owner, target, raw, _ := agyAuthUpdateFixture(t)
	ctx := context.Background()
	admin := User{Email: "agy-update-core-admin@example.com", Role: "admin", Status: "active", PasswordHash: "unused-test-hash"}
	other := User{Email: "agy-update-core-other@example.com", Role: "member", Status: "active", PasswordHash: "unused-test-hash"}
	for _, user := range []*User{&admin, &other} {
		if err := s.DB.Create(user).Error; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AGYWebAuthJSONTarget(ctx, owner.ID, target.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AGYWebAuthJSONTarget(ctx, admin.ID, target.ID, false); !errors.Is(err, ErrNotFound) {
		t.Fatal("admin personal route bypassed owner scope", err)
	}
	if _, err := s.AGYWebAuthJSONTarget(ctx, other.ID, target.ID, true); err == nil {
		t.Fatal("ordinary member obtained administrative scope")
	}
	if _, err := s.AGYWebAuthJSONTarget(ctx, admin.ID, target.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginAGYAuthJSONUpdate(ctx, target, other.ID, "ordinary-user-update", "web", nil, nil, raw); err == nil {
		t.Fatal("ordinary member started another owner's credential update")
	}
	tokenID, revision := uint64(1), uint64(1)
	if _, err := s.BeginAGYAuthJSONUpdate(ctx, target, admin.ID, "admin-token-update", "api", &tokenID, &revision, raw); err == nil {
		t.Fatal("personal API token inherited administrator rights")
	}
	audit, err := s.BeginAGYAuthJSONUpdate(ctx, target, admin.ID, "admin-web-oauth-update", "web", nil, nil, raw, "oauth")
	if err != nil {
		t.Fatal(err)
	}
	if audit.OwnerID != owner.ID || audit.ActorID != admin.ID || audit.CredentialSource != "oauth" || audit.APITokenID != nil {
		t.Fatal("web administrative audit attributed incorrectly")
	}
	if err = s.CheckAGYAuthJSONUpdate(ctx, target, audit.ID, *target.RemoteID); err != nil {
		t.Fatal(err)
	}
	if err = s.DB.Model(&admin).UpdateColumn("role", "member").Error; err != nil {
		t.Fatal(err)
	}
	if err = s.CheckAGYAuthJSONUpdate(ctx, target, audit.ID, *target.RemoteID); err == nil {
		t.Fatal("demoted administrator can still dispatch update")
	}
}
