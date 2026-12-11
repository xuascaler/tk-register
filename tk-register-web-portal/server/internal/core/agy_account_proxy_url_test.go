package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func agyProxyURLAuditCount(t *testing.T, s *Store, want int64) {
	t.Helper()
	var count int64
	if err := s.DB.Model(&AGYAccountProxyURLAudit{}).Count(&count).Error; err != nil || count != want {
		t.Fatalf("proxy audit count=%d want=%d err=%v", count, want, err)
	}
}

func TestAGYProxyURLAuditAcceptedProxyAndDirectConnections(t *testing.T) {
	for _, tc := range []struct {
		name, source, credentialSource string
		omit, empty                    bool
	}{
		{"proxy-web", "web", "json", false, false},
		{"proxy-oauth", "web", "oauth", false, false},
		{"proxy-refresh-token", "web", "refresh_token", false, false},
		{"direct-refresh-token", "web", "refresh_token", true, false},
		{"proxy-api", "api", "json", false, false},
		{"direct-omitted", "web", "json", true, false},
		{"direct-empty", "web", "json", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, owner, parameters := agyFixture(t)
			ctx := context.Background()
			want := parameters["proxy_url"].(string)
			if tc.omit || tc.empty {
				want = ""
				parameters["proxy_url"] = ""
				if tc.omit {
					delete(parameters, "proxy_url")
				}
				// An Auth JSON extension must not be mistaken for the actual proxy.
				parameters["auth_json"].(map[string]any)["proxy_url"] = "http://unused.example:8080"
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
				agyProxyURLAuditCount(t, service.Store, 0)
				return apiRemoteResponse(201, `{"id":860077,"alias":"agy-test-20261210"}`), nil
			})
			input := agyInput(parameters, "agy-proxy-audit-accepted-0001")
			input.CredentialSource = tc.credentialSource
			result, err := service.Create(ctx, owner.ID, input, tc.source, tokenID)
			if err != nil || result.Submission.Status != "accepted" {
				t.Fatal("expected accepted submission", err)
			}
			agyProxyURLAuditCount(t, service.Store, 1)
			agyAuthJSONAuditCount(t, service.Store, 1)
			var audit AGYAccountProxyURLAudit
			if err := service.Store.DB.First(&audit).Error; err != nil {
				t.Fatal(err)
			}
			account := agyOnlyAccount(t, service.Store, owner)
			if audit.AccountID != account.ID || audit.OwnerID != owner.ID || audit.ActorID != owner.ID || audit.VendorID != account.VendorID || audit.IdentityKey != account.IdentityKey || idString(audit.SubmissionID) != result.Submission.ID || audit.ExecutionID == nil || *audit.ExecutionID == 0 || audit.RequestID == "" || audit.RemoteID != "860077" || audit.Source != tc.source || audit.CredentialSource != tc.credentialSource || !reflect.DeepEqual(audit.APITokenID, tokenID) || audit.Operation != "submit" || audit.Status != "accepted" || audit.FinishedAt == nil || audit.FinishedAt.IsZero() {
				t.Fatal("proxy audit attribution differs from submission")
			}
			if !strings.HasPrefix(audit.ProxyURLCiphertext, "enc:v1:") {
				t.Fatal("proxy or direct-connection snapshot was not encrypted")
			}
			plain, err := service.Store.decrypt(agyProxyURLAuditEncryptionKey(audit), audit.ProxyURLCiphertext)
			if err != nil {
				t.Fatal(err)
			}
			var payload map[string]string
			if err := json.Unmarshal([]byte(plain), &payload); err != nil || len(payload) != 1 || payload["proxy_url"] != want {
				t.Fatal("proxy snapshot differs from the submitted top-level proxy", err)
			}
			changed := audit
			changed.AccountID++
			if _, err := service.Store.decrypt(agyProxyURLAuditEncryptionKey(changed), audit.ProxyURLCiphertext); err == nil {
				t.Fatal("proxy ciphertext can be moved to another account")
			}
			var authAudit AGYAccountAuthJSONAudit
			if err := service.Store.DB.First(&authAudit).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := service.Store.decrypt(agyAuthJSONAuditEncryptionKey(authAudit), audit.ProxyURLCiphertext); err == nil {
				t.Fatal("proxy ciphertext is interchangeable with Auth JSON ciphertext")
			}
			encoded, _ := json.Marshal(audit)
			public, _ := json.Marshal(result)
			for _, output := range []string{string(encoded), string(public), audit.ProxyURLCiphertext} {
				if strings.Contains(output, "proxy-user") || strings.Contains(output, "proxy-p%40ss") || strings.Contains(output, "unused.example") {
					t.Fatal("proxy credentials leaked outside encryption")
				}
			}
			if strings.Contains(string(encoded), audit.ProxyURLCiphertext) {
				t.Fatal("audit JSON exposes ciphertext")
			}
			if _, err := service.Create(ctx, owner.ID, input, tc.source, tokenID); err != nil || calls != 1 {
				t.Fatal("replay resent upstream submission", err, calls)
			}
			agyProxyURLAuditCount(t, service.Store, 1)
			var replayed AGYAccountProxyURLAudit
			if err := service.Store.DB.First(&replayed, audit.ID).Error; err != nil || !reflect.DeepEqual(audit, replayed) {
				t.Fatal("replay changed the original audit", err)
			}
		})
	}
}

