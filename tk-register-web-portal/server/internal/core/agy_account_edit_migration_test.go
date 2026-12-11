package core

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// Match the deployed proxy audit constraints, including the unique execution.
type agyProxyAuditV1 struct {
	ID                 uint64  `gorm:"primaryKey;index:idx_agy_proxy_history_lifetime,priority:3"`
	AccountID          uint64  `gorm:"not null;index:idx_agy_proxy_history_lifetime,priority:1"`
	SubmissionID       uint64  `gorm:"not null;index;index:idx_agy_proxy_history_lifetime,priority:2"`
	ExecutionID        uint64  `gorm:"not null;uniqueIndex:idx_agy_proxy_audit_execution"`
	OwnerID            uint64  `gorm:"not null;index"`
	ActorID            uint64  `gorm:"not null;index"`
	VendorID           uint64  `gorm:"not null;index"`
	IdentityKey        string  `gorm:"size:64;not null"`
	RequestID          string  `gorm:"size:64;not null;uniqueIndex:idx_agy_proxy_audit_request"`
	Source             string  `gorm:"size:16;not null"`
	CredentialSource   string  `gorm:"size:16;not null"`
	APITokenID         *uint64 `gorm:"index"`
	Operation          string  `gorm:"size:24;not null"`
	Status             string  `gorm:"size:24;not null"`
	RemoteID           string  `gorm:"size:32;not null"`
	ProxyURLCiphertext string  `gorm:"type:longtext;not null" json:"-"`
	CreatedAt          time.Time
	FinishedAt         time.Time `gorm:"not null"`
}

func (agyProxyAuditV1) TableName() string { return "agy_account_proxy_url_audits" }

func TestAGYAccountEditProxyMigrationPreservesDeployedCiphertext(t *testing.T) {
	s, owner, target, _, _ := agyAuthUpdateFixture(t)
	ctx := context.Background()
	var original AGYAccountProxyURLAudit
	if err := s.DB.First(&original).Error; err != nil {
		t.Fatal(err)
	}
	legacy := agyProxyAuditV1{ID: original.ID, AccountID: original.AccountID, SubmissionID: original.SubmissionID, ExecutionID: *original.ExecutionID,
		OwnerID: original.OwnerID, ActorID: original.ActorID, VendorID: original.VendorID, IdentityKey: original.IdentityKey, RequestID: original.RequestID,
		Source: original.Source, CredentialSource: original.CredentialSource, APITokenID: original.APITokenID, Operation: original.Operation, Status: original.Status,
		RemoteID: original.RemoteID, ProxyURLCiphertext: original.ProxyURLCiphertext, CreatedAt: original.CreatedAt, FinishedAt: *original.FinishedAt}
	key := "agy-proxy-url-history:" + accountDigest(idString(legacy.AccountID), idString(legacy.OwnerID), idString(legacy.VendorID), legacy.IdentityKey, idString(legacy.SubmissionID), idString(legacy.ExecutionID), legacy.RequestID, legacy.Operation, legacy.RemoteID)
	plain, err := s.decrypt(key, original.ProxyURLCiphertext)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Migrator().DropTable(&AGYAccountProxyURLAudit{}); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.AutoMigrate(&agyProxyAuditV1{}); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Create(&legacy).Error; err != nil {
		t.Fatal(err)
	}
	claude := agyAuditClaudeState(t, s)
	for i := 0; i < 2; i++ {
		if err := s.EnsureAGYSchema(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var migrated AGYAccountProxyURLAudit
	if err := s.DB.First(&migrated, original.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(original, migrated) {
		t.Fatal("proxy migration changed historical audit")
	}
	decoded, err := s.decrypt(agyProxyURLAuditEncryptionKey(migrated), migrated.ProxyURLCiphertext)
	if err != nil || decoded != plain {
		t.Fatal("proxy migration broke original AAD", err)
	}
	var columns []struct {
		Name    string
		NotNull bool `gorm:"column:notnull"`
	}
	if err := s.DB.Raw("PRAGMA table_info(agy_account_proxy_url_audits)").Scan(&columns).Error; err != nil {
		t.Fatal(err)
	}
	for _, column := range columns {
		if (column.Name == "execution_id" || column.Name == "finished_at") && column.NotNull {
			t.Fatal("nullable constraint not migrated", column.Name)
		}
	}
	for _, index := range []string{"idx_agy_proxy_audit_execution", "idx_agy_proxy_audit_request", "idx_agy_proxy_history_lifetime"} {
		if !s.DB.Migrator().HasIndex(&AGYAccountProxyURLAudit{}, index) {
			t.Fatal("audit index lost", index)
		}
	}
	for i := 0; i < 2; i++ {
		input := agyEditInput(agyEditForm(t, s, target))
		proxy := ""
		input.ProxyURL = &proxy
		op, err := s.BeginAGYAccountEdit(ctx, target, owner.ID, fmt.Sprintf("agy-edit-migrated-%d", i), input)
		if err != nil {
			t.Fatal("cannot append independent proxy edit after migration", err)
		}
		if _, err := s.FinishAGYAccountEdit(ctx, op, "updated", *target.RemoteID, "", time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.BackfillAGYSubmissionAudits(ctx, true); err != nil {
		t.Fatal("migration broke submit reconciliation", err)
	}
	if !reflect.DeepEqual(claude, agyAuditClaudeState(t, s)) {
		t.Fatal("proxy audit migration changed Claude")
	}
}

func TestAGYAccountEditRevisionTracksStandaloneAuthUpdates(t *testing.T) {
	s, owner, target, raw, _ := agyAuthUpdateFixture(t)
	ctx := context.Background()
	form := agyEditForm(t, s, target)
	child, err := s.BeginAGYAuthJSONUpdate(ctx, target, owner.ID, "agy-edit-independent-auth", "web", nil, nil, raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishAGYAuthJSONUpdate(ctx, child, "updated", *target.RemoteID, "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	newForm := agyEditForm(t, s, target)
	if form.Revision == newForm.Revision || !newForm.HasAuthJSON {
		t.Fatal("edit revision ignored latest credential audit")
	}
	input := agyEditInput(form)
	input.Remark = "stale metadata"
	_, err = s.BeginAGYAccountEdit(ctx, target, owner.ID, "agy-edit-after-independent-auth", input)
	agyRequireCode(t, err, "ACCOUNT_CHANGED")
}
