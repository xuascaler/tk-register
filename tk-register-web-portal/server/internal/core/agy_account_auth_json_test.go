package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func agyAuthJSONAuditCount(t *testing.T, s *Store, want int64) {
	t.Helper()
	var count int64
	if err := s.DB.Model(&AGYAccountAuthJSONAudit{}).Count(&count).Error; err != nil || count != want {
		t.Fatalf("AGY Auth JSON audit count=%d want=%d err=%v", count, want, err)
	}
}

func decodeAGYAuditAuthJSON(t *testing.T, raw string) map[string]any {
	t.Helper()
	var out map[string]any
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAGYAuthJSONAuditAcceptedSourcesPreserveCompleteCredentials(t *testing.T) {
	for _, tc := range []struct {
		name, source, credentialSource string
		stringInput                    bool
	}{
		{"web-json", "web", "json", false},
		{"web-oauth", "web", "oauth", false},
		{"web-refresh-token", "web", "refresh_token", false},
		{"api-json", "api", "json", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, owner, parameters := agyFixture(t)
			ctx := context.Background()
			auth := parameters["auth_json"].(map[string]any)
			auth["extension"] = map[string]any{
				"counter": json.Number("9007199254740993"), "enabled": true,
				"nested": []any{json.Number("18446744073709551615"), "nested-private-value", nil},
				"large":  strings.Repeat("private-extension-", 5000),
			}
			auth["token"].(map[string]any)["future_token_field"] = "private-token-extension"
			expectedRaw, err := json.Marshal(auth)
			if err != nil {
				t.Fatal(err)
			}
			if tc.stringInput {
				parameters["auth_json"] = string(expectedRaw)
			}
			var tokenID *uint64
			if tc.source == "api" {
				issued, err := service.Store.GenerateAPIToken(ctx, owner.ID)
				if err != nil {
					t.Fatal(err)
				}
				id, err := ParseBusinessID(issued.Token.ID)
				if err != nil {
					t.Fatal(err)
				}
				tokenID = &id
			}
			calls := 0
			service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
				calls++
				agyAuthJSONAuditCount(t, service.Store, 0)
				return apiRemoteResponse(201, `{"id":9007199254740993,"alias":"agy-safe-20261210"}`), nil
			})
			input := agyInput(parameters, "agy-auth-audit-accepted-0001")
			input.CredentialSource = tc.credentialSource
			result, err := service.Create(ctx, owner.ID, input, tc.source, tokenID)
			if err != nil || result.Submission.Status != "accepted" {
				t.Fatalf("submission was not accepted: %v %+v", err, result)
			}
			agyAuthJSONAuditCount(t, service.Store, 1)
			var audit AGYAccountAuthJSONAudit
			var submission AGYSubmission
			var execution AGYProtocolExecution
			if err := service.Store.DB.First(&audit).Error; err != nil {
				t.Fatal(err)
			}
			if err := service.Store.DB.First(&submission, result.Submission.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := service.Store.DB.Where("submission_id = ?", submission.ID).First(&execution).Error; err != nil {
				t.Fatal(err)
			}
			account := agyOnlyAccount(t, service.Store, owner)
			if audit.ID == 0 || audit.AccountID != account.ID || audit.SubmissionID != submission.ID || (audit.ExecutionID == nil || *audit.ExecutionID != execution.ID) || audit.OwnerID != owner.ID || audit.ActorID != owner.ID || audit.VendorID != account.VendorID || audit.IdentityKey != account.IdentityKey || audit.RequestID != execution.RequestID || audit.Source != tc.source || audit.CredentialSource != tc.credentialSource || !reflect.DeepEqual(audit.APITokenID, tokenID) || audit.Operation != "submit" || audit.Status != "accepted" || audit.RemoteID != "9007199254740993" {
				t.Fatalf("audit attribution or account binding differs from submission: %+v", audit)
			}
			if audit.CreatedAt.IsZero() || submission.FinishedAt == nil || !audit.FinishedAt.Equal(*submission.FinishedAt) {
				t.Fatal("accepted audit is missing completion metadata")
			}
			if !strings.HasPrefix(audit.AuthJSONCiphertext, "enc:v1:") || len(audit.AuthJSONCiphertext) < 65536 || audit.AuthJSONCiphertext == submission.SecretParametersCiphertext {
				t.Fatal("audit credentials are missing, truncated or copied under submission AAD")
			}
			plain, err := service.Store.decrypt(agyAuthJSONAuditEncryptionKey(audit), audit.AuthJSONCiphertext)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(decodeAGYAuditAuthJSON(t, plain), decodeAGYAuditAuthJSON(t, string(expectedRaw))) {
				t.Fatal("audit did not preserve complete Auth JSON, nested fields or large integers")
			}
			for _, mutate := range []func(*AGYAccountAuthJSONAudit){
				func(v *AGYAccountAuthJSONAudit) { v.AccountID++ },
				func(v *AGYAccountAuthJSONAudit) { v.OwnerID++ },
				func(v *AGYAccountAuthJSONAudit) { id := *v.ExecutionID + 1; v.ExecutionID = &id },
				func(v *AGYAccountAuthJSONAudit) { v.RequestID += "-transplanted" },
				func(v *AGYAccountAuthJSONAudit) { v.IdentityKey += "-transplanted" },
			} {
				changed := audit
				mutate(&changed)
				if _, err := service.Store.decrypt(agyAuthJSONAuditEncryptionKey(changed), audit.AuthJSONCiphertext); err == nil {
					t.Fatal("audit ciphertext can be transplanted to another binding")
				}
			}
			encodedAudit, err := json.Marshal(audit)
			if err != nil {
				t.Fatal(err)
			}
			encodedPublic, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{"agy-access-secret", "agy-refresh-secret", "private-project", "nested-private-value", "private-token-extension", "private-extension-", "proxy-p%40ss", "shared-agy-vendor-secret"} {
				for _, output := range []string{audit.AuthJSONCiphertext, string(encodedAudit), string(encodedPublic), submission.ParametersJSON, execution.RequestJSON, execution.ResultJSON} {
					if strings.Contains(output, secret) {
						t.Fatal("Auth JSON audit or public result leaked a plaintext credential", secret)
					}
				}
			}
			if strings.Contains(string(encodedAudit), audit.AuthJSONCiphertext) || strings.Contains(string(encodedAudit), "AuthJSONCiphertext") || strings.Contains(string(encodedAudit), "auth_json_ciphertext") {
				t.Fatal("audit JSON serialized its encrypted payload")
			}
			var jobs []AGYAccountPostSubmitSyncJob
			if err := service.Store.DB.Find(&jobs).Error; err != nil || len(jobs) != 1 {
				t.Fatal("accepted submission must retain its one initial sync job", err, len(jobs))
			}
			job := jobs[0]
			if job.AccountID != account.ID || job.UserID != owner.ID || job.SubmissionID != submission.ID || job.SubmissionTriggerID == nil || *job.SubmissionTriggerID != submission.ID || job.IdentityKey != account.IdentityKey || job.Source != "submit" || job.Status != "pending" || job.AttemptCount != 0 || job.SuccessCount != 0 || job.FailureCount != 0 || job.StartedAt != nil || job.FinishedAt != nil || job.NextRunAt.Sub(job.CreatedAt) != 10*time.Second {
				t.Fatalf("audit changed first post-submit synchronization scheduling: %+v", job)
			}
			replay, err := service.Create(ctx, owner.ID, input, tc.source, tokenID)
			if err != nil || replay.Submission.ID != result.Submission.ID || calls != 1 {
				t.Fatal("same request replay sent another upstream submission", err, calls)
			}
			agyAuthJSONAuditCount(t, service.Store, 1)
			var savedAudit AGYAccountAuthJSONAudit
			var savedJob AGYAccountPostSubmitSyncJob
			if err := service.Store.DB.First(&savedAudit, audit.ID).Error; err != nil {
				t.Fatal(err)
			}
			if err := service.Store.DB.First(&savedJob, job.ID).Error; err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(audit, savedAudit) || !reflect.DeepEqual(job, savedJob) {
				t.Fatal("same request replay changed audit history or the initial sync job")
			}
			for _, duplicateExecution := range []bool{true, false} {
				duplicate := audit
				duplicate.ID = 0
				if duplicateExecution {
					duplicate.RequestID += "-different-request"
				} else {
					id := *duplicate.ExecutionID + 1
					duplicate.ExecutionID = &id
				}
				if err := service.Store.DB.Create(&duplicate).Error; err == nil {
					t.Fatal("audit accepted a duplicate execution or request ID")
				}
			}
			agyAuthJSONAuditCount(t, service.Store, 1)
		})
	}
}

