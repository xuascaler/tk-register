package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"goapi-tk-register/server/common"
	"gorm.io/gorm"
)

func agyFixture(t *testing.T) (*AGYService, User, map[string]any) {
	t.Helper()
	store, err := Open("sqlite", filepath.Join(t.TempDir(), "agy.sqlite"), strings.Repeat("g", 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.EnsureAGYSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	user := User{Email: "agy-owner@example.com", PasswordHash: "test-hash", Role: "admin", Status: "active", EmailVerifiedAt: time.Now().UTC()}
	if err := store.CreateUser(context.Background(), &user); err != nil {
		t.Fatal(err)
	}
	token := "shared-agy-vendor-secret"
	if _, err := store.PatchVendor(context.Background(), 1, user.ID, VendorPatch{AccessToken: &token}); err != nil {
		t.Fatal(err)
	}
	parameters := map[string]any{
		"plan": "agy/pro", "account": "agy-account@example.com", "register_location": "JP",
		"register_time": "2026-11-30", "plan_start_time": "2026-12-01", "plan_end_time": "2027-01-01",
		"auth_json": map[string]any{"auth_method": "consumer", "id_token_email": "agy-account@example.com", "token": map[string]any{
			"access_token": "agy-access-secret", "refresh_token": "agy-refresh-secret", "expiry": "2027-01-01T00:00:00Z"}, "project_id": "private-project"},
		"proxy_url": "socks5://proxy-user:proxy-p%40ss@proxy.example.com:3000", "remark": "test remark",
	}
	service := &AGYService{Store: store, ErrorLogger: log.New(io.Discard, "", 0)}
	return service, user, parameters
}

func agyInput(parameters map[string]any, key string) AGYCreateSubmissionInput {
	return AGYCreateSubmissionInput{ClientRequestKey: key, Parameters: parameters, CredentialSource: "json"}
}

func agyRequireCode(t *testing.T, err error, code string) {
	t.Helper()
	var target *VendorError
	if !errors.As(err, &target) || target.Code != code {
		t.Fatalf("expected error code %s, got %v", code, err)
	}
}

func TestAGYSubmitPersistsEncryptedCredentialsAndIsolatesClaude(t *testing.T) {
	service, user, parameters := agyFixture(t)
	var calls int
	service.Transport = storageTransport(func(request *http.Request) (*http.Response, error) {
		calls++
		if request.Method != "POST" || request.URL.String() != VendorOrigin+AGYSubmitPath || request.Header.Get("Authorization") != "Bearer shared-agy-vendor-secret" {
			t.Error("wrong AGY target or configured credential")
		}
		if request.GetBody != nil || request.Header.Get("Idempotency-Key") != "" || request.Header.Get("X-Request-ID") == "" {
			t.Error("unexpected transport replay settings or missing tracking id")
		}
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["register_time"] != parameters["register_time"] || body["proxy_url"] != parameters["proxy_url"] || body["register_location"] != "JP" || body["plan"] != "agy/pro" || body["auth_json"].(map[string]any)["project_id"] != "private-project" {
			t.Error("AGY request parameters were changed or dropped")
		}
		if _, exists := body["password"]; exists {
			t.Error("Claude fields leaked into AGY")
		}
		return apiRemoteResponse(201, `{"id":9007199254740993,"alias":"agy-温州润晨-20261210","msg":"提交成功"}`), nil
	})
	input := agyInput(parameters, "agy-encryption-request-0001")
	result, err := service.Create(context.Background(), user.ID, input, "web", nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Submission.Status != "accepted" || result.Submission.RemoteID == nil || *result.Submission.RemoteID != "9007199254740993" || result.Submission.RemoteAlias == nil || *result.Submission.RemoteAlias != "agy-xxxx-20261210" {
		t.Fatalf("invalid success response: %+v", result.Submission)
	}
	var record AGYSubmission
	if err := service.Store.DB.First(&record, result.Submission.ID).Error; err != nil {
		t.Fatal(err)
	}
	if record.RemoteAlias == nil || *record.RemoteAlias != "agy-温州润晨-20261210" {
		t.Fatal("original upstream alias was lost from internal storage")
	}
	if record.ActiveAccountKey == nil || record.CredentialSource != "json" || record.Source != "web" || record.UserID != user.ID || record.CredentialID == 0 {
		t.Fatal("missing attribution or accepted account lock")
	}
	var safeParameters map[string]any
	if err := json.Unmarshal([]byte(record.ParametersJSON), &safeParameters); err != nil || safeParameters["register_time"] != parameters["register_time"] {
		t.Fatal("submission history lost the supplied registration date", err)
	}
	plain, err := service.Store.decrypt(agySubmissionSecretKey(user.ID, input.ClientRequestKey), record.SecretParametersCiphertext)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := common.Unmarshal([]byte(plain), &saved); err != nil || saved["proxy_url"] != parameters["proxy_url"] || saved["auth_json"].(map[string]any)["project_id"] != "private-project" {
		t.Fatal("encrypted Auth JSON or proxy snapshot lost data")
	}
	public, _ := json.Marshal(result)
	if strings.Contains(string(public), "温州润晨") {
		t.Fatal("supplier name exposed in AGY response")
	}
	for _, secret := range []string{"agy-access-secret", "agy-refresh-secret", "private-project", "proxy-p%40ss", "shared-agy-vendor-secret"} {
		if strings.Contains(record.ParametersJSON, secret) || strings.Contains(string(public), secret) || strings.Contains(record.SecretParametersCiphertext, secret) {
			t.Fatalf("plaintext credential leaked: %q", secret)
		}
	}
	for _, table := range []string{"submissions", "protocol_executions", "synced_accounts", "account_snapshots", "account_post_submit_sync_jobs", "account_auth_json_audits"} {
		var count int64
		if err := service.Store.DB.Table(table).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("AGY touched %s: count=%d err=%v", table, count, err)
		}
	}
	if service.Store.DB.Migrator().HasTable("account_credentials") {
		t.Fatal("obsolete account_credentials table was created")
	}
	// Existing result can be read even when the vendor is later disabled.
	if err := service.Store.DB.Model(&Vendor{}).Where("id = ?", record.VendorID).Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	replay, err := service.Create(context.Background(), user.ID, input, "web", nil)
	if err != nil || replay.Submission.ID != result.Submission.ID || calls != 1 {
		t.Fatalf("idempotent replay resent or changed the result: calls=%d err=%v", calls, err)
	}
	parameters["remark"] = "changed"
	_, err = service.Create(context.Background(), user.ID, input, "web", nil)
	agyRequireCode(t, err, "IDEMPOTENCY_CONFLICT")
}

func TestAGYUnknownResultsKeepAccountOccupiedAndNeverRetry(t *testing.T) {
	cases := []struct {
		name, body, code string
		status           int
		transportError   error
	}{
		{"timeout", "", "UPSTREAM_TIMEOUT", 0, context.DeadlineExceeded},
		{"connection", "", "UPSTREAM_UNCONFIRMED", 0, errors.New("request connection reset")},
		{"server", `{"error":"internal"}`, "UPSTREAM_UNCONFIRMED", 503, nil},
		{"redirect", `{"id":10,"alias":"agy-ok"}`, "UPSTREAM_UNCONFIRMED", 302, nil},
		{"id missing", `{"alias":"agy-ok"}`, "UPSTREAM_ACCEPTANCE_INCOMPLETE", 200, nil},
		{"alias missing", `{"id":10}`, "UPSTREAM_ACCEPTANCE_INCOMPLETE", 201, nil},
		{"alias wrong type", `{"id":10,"alias":7}`, "UPSTREAM_ACCEPTANCE_INCOMPLETE", 200, nil},
		{"zero id", `{"id":0,"alias":"agy-ok"}`, "UPSTREAM_ACCEPTANCE_INCOMPLETE", 200, nil},
		{"msg only", `{"msg":"提交成功"}`, "UPSTREAM_ACCEPTANCE_INCOMPLETE", 200, nil},
		{"envelope", `{"data":{"id":10,"alias":"agy-ok"}}`, "UPSTREAM_ACCEPTANCE_INCOMPLETE", 200, nil},
		{"invalid JSON", `{`, "UPSTREAM_ACCEPTANCE_INCOMPLETE", 200, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			service, user, parameters := agyFixture(t)
			calls := 0
			service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
				calls++
				if tc.transportError != nil {
					return nil, tc.transportError
				}
				return apiRemoteResponse(tc.status, tc.body), nil
			})
			input := agyInput(parameters, "agy-uncertain-request-0001")
			first, err := service.Create(context.Background(), user.ID, input, "web", nil)
			if err != nil || first.Submission.Status != "unknown" || len(first.Executions) != 1 || first.Executions[0].ErrorCode == nil || *first.Executions[0].ErrorCode != tc.code {
				t.Fatalf("wrong uncertain result: %+v %v", first, err)
			}
			if tc.code == "UPSTREAM_ACCEPTANCE_INCOMPLETE" && (first.Executions[0].Message == nil || !strings.Contains(*first.Executions[0].Message, "upstream returned success")) {
				t.Fatal("malformed acceptance confused with a timeout")
			}
			second, err := service.Create(context.Background(), user.ID, input, "web", nil)
			if err != nil || second.Submission.ID != first.Submission.ID || calls != 1 {
				t.Fatal("uncertain result was resubmitted on replay")
			}
			input.ClientRequestKey = "agy-uncertain-request-0002"
			_, err = service.Create(context.Background(), user.ID, input, "web", nil)
			agyRequireCode(t, err, "AGY_RESULT_UNCONFIRMED")
			if calls != 1 {
				t.Fatal("new request key resent an uncertain account")
			}
		})
	}
}

