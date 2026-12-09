package core

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

// AGYAccountAuthJSONAudit keeps immutable credential snapshots and mutable
// operation outcomes. Scalar references keep schema migration isolated from Claude.
// Submit records are created only after upstream acceptance, in the same local
// transaction as the submission result, account projection and initial sync job.
type AGYAccountAuthJSONAudit struct {
	ID                 uint64  `gorm:"primaryKey;index:idx_agy_auth_history_lifetime,priority:3"`
	AccountID          uint64  `gorm:"not null;index:idx_agy_auth_history_lifetime,priority:1"`
	SubmissionID       uint64  `gorm:"not null;index;index:idx_agy_auth_history_lifetime,priority:2"`
	ExecutionID        *uint64 `gorm:"uniqueIndex:idx_agy_auth_audit_execution"`
	OwnerID            uint64  `gorm:"not null;index"`
	ActorID            uint64  `gorm:"not null;index"`
	VendorID           uint64  `gorm:"not null;index"`
	IdentityKey        string  `gorm:"size:64;not null"`
	RequestID          string  `gorm:"size:64;not null;uniqueIndex:idx_agy_auth_audit_request"`
	Source             string  `gorm:"size:16;not null"`
	CredentialSource   string  `gorm:"size:16;not null"`
	APITokenID         *uint64 `gorm:"index"`
	APITokenRevision   *uint64
	SupplierRecordID   string `gorm:"size:32;not null;default:''"`
	ErrorCode          string `gorm:"size:80;not null;default:''"`
	RefreshStatus      string `gorm:"size:24;not null;default:''"`
	Operation          string `gorm:"size:24;not null"`
	Status             string `gorm:"size:24;not null"`
	RemoteID           string `gorm:"size:32;not null"`
	AuthJSONCiphertext string `gorm:"type:longtext;not null" json:"-"`
	CreatedAt          time.Time
	FinishedAt         *time.Time
}

func (AGYAccountAuthJSONAudit) TableName() string { return "agy_account_auth_json_audits" }

// Submit rows retain their original execution ID; update rows use zero in AAD.
func agyAuditExecutionID(audit AGYAccountAuthJSONAudit) uint64 {
	if audit.ExecutionID == nil {
		return 0
	}
	return *audit.ExecutionID
}

// The original submit AAD is preserved when ExecutionID becomes nullable.
// Each update remains bound to its owner, account and unique request.
func agyAuthJSONAuditEncryptionKey(audit AGYAccountAuthJSONAudit) string {
	return "agy-auth-json-history:" + accountDigest(idString(audit.AccountID),
		idString(audit.OwnerID), idString(audit.VendorID), audit.IdentityKey,
		idString(audit.SubmissionID), idString(agyAuditExecutionID(audit)), audit.RequestID,
		audit.Operation, audit.RemoteID)
}

func (s *Store) recordAGYSubmissionAuthJSONAuditTx(tx *gorm.DB, submission AGYSubmission, execution AGYProtocolExecution, account AGYSyncedAccount, authJSON any, at time.Time) error {
	if submission.Status != "accepted" || submission.RemoteID == nil || *submission.RemoteID == "" ||
		account.ID == 0 || account.IdentityKey == "" || account.UserID != submission.UserID || account.VendorID != submission.VendorID ||
		NormalizeEmail(account.Account) != NormalizeEmail(submission.Account) ||
		account.CurrentSubmissionID == nil || *account.CurrentSubmissionID != submission.ID ||
		account.RemoteID == nil || *account.RemoteID != *submission.RemoteID ||
		execution.ID == 0 || execution.SubmissionID != submission.ID || execution.RequestID == "" {
		return errors.New("AGY credential audit does not match the accepted submission")
	}
	// Create receives the normalized object that was sent upstream. Preserve all
	// extension fields and json.Number values; the original submission stays intact.
	if document, ok := authJSON.(map[string]any); !ok || document == nil {
		return errors.New("AGY credential audit requires a complete Auth JSON object")
	}
	raw, err := jsonText(authJSON)
	if err != nil {
		return err
	}
	audit := AGYAccountAuthJSONAudit{
		AccountID: account.ID, SubmissionID: submission.ID, ExecutionID: &execution.ID,
		OwnerID: submission.UserID, ActorID: submission.UserID, VendorID: submission.VendorID,
		IdentityKey: account.IdentityKey, RequestID: execution.RequestID,
		Source: submission.Source, CredentialSource: submission.CredentialSource, APITokenID: submission.APITokenID,
		Operation: "submit", Status: "accepted", RemoteID: *submission.RemoteID,
		CreatedAt: at.UTC(), FinishedAt: agyAuditTime(at.UTC()),
	}
	audit.AuthJSONCiphertext, err = s.encrypt(agyAuthJSONAuditEncryptionKey(audit), raw)
	if err != nil {
		return err
	}
	// Execution and request IDs are unique. A conflict must roll back the result,
	// never overwrite an existing snapshot or silently accept inconsistent history.
	return tx.Create(&audit).Error
}