func TestAGYAuthJSONAuditRejectedUnknownAndRunningHaveNoAudit(t *testing.T) {
	for _, tc := range []struct {
		name, body, status string
		httpStatus         int
		transportError     error
	}{
		{"rejected", `{"error":"invalid account"}`, "failed", 400, nil},
		{"server-error", `{"error":"unavailable"}`, "unknown", 503, nil},
		{"incomplete-acceptance", `{"id":860077}`, "unknown", 201, nil},
		{"timeout", "", "unknown", 0, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, owner, parameters := agyFixture(t)
			ctx := context.Background()
			input := agyInput(parameters, "agy-auth-audit-unaccepted-0001")
			calls := 0
			service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
				calls++
				agyAuthJSONAuditCount(t, service.Store, 0)
				// The durable running intent is visible while the upstream result is pending.
				running, err := service.Create(ctx, owner.ID, input, "web", nil)
				if err != nil || running.Submission.Status != "running" || calls != 1 {
					t.Fatal("running replay changed or resent the pending submission", err)
				}
				agyAuthJSONAuditCount(t, service.Store, 0)
				if tc.transportError != nil {
					return nil, tc.transportError
				}
				return apiRemoteResponse(tc.httpStatus, tc.body), nil
			})
			result, err := service.Create(ctx, owner.ID, input, "web", nil)
			if err != nil || result.Submission.Status != tc.status {
				t.Fatalf("wrong submission result: %+v %v", result, err)
			}
			agyAuthJSONAuditCount(t, service.Store, 0)
			var jobs int64
			if err := service.Store.DB.Model(&AGYAccountPostSubmitSyncJob{}).Count(&jobs).Error; err != nil || jobs != 0 {
				t.Fatal("unaccepted submission scheduled a first synchronization", err, jobs)
			}
			replay, err := service.Create(ctx, owner.ID, input, "web", nil)
			if err != nil || replay.Submission.ID != result.Submission.ID || calls != 1 {
				t.Fatal("replay resent an unaccepted submission", err, calls)
			}
			agyAuthJSONAuditCount(t, service.Store, 0)
		})
	}
}

