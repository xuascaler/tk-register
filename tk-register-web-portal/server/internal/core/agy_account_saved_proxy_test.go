package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func agySavedProxyAudit(t *testing.T, s *Store, target AGYSyncedAccount, raw, status string, at time.Time) AGYAccountProxyURLAudit {
	t.Helper()
	audit := AGYAccountProxyURLAudit{AccountID: target.ID, SubmissionID: *target.CurrentSubmissionID, OwnerID: target.UserID, ActorID: target.UserID,
		VendorID: target.VendorID, IdentityKey: target.IdentityKey, RequestID: fmt.Sprintf("proxy-read-%d-%s", at.UnixNano(), status),
		Source: "web", CredentialSource: "json", Operation: "update", Status: status, RemoteID: *target.RemoteID, CreatedAt: at, FinishedAt: &at}
	var err error
	audit.ProxyURLCiphertext, err = s.encrypt(agyProxyURLAuditEncryptionKey(audit), raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Create(&audit).Error; err != nil {
		t.Fatal(err)
	}
	return audit
}

func TestAGYSavedProxyUsesLatestConfirmedValueAndExplicitDirect(t *testing.T) {
	s, _, target, _, auth := agyAuthUpdateFixture(t)
	ctx, now := context.Background(), time.Now().UTC()
	// Broken old credentials must not stop proxy retrieval for credential repair.
	if err := s.DB.Model(&auth).Update("auth_json_ciphertext", "broken").Error; err != nil {
		t.Fatal(err)
	}
	proxy := "http://user:private-password@proxy.example:8080"
	encoded, _ := json.Marshal(map[string]string{"proxy_url": proxy})
	agySavedProxyAudit(t, s, target, string(encoded), "updated", now)
	for i, status := range []string{"failed", "rejected", "unknown", "pending"} {
		agySavedProxyAudit(t, s, target, `{"proxy_url":"http://wrong.example:8080"}`, status, now.Add(time.Duration(i+1)*time.Second))
	}
	got, err := s.AGYAccountSavedProxy(ctx, target)
	if err != nil || got != proxy {
		t.Fatal("did not choose the last confirmed proxy independently of Auth JSON", err)
	}
	// A successful clear is authoritative even if the original submission used a proxy.
	agySavedProxyAudit(t, s, target, `{"proxy_url":""}`, "updated", now.Add(10*time.Second))
	got, err = s.AGYAccountSavedProxy(ctx, target)
	if err != nil || got != "" {
		t.Fatal("explicit direct connection fell back to stale proxy", err)
	}
	// Completion time, not insertion order, determines current proxy.
	agySavedProxyAudit(t, s, target, string(encoded), "updated", now.Add(-time.Second))
	got, err = s.AGYAccountSavedProxy(ctx, target)
	if err != nil || got != "" {
		t.Fatal("late insertion of an old success restored an old proxy", err)
	}
}

func TestAGYSavedProxyLegacyFallbackDoesNotRequireAuthOrNewSubmissionFields(t *testing.T) {
	s, _, target, _, _ := agyAuthUpdateFixture(t)
	ctx := context.Background()
	if err := s.DB.Where("account_id = ?", target.ID).Delete(&AGYAccountProxyURLAudit{}).Error; err != nil {
		t.Fatal(err)
	}
	var submission AGYSubmission
	if err := s.DB.First(&submission, *target.CurrentSubmissionID).Error; err != nil {
		t.Fatal(err)
	}
	for _, proxy := range []string{"http://legacy:password@proxy.example:8080", ""} {
		// A legacy secret need not contain valid credentials/register_time to read its proxy.
		plain, _ := json.Marshal(map[string]any{"proxy_url": proxy, "auth_json": "broken legacy auth"})
		cipher, err := s.encrypt(agySubmissionSecretKey(submission.UserID, submission.ClientRequestKey), string(plain))
		if err != nil {
			t.Fatal(err)
		}
		if err = s.DB.Model(&submission).Update("secret_parameters_ciphertext", cipher).Error; err != nil {
			t.Fatal(err)
		}
		got, err := s.AGYAccountSavedProxy(ctx, target)
		if err != nil || got != proxy {
			t.Fatal("legacy proxy fallback failed", err)
		}
	}
}

func TestAGYSavedProxyRejectsCorruptLatestSuccessWithoutFallback(t *testing.T) {
	for _, mode := range []string{"ciphertext", "null", "wrong-key", "extra-field", "invalid-url"} {
		t.Run(mode, func(t *testing.T) {
			s, _, target, _, _ := agyAuthUpdateFixture(t)
			raw := `{"proxy_url":"http://private:password@proxy.example:8080"}`
			switch mode {
			case "null":
				raw = `{"proxy_url":null}`
			case "wrong-key":
				raw = `{"wrong":""}`
			case "extra-field":
				raw = `{"proxy_url":"","other":"private"}`
			case "invalid-url":
				raw = `{"proxy_url":"private:broken"}`
			}
			audit := agySavedProxyAudit(t, s, target, raw, "updated", time.Now().UTC().Add(time.Second))
			if mode == "ciphertext" {
				if err := s.DB.Model(&audit).Update("proxy_url_ciphertext", "broken-private-ciphertext").Error; err != nil {
					t.Fatal(err)
				}
			}
			got, err := s.AGYAccountSavedProxy(context.Background(), target)
			if err == nil || got != "" || strings.Contains(err.Error(), "private") {
				t.Fatal("invalid latest success leaked or fell back to submission", err)
			}
		})
	}
}

func TestAGYSavedProxyRejectsChangedBindingAndIgnoresOtherScope(t *testing.T) {
	s, _, target, _, _ := agyAuthUpdateFixture(t)
	ctx := context.Background()
	want, err := s.AGYAccountSavedProxy(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	for i, field := range []string{"owner_id", "vendor_id", "submission_id", "identity_key", "remote_id"} {
		audit := agySavedProxyAudit(t, s, target, `{"proxy_url":"http://wrong.example:8080"}`, "updated", time.Now().UTC().Add(time.Duration(i+1)*time.Second))
		var value any = uint64(999999)
		if field == "identity_key" || field == "remote_id" {
			value = "999999"
		}
		if err := s.DB.Model(&audit).Update(field, value).Error; err != nil {
			t.Fatal(err)
		}
		got, err := s.AGYAccountSavedProxy(ctx, target)
		if err != nil || got != want {
			t.Fatal("foreign audit was selected", field, err)
		}
	}
	stale := target
	stale.UserID++
	if _, err := s.AGYAccountSavedProxy(ctx, stale); err == nil {
		t.Fatal("wrong owner target accepted")
	}
	if err := s.DB.Model(&target).Update("remote_id", "860099").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.AGYAccountSavedProxy(ctx, target); err == nil {
		t.Fatal("stale binding exposed current proxy")
	}
}
