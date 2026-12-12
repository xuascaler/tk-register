package main

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"goapi-tk-register/server/internal/core"
	"gorm.io/gorm"
)

func TestAGYAuthJSONSyncJobFailureReturnsUnconfirmedAndRollsBack(t *testing.T) {
	for _, method := range []string{"api", "rt", "oauth"} {
		t.Run(method, func(t *testing.T) {
			a, owner, cookie, csrf, target, collector := setupAGYAccountSync(t)
			editor := &fakeAGYAuthEditor{}
			a.agyAccountAuthEditor = editor
			var flowID string
			var send func() *httptest.ResponseRecorder
			switch method {
			case "api":
				token := lookupToken(t, a, owner.ID)
				send = func() *httptest.ResponseRecorder {
					return apiRequest(t, a, "POST", agyAccountAuthJSONAPIPath, token.PlaintextToken, "application/json", agyAuthAPIBody(t, owner.Email, target.Account, false))
				}
			case "rt":
				rt := &fakeAGYAuthJSONRT{email: target.Account}
				a.agyAuthJSONRTClient = func(string) (agyAuthJSONRTClient, error) { return rt, nil }
				send = func() *httptest.ResponseRecorder {
					return request(t, a, "POST", agyAuthFlowPath(target.ID, "/rt", false), map[string]any{"refresh_token": "private-input-rt", "proxy_mode": "direct"}, cookie, csrf)
				}
			case "oauth":
				a.agyOAuthClient = func(string) (agyOAuthClient, error) { return &fakeAGYOAuth{}, nil }
				var callback string
				flowID, callback = startAGYAuthFlowTest(t, a, target, cookie, csrf, false)
				exchangeAGYAuthFlowTest(t, a, target, cookie, csrf, false, flowID, callback)
				send = func() *httptest.ResponseRecorder {
					return request(t, a, "POST", agyAuthFlowPath(target.ID, "", false), map[string]any{"flow_id": flowID}, cookie, csrf)
				}
			}
			// Fail the job insert after the upstream accepts, exercising the same
			// transaction that confirms the encrypted audit and update timestamp.
			callbackName := "test:agy_auth_job_insert_failure"
			if err := a.store.DB.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
				if tx.Statement.Table == "agy_account_post_submit_sync_jobs" {
					tx.AddError(errors.New("synthetic local job insert failure"))
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { a.store.DB.Callback().Create().Remove(callbackName) })
			w := send()
			requireStatus(t, w, 503)
			if !strings.Contains(w.Body.String(), "AUTH_JSON_UPDATE_UNCONFIRMED") || strings.Contains(w.Body.String(), `"updated":true`) || strings.Contains(w.Body.String(), "private-input-rt") || editor.writes != 1 || collector.targetCalls != 0 {
				t.Fatal("local completion failure was reported as success or replayed", w.Body.String())
			}
			rows := agyUpdateAudits(t, a)
			if len(rows) != 1 || rows[0].Status != "pending" || rows[0].FinishedAt != nil || rows[0].RefreshStatus != "" {
				t.Fatal("failed audit/job transaction did not roll back")
			}
			var saved core.AGYSyncedAccount
			if err := a.store.DB.First(&saved, target.ID).Error; err != nil || saved.AuthJSONUpdatedAt != nil {
				t.Fatal("failed local transaction changed the successful update timestamp", err)
			}
			var jobs int64
			if err := a.store.DB.Model(&core.AGYAccountPostSubmitSyncJob{}).Where("auth_json_audit_id = ?", rows[0].ID).Count(&jobs).Error; err != nil || jobs != 0 {
				t.Fatal("failed job insert left a task", err)
			}
			if flowID != "" {
				flow, _, err := a.loadAGYFlow(context.Background(), owner, flowID)
				if err != nil || flow.Status != "unknown" || flow.AuthJSON != nil {
					t.Fatal("unconfirmed local completion left a reusable OAuth flow", err)
				}
				requireStatus(t, send(), 409)
				if editor.writes != 1 {
					t.Fatal("unknown OAuth update was replayed")
				}
			}
		})
	}
}