func TestAGYAuthJSONAuditAndJobFailuresRollBackAcceptedResult(t *testing.T) {
	for _, failTable := range []string{"agy_account_auth_json_audits", "agy_account_post_submit_sync_jobs"} {
		t.Run(failTable, func(t *testing.T) {
			service, owner, parameters := agyFixture(t)
			ctx := context.Background()
			callback := "agy_auth_audit_result_failure"
			failedWrites, auditsBeforeJobFailure := 0, int64(0)
			if err := service.Store.DB.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
				if tx.Statement.Table == failTable {
					failedWrites++
					if failTable == "agy_account_post_submit_sync_jobs" {
						if err := tx.Session(&gorm.Session{NewDB: true}).Model(&AGYAccountAuthJSONAudit{}).Count(&auditsBeforeJobFailure).Error; err != nil {
							t.Error(err)
						}
					}
					tx.AddError(errors.New("injected AGY audit/job persistence failure"))
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { service.Store.DB.Callback().Create().Remove(callback) })
			calls := 0
			service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
				calls++
				return apiRemoteResponse(201, `{"id":860077,"alias":"agy-safe-20261210"}`), nil
			})
			input := agyInput(parameters, "agy-auth-audit-rollback-0001")
			_, err := service.Create(ctx, owner.ID, input, "web", nil)
			agyRequireCode(t, err, "AGY_RESULT_SAVE_FAILED")
			if calls != 1 || failedWrites != 1 {
				t.Fatal("failed result transaction was retried", calls, failedWrites)
			}
			if failTable == "agy_account_post_submit_sync_jobs" && auditsBeforeJobFailure != 1 {
				t.Fatal("audit must be inserted within the result transaction before enqueueing the job", auditsBeforeJobFailure)
			}
			agyAuthJSONAuditCount(t, service.Store, 0)
			var submission AGYSubmission
			var execution AGYProtocolExecution
			if err := service.Store.DB.First(&submission).Error; err != nil {
				t.Fatal(err)
			}
			if err := service.Store.DB.First(&execution).Error; err != nil {
				t.Fatal(err)
			}
			account := agyOnlyAccount(t, service.Store, owner)
			if submission.Status != "running" || submission.RemoteID != nil || submission.FinishedAt != nil || submission.ActiveAccountKey == nil || execution.Status != "running" || execution.ResultJSON != "" || execution.FinishedAt != nil || account.SubmissionStatus != "running" || account.CurrentSubmissionID != nil || account.RemoteID != nil {
				t.Fatal("audit/job failure left a partially accepted result")
			}
			var jobs int64
			if err := service.Store.DB.Model(&AGYAccountPostSubmitSyncJob{}).Count(&jobs).Error; err != nil || jobs != 0 {
				t.Fatal("rolled-back acceptance retained a synchronization job", err, jobs)
			}
			if err := service.Store.DB.Callback().Create().Remove(callback); err != nil {
				t.Fatal(err)
			}
			replay, err := service.Create(ctx, owner.ID, input, "web", nil)
			if err != nil || replay.Submission.Status != "running" || calls != 1 {
				t.Fatal("replay resent an upstream-accepted account after local rollback", err, calls)
			}
			agyAuthJSONAuditCount(t, service.Store, 0)
		})
	}
}