func TestAGYDefiniteRejectionAllowsNewExplicitAttemptAndSanitizesDiagnostics(t *testing.T) {
	for _, status := range []int{400, 403} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			service, user, parameters := agyFixture(t)
			var calls int
			body := `{"detail":"echo agy-access-secret proxy-p@ss shared-agy-vendor-secret","proxy_url":"socks5://proxy-user:proxy-p%40ss@proxy.example.com:3000"}`
			var output bytes.Buffer
			service.ErrorLogger = log.New(&output, "", 0)
			service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return apiRemoteResponse(status, body), nil
				}
				return apiRemoteResponse(200, `{"id":"12345","alias":"agy-retried"}`), nil
			})
			input := agyInput(parameters, "agy-rejection-request-0001")
			result, err := service.Create(context.Background(), user.ID, input, "web", nil)
			if err != nil || result.Submission.Status != "failed" {
				t.Fatalf("documented rejection not failed: %v %+v", err, result)
			}
			var execution AGYProtocolExecution
			if err := service.Store.DB.Where("submission_id = ?", result.Submission.ID).First(&execution).Error; err != nil {
				t.Fatal(err)
			}
			plain, err := service.Store.decrypt("agy-execution:"+execution.RequestID, execution.ErrorBodyCiphertext)
			if err != nil || plain != body {
				t.Fatal("encrypted diagnostic not preserved")
			}
			public, _ := json.Marshal(result)
			for _, secret := range []string{"agy-access-secret", "proxy-p@ss", "proxy-p%40ss", "shared-agy-vendor-secret"} {
				if strings.Contains(string(public), secret) || strings.Contains(execution.ErrorBody, secret) || strings.Contains(output.String(), secret) {
					t.Fatal("credential echoed in public diagnostics/logs")
				}
			}
			input.ClientRequestKey = "agy-rejection-request-0002"
			result, err = service.Create(context.Background(), user.ID, input, "web", nil)
			if err != nil || result.Submission.Status != "accepted" || *result.Submission.RemoteID != "12345" || calls != 2 {
				t.Fatalf("explicit retry after rejection failed: %+v %v calls=%d", result, err, calls)
			}
		})
	}
}

