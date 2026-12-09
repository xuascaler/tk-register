package core

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

// AGYAccountProxyURLAudit is an immutable snapshot of the proxy submitted in an
// accepted AGY operation. Scalar references keep migration isolated from Claude.
// Direct connections also receive a snapshot, with an encrypted empty proxy URL.
type AGYAccountProxyURLAudit struct {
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

func (AGYAccountProxyURLAudit) TableName() string { return "agy_account_proxy_url_audits" }

// Separate AAD prevents substituting another account's proxy, another operation's
// snapshot, or an Auth JSON audit ciphertext for this payload.
func agyProxyURLAuditEncryptionKey(audit AGYAccountProxyURLAudit) string {
	return "agy-proxy-url-history:" + accountDigest(idString(audit.AccountID),
		idString(audit.OwnerID), idString(audit.VendorID), audit.IdentityKey,
		idString(audit.SubmissionID), idString(audit.ExecutionID), audit.RequestID,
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
		AccountID: account.ID, SubmissionID: submission.ID, ExecutionID: execution.ID,
		OwnerID: submission.UserID, ActorID: submission.UserID, VendorID: submission.VendorID,
		IdentityKey: account.IdentityKey, RequestID: execution.RequestID,
		Source: submission.Source, CredentialSource: submission.CredentialSource, APITokenID: submission.APITokenID,
		Operation: "submit", Status: "accepted", RemoteID: *submission.RemoteID,
		CreatedAt: at.UTC(), FinishedAt: at.UTC(),
	}
	audit.ProxyURLCiphertext, err = s.encrypt(agyProxyURLAuditEncryptionKey(audit), raw)
	if err != nil {
		return err
	}
	// A duplicate execution/request must never overwrite an earlier snapshot.
	return tx.Create(&audit).Error
}