func agyAuditClaudeState(t *testing.T, s *Store) map[string][]map[string]any {
	t.Helper()
	tables := []string{"submissions", "protocol_executions", "synced_accounts", "account_snapshots", "account_post_submit_sync_jobs", "account_auth_json_audits", "account_daily_usages", "overview_summaries"}
	state := make(map[string][]map[string]any)
	for _, table := range tables {
		var rows []map[string]any
		if err := s.DB.Table(table).Order("id").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		state[table] = rows
	}
	var definitions []map[string]any
	if err := s.DB.Table("sqlite_master").Select("type", "name", "tbl_name", "sql").Where("tbl_name IN ?", tables).Order("type, name").Find(&definitions).Error; err != nil {
		t.Fatal(err)
	}
	state["schema"] = definitions
	return state
}

func TestAGYAuthJSONAuditSchemaIsIdempotentWithoutHistoryBackfill(t *testing.T) {
	service, owner, parameters := agyFixture(t)
	s, ctx := service.Store, context.Background()
	// Model a database containing AGY submissions before the new audit table existed.
	if err := s.DB.Migrator().DropTable(&AGYAccountAuthJSONAudit{}); err != nil {
		t.Fatal(err)
	}
	old := agyAccountFixtureSubmission(t, s, owner, "old-agy@example.com", "860001", "accepted", time.Now().UTC().Add(-time.Hour))
	raw, err := json.Marshal(map[string]any{"auth_json": parameters["auth_json"]})
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := s.encrypt(agySubmissionSecretKey(owner.ID, old.ClientRequestKey), string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Model(&old).Update("secret_parameters_ciphertext", encrypted).Error; err != nil {
		t.Fatal(err)
	}
	var protocol ProtocolVersion
	if err := s.DB.First(&protocol).Error; err != nil {
		t.Fatal(err)
	}
	syncSubmission(t, s, owner.ID, 1, protocol.ID, "account@example.com", "claude/cc-max-20x", "accepted", "301", time.Now().UTC().Add(-time.Hour))
	targets, err := s.CollectionTargets(ctx, owner.ID, 0)
	if err != nil || len(targets) != 1 {
		t.Fatal("missing Claude fixture", err)
	}
	seedCredentialSubmission(t, s, targets[0])
	claudeAudit := beginHistoryUpdate(t, s, targets[0], "claude-preserved-during-agy-migration", nil)
	finishHistoryUpdate(t, s, claudeAudit, "updated")
	before := agyAuditClaudeState(t, s)
	for i := 0; i < 2; i++ {
		if err := s.EnsureAGYSchema(ctx); err != nil {
			t.Fatal(err)
		}
		agyAuthJSONAuditCount(t, s, 0)
	}
	service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
		return apiRemoteResponse(201, `{"id":860077,"alias":"agy-new-20261210"}`), nil
	})
	result, err := service.Create(ctx, owner.ID, agyInput(parameters, "agy-auth-audit-after-migration"), "web", nil)
	if err != nil || result.Submission.Status != "accepted" {
		t.Fatal("new submissions did not acquire the new audit", err)
	}
	var original AGYAccountAuthJSONAudit
	if err := s.DB.First(&original).Error; err != nil {
		t.Fatal(err)
	}
	var originalJobs []AGYAccountPostSubmitSyncJob
	if err := s.DB.Order("id").Find(&originalJobs).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.EnsureAGYSchema(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var audits []AGYAccountAuthJSONAudit
	var jobs []AGYAccountPostSubmitSyncJob
	if err := s.DB.Find(&audits).Error; err != nil || len(audits) != 1 || !reflect.DeepEqual(audits[0], original) || audits[0].SubmissionID == old.ID {
		t.Fatal("schema replay backfilled old credentials or changed an existing audit", err)
	}
	if err := s.DB.Order("id").Find(&jobs).Error; err != nil || !reflect.DeepEqual(jobs, originalJobs) {
		t.Fatal("schema replay changed initial synchronization jobs", err)
	}
	if after := agyAuditClaudeState(t, s); !reflect.DeepEqual(before, after) {
		t.Fatal("AGY audit migration or submission modified Claude tables or schema")
	}
}

func TestAGYAuthJSONAuditMySQLStorageFitsCompleteAuthJSON(t *testing.T) {
	parsed, err := schema.Parse(&AGYAccountAuthJSONAudit{}, &sync.Map{}, schema.NamingStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	field := parsed.LookUpField("AuthJSONCiphertext")
	if field == nil {
		t.Fatal("missing encrypted Auth JSON field")
	}
	dataType := mysql.New(mysql.Config{SkipInitializeWithVersion: true}).DataTypeOf(field)
	if dataType != "mediumtext" && dataType != "longtext" {
		t.Fatal("MySQL would truncate an encrypted Auth JSON payload larger than 64 KiB", dataType)
	}
}