func TestAGYPartialAndOversizedResponsesRemainUnknownWithoutPlaintext(t *testing.T) {
	for _, partial := range []bool{true, false} {
		service, user, parameters := agyFixture(t)
		service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
			response := apiRemoteResponse(200, strings.Repeat("x", 256<<10+1))
			if partial {
				response.Body = incompleteAPIBody{}
			}
			return response, nil
		})
		result, err := service.Create(context.Background(), user.ID, agyInput(parameters, "agy-partial-request-0001"), "web", nil)
		if err != nil || result.Submission.Status != "unknown" || result.Executions[0].ErrorBody != "" || result.Executions[0].ErrorBodyOmittedReason != "incomplete_or_oversized_response" {
			t.Fatalf("partial response classification wrong: %v %+v", err, result)
		}
	}
}

func TestAGYResultTransactionFailureLogsIdentifiersAndDoesNotResend(t *testing.T) {
	service, user, parameters := agyFixture(t)
	var output bytes.Buffer
	service.ErrorLogger = log.New(&output, "", 0)
	var sends atomic.Int32
	var writes atomic.Int32
	if err := service.Store.DB.Callback().Update().Before("gorm:update").Register("agy_fail_submission_save", func(db *gorm.DB) {
		if db.Statement.Table == "agy_submissions" {
			writes.Add(1)
			db.AddError(errors.New("database error with SQL agy-access-secret"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Store.DB.Callback().Update().Remove("agy_fail_submission_save") })
	service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
		sends.Add(1)
		return apiRemoteResponse(200, `{"id":987654,"alias":"agy-温州润晨-20261210"}`), nil
	})
	input := agyInput(parameters, "agy-persistence-request-0001")
	_, err := service.Create(context.Background(), user.ID, input, "web", nil)
	agyRequireCode(t, err, "AGY_RESULT_SAVE_FAILED")
	if sends.Load() != 1 || writes.Load() != 1 || !strings.Contains(output.String(), `"upstream_account_id":"987654"`) || !strings.Contains(output.String(), `"upstream_alias":"agy-xxxx-20261210"`) || !strings.Contains(output.String(), `"stage":"save_agy_submission"`) || strings.Contains(output.String(), "agy-access-secret") || strings.Contains(output.String(), "温州润晨") {
		t.Fatalf("wrong persistence retry/log behavior: sends=%d writes=%d logs=%s", sends.Load(), writes.Load(), output.String())
	}
	var record AGYSubmission
	var execution AGYProtocolExecution
	if err := service.Store.DB.First(&record).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.Store.DB.First(&execution).Error; err != nil {
		t.Fatal(err)
	}
	if record.Status != "running" || record.ActiveAccountKey == nil || execution.Status != "running" || execution.ResultJSON != "" {
		t.Fatal("result transaction did not roll back atomically")
	}
	result, err := service.Create(context.Background(), user.ID, input, "web", nil)
	if err != nil || result.Submission.Status != "running" || sends.Load() != 1 {
		t.Fatal("replayed a possibly successful submit after database error")
	}
}

func TestAGYConcurrentSameKeyReusesRunningSubmission(t *testing.T) {
	service, user, parameters := agyFixture(t)
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return apiRemoteResponse(200, `{"id":1,"alias":"agy-once"}`), nil
	})
	input := agyInput(parameters, "agy-concurrent-request-0001")
	completed := make(chan error, 1)
	go func() {
		_, err := service.Create(context.Background(), user.ID, input, "web", nil)
		completed <- err
	}()
	<-started
	second, err := service.Create(context.Background(), user.ID, input, "web", nil)
	close(release)
	if err != nil || second.Submission.Status != "running" {
		t.Fatalf("concurrent replay did not return running history: %v %+v", err, second)
	}
	if err := <-completed; err != nil || calls.Load() != 1 {
		t.Fatalf("concurrent replay repeated submit: calls=%d err=%v", calls.Load(), err)
	}
}

