package core

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// AGYAccountProxyURLAudit keeps immutable proxy snapshots and operation outcomes.
// Submit snapshots are appended only on acceptance; edits append before dispatch.
// Direct connections also receive a snapshot, with an encrypted empty proxy URL.
type AGYAccountProxyURLAudit struct {
	ID                 uint64  `gorm:"primaryKey;index:idx_agy_proxy_history_lifetime,priority:3"`
	AccountID          uint64  `gorm:"not null;index:idx_agy_proxy_history_lifetime,priority:1"`
	SubmissionID       uint64  `gorm:"not null;index;index:idx_agy_proxy_history_lifetime,priority:2"`
	ExecutionID        *uint64 `gorm:"uniqueIndex:idx_agy_proxy_audit_execution"`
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
	ErrorCode          string  `gorm:"size:80;not null;default:''"`
	RemoteID           string  `gorm:"size:32;not null"`
	ProxyURLCiphertext string  `gorm:"type:longtext;not null" json:"-"`
	CreatedAt          time.Time
	FinishedAt         *time.Time
}

func (AGYAccountProxyURLAudit) TableName() string { return "agy_account_proxy_url_audits" }

func agyProxyAuditExecutionID(audit AGYAccountProxyURLAudit) uint64 {
	if audit.ExecutionID == nil {
		return 0
	}
	return *audit.ExecutionID
}

// Relax only the two AGY columns required for independent update operations.
// Existing submit values and their encryption AAD remain unchanged.
func (s *Store) migrateAGYProxyURLUpdateAudit(ctx context.Context) error {
	db := s.DB.WithContext(ctx)
	if !db.Migrator().HasTable(&AGYAccountProxyURLAudit{}) {
		return nil
	}
	columns := []string{}
	if db.Dialector.Name() == "sqlite" {
		var info []struct {
			Name    string
			NotNull bool `gorm:"column:notnull"`
		}
		if err := db.Raw("PRAGMA table_info(agy_account_proxy_url_audits)").Scan(&info).Error; err != nil {
			return err
		}
		for _, column := range info {
			if (column.Name == "execution_id" || column.Name == "finished_at") && column.NotNull {
				columns = append(columns, column.Name)
			}
		}
	} else {
		info, err := db.Migrator().ColumnTypes(&AGYAccountProxyURLAudit{})
		if err != nil {
			return err
		}
		for _, column := range info {
			if column.Name() != "execution_id" && column.Name() != "finished_at" {
				continue
			}
			if nullable, known := column.Nullable(); known && !nullable {
				columns = append(columns, column.Name())
			}
		}
	}
	for _, column := range columns {
		if err := db.Migrator().AlterColumn(&AGYAccountProxyURLAudit{}, column); err != nil {
			return err
		}
	}
	return nil
}

// Separate AAD prevents substituting another account's proxy, another operation's
// snapshot, or an Auth JSON audit ciphertext for this payload.
func agyProxyURLAuditEncryptionKey(audit AGYAccountProxyURLAudit) string {
	return "agy-proxy-url-history:" + accountDigest(idString(audit.AccountID),
		idString(audit.OwnerID), idString(audit.VendorID), audit.IdentityKey,
		idString(audit.SubmissionID), idString(agyProxyAuditExecutionID(audit)), audit.RequestID,
		audit.Operation, audit.RemoteID)
}

func (s *Store) recordAGYSubmissionProxyURLAuditTx(tx *gorm.DB, submission AGYSubmission, execution AGYProtocolExecution, account AGYSyncedAccount, proxyURL string, at time.Time) error {
	if submission.Status != "accepted" || submission.RemoteID == nil || *submission.RemoteID == "" ||
		account.ID == 0 || account.IdentityKey == "" || account.UserID != submission.UserID || account.VendorID != submission.VendorID ||
		NormalizeEmail(account.Account) != NormalizeEmail(submission.Account) ||
		account.CurrentSubmissionID == nil || *account.CurrentSubmissionID != submission.ID ||
		account.RemoteID == nil || *account.RemoteID != *submission.RemoteID ||
		execution.ID == 0 || execution.SubmissionID != submission.ID || execution.RequestID == "" {
		return errors.New("AGY proxy audit does not match the accepted submission")
	}
	if len(proxyURL) > 4096 || (proxyURL != "" && !validAGYProxyURL(proxyURL)) {
		return errors.New("AGY proxy audit requires a valid proxy URL or a direct connection")
	}
	// Preserve the exact normalized top-level value sent upstream. Wrapping even
	// an empty URL ensures direct connections have authenticated ciphertext too.
	raw, err := jsonText(map[string]any{"proxy_url": proxyURL})
	if err != nil {
		return err
	}
	audit := AGYAccountProxyURLAudit{
		AccountID: account.ID, SubmissionID: submission.ID, ExecutionID: &execution.ID,
		OwnerID: submission.UserID, ActorID: submission.UserID, VendorID: submission.VendorID,
		IdentityKey: account.IdentityKey, RequestID: execution.RequestID,
		Source: submission.Source, CredentialSource: submission.CredentialSource, APITokenID: submission.APITokenID,
		Operation: "submit", Status: "accepted", RemoteID: *submission.RemoteID,
		CreatedAt: at.UTC(), FinishedAt: agyAuditTime(at.UTC()),
	}
	audit.ProxyURLCiphertext, err = s.encrypt(agyProxyURLAuditEncryptionKey(audit), raw)
	if err != nil {
		return err
	}
	// A duplicate execution/request must never overwrite an earlier snapshot.
	return tx.Create(&audit).Error
}