func TestAGYProxyURLAuditUnacceptedAndRolledBackResults(t *testing.T) {
	for _, tc := range []struct {
		name, failTable, wantStatus string
		httpStatus                  int
	}{
		{"rejected", "", "failed", 400},
		{"unknown", "", "unknown", 503},
		{"auth-audit-failure", "agy_account_auth_json_audits", "running", 201},
		{"proxy-audit-failure", "agy_account_proxy_url_audits", "running", 201},
		{"job-failure", "agy_account_post_submit_sync_jobs", "running", 201},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, owner, parameters := agyFixture(t)
			ctx := context.Background()
			if tc.failTable != "" {
				const callback = "fail_agy_proxy_result"
				if err := service.Store.DB.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
					if tx.Statement.Table == tc.failTable {
						tx.AddError(errors.New("injected proxy audit transaction failure"))
					}
				}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { service.Store.DB.Callback().Create().Remove(callback) })
			}
			calls := 0
			service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
				calls++
				agyProxyURLAuditCount(t, service.Store, 0)
				return apiRemoteResponse(tc.httpStatus, `{"id":860077,"alias":"agy-test-20261210"}`), nil
			})
			input := agyInput(parameters, "agy-proxy-audit-failure-0001")
			_, err := service.Create(ctx, owner.ID, input, "web", nil)
			if tc.failTable != "" {
				agyRequireCode(t, err, "AGY_RESULT_SAVE_FAILED")
			} else if err != nil {
				t.Fatal(err)
			}
			agyProxyURLAuditCount(t, service.Store, 0)
			agyAuthJSONAuditCount(t, service.Store, 0)
			var submission AGYSubmission
			if err := service.Store.DB.First(&submission).Error; err != nil || submission.Status != tc.wantStatus {
				t.Fatal("unexpected persisted submission outcome", err)
			}
			var jobs int64
			if err := service.Store.DB.Model(&AGYAccountPostSubmitSyncJob{}).Count(&jobs).Error; err != nil || jobs != 0 {
				t.Fatal("unaccepted result retained a sync job", err)
			}
			if tc.failTable != "" {
				account := agyOnlyAccount(t, service.Store, owner)
				var execution AGYProtocolExecution
				if err := service.Store.DB.First(&execution).Error; err != nil || execution.Status != "running" || execution.FinishedAt != nil || account.CurrentSubmissionID != nil || account.RemoteID != nil || submission.RemoteID != nil {
					t.Fatal("failed result transaction only partially rolled back", err)
				}
			}
			if _, err := service.Create(ctx, owner.ID, input, "web", nil); err != nil || calls != 1 {
				t.Fatal("failed/unconfirmed replay resent upstream request", err, calls)
			}
			agyProxyURLAuditCount(t, service.Store, 0)
		})
	}
}

func TestAGYProxyURLAuditMigrationDoesNotBackfill(t *testing.T) {
	service, owner, _ := agyFixture(t)
	s := service.Store
	if err := s.DB.Migrator().DropTable(&AGYAccountProxyURLAudit{}); err != nil {
		t.Fatal(err)
	}
	agyAccountFixtureSubmission(t, s, owner, "old-proxy@example.com", "860001", "accepted", time.Now().UTC().Add(-time.Hour))
	before := agyAuditClaudeState(t, s)
	for i := 0; i < 2; i++ {
		if err := s.EnsureAGYSchema(context.Background()); err != nil {
			t.Fatal(err)
		}
		agyProxyURLAuditCount(t, s, 0)
	}
	if !reflect.DeepEqual(before, agyAuditClaudeState(t, s)) {
		t.Fatal("AGY proxy audit migration modified Claude")
	}
}