func TestAGYRecoveryHistoryScopeAndAPIScope(t *testing.T) {
	service, user, parameters := agyFixture(t)
	issued, err := service.Store.GenerateAPIToken(context.Background(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	tokenID, _ := ParseBusinessID(issued.Token.ID)
	if err := service.Store.DB.Model(&UserAPIToken{}).Where("id = ?", tokenID).Update("scope", ClaudeSubmitScope).Error; err != nil {
		t.Fatal(err)
	}
	var calls int
	service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
		calls++
		return apiRemoteResponse(200, `{"id":2,"alias":"agy-api"}`), nil
	})
	input := agyInput(parameters, "agy-api-scope-request-0001")
	_, err = service.Create(context.Background(), user.ID, input, "api", &tokenID)
	agyRequireCode(t, err, "INSUFFICIENT_SCOPE")
	if calls != 0 {
		t.Fatal("Claude-only API scope allowed AGY send")
	}
	if err := service.Store.DB.Model(&UserAPIToken{}).Where("id = ?", tokenID).Update("scope", AGYSubmitScope).Error; err != nil {
		t.Fatal(err)
	}
	result, err := service.Create(context.Background(), user.ID, input, "api", &tokenID)
	if err != nil || result.Submission.Source != "api" {
		t.Fatalf("AGY API scope rejected: %v", err)
	}
	id, _ := ParseBusinessID(result.Submission.ID)
	if _, err := service.Store.AGYSubmissionDetail(context.Background(), AGYSubmissionScope{}, id); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("empty scope exposed AGY history")
	}
	if _, err := service.Store.AGYSubmissionDetail(context.Background(), AGYSubmissionScope{OwnerIDs: []uint64{user.ID + 100}}, id); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("unrelated owner exposed AGY history")
	}
	for _, scope := range []AGYSubmissionScope{{OwnerIDs: []uint64{user.ID}}, {All: true}} {
		page, err := service.Store.ListAGYSubmissions(context.Background(), scope, AGYListInput{Page: 1, Search: "agy-account", Status: "accepted"})
		if err != nil || page.Total != 1 || len(page.Items) != 1 {
			t.Fatal("authorized scope could not see history")
		}
	}
	// Simulate a process exit after its durable intent, without another HTTP call.
	old := time.Now().UTC().Add(-3 * time.Minute)
	if err := service.Store.DB.Model(&AGYSubmission{}).Where("id = ?", id).Updates(map[string]any{"status": "running", "created_at": old}).Error; err != nil {
		t.Fatal(err)
	}
	if err := service.Store.DB.Model(&AGYProtocolExecution{}).Where("submission_id = ?", id).Update("status", "running").Error; err != nil {
		t.Fatal(err)
	}
	if err := service.Store.RecoverAGYExecutions(context.Background()); err != nil {
		t.Fatal(err)
	}
	var record AGYSubmission
	if err := service.Store.DB.First(&record, id).Error; err != nil || record.Status != "unknown" || record.ActiveAccountKey == nil || calls != 1 {
		t.Fatalf("recovery released uncertain lock or resent: %+v %v", record, err)
	}
}

func TestAGYUnknownAndRunningAccountLocksAreSharedAcrossUsers(t *testing.T) {
	service, first, parameters := agyFixture(t)
	second := User{Email: "agy-second@example.com", PasswordHash: "test-hash", Role: "member", Status: "active", EmailVerifiedAt: time.Now().UTC()}
	if err := service.Store.CreateUser(context.Background(), &second); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return nil, context.DeadlineExceeded
	})
	done := make(chan error, 1)
	go func() {
		_, err := service.Create(context.Background(), first.ID, agyInput(parameters, "agy-first-owner-request"), "web", nil)
		done <- err
	}()
	<-started
	_, err := service.Create(context.Background(), second.ID, agyInput(parameters, "agy-second-owner-request"), "web", nil)
	close(release)
	agyRequireCode(t, err, "ACCOUNT_ALREADY_SUBMITTED")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	_, err = service.Create(context.Background(), second.ID, agyInput(parameters, "agy-second-owner-request"), "web", nil)
	agyRequireCode(t, err, "AGY_RESULT_UNCONFIRMED")
	if calls.Load() != 1 || strings.Contains(err.Error(), first.Email) {
		t.Fatal("cross-user lock bypassed or another owner's identity leaked")
	}
	page, err := service.Store.ListAGYSubmissions(context.Background(), AGYSubmissionScope{OwnerIDs: []uint64{second.ID}}, AGYListInput{Page: 1})
	if err != nil || page.Total != 0 {
		t.Fatal("other owner's submission entered the second owner's history")
	}
}
