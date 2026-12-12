package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func agyAuditTime(value time.Time) *time.Time { return &value }

// GORM does not relax an existing NOT NULL column automatically. Run before
// AutoMigrate so SQLite's table rebuild is followed by index recreation; MySQL
// modifies only these two AGY audit columns and preserves existing ciphertext.
func (s *Store) migrateAGYAuthJSONUpdateAudit(ctx context.Context) error {
	db := s.DB.WithContext(ctx)
	if !db.Migrator().HasTable(&AGYAccountAuthJSONAudit{}) {
		return nil
	}
	columns := []string{}
	if db.Dialector.Name() == "sqlite" {
		// This SQLite driver's ColumnTypes reports implicit NULL as non-nullable.
		// PRAGMA exposes the actual constraint and avoids rebuilding on every boot.
		var info []struct {
			Name    string
			NotNull bool `gorm:"column:notnull"`
		}
		if err := db.Raw("PRAGMA table_info(agy_account_auth_json_audits)").Scan(&info).Error; err != nil {
			return err
		}
		for _, column := range info {
			if (column.Name == "execution_id" || column.Name == "finished_at") && column.NotNull {
				columns = append(columns, column.Name)
			}
		}
	} else {
		info, err := db.Migrator().ColumnTypes(&AGYAccountAuthJSONAudit{})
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
		if err := db.Migrator().AlterColumn(&AGYAccountAuthJSONAudit{}, column); err != nil {
			return err
		}
	}
	return nil
}

// ValidateAGYAccountAuthJSON preserves the complete AGY document while preventing
// an update from replacing one account's credentials with another account's.
func ValidateAGYAccountAuthJSON(input any, account string) (map[string]any, error) {
	auth, err := ValidateAGYAuthJSON(input)
	if err != nil {
		return nil, err
	}
	if NormalizeEmail(auth["id_token_email"].(string)) != NormalizeEmail(account) {
		return nil, vendorError(400, "AUTH_JSON_EMAIL_MISMATCH", "The Auth JSON email must match the account being updated.")
	}
	return auth, nil
}

func sameAGYCredentialTarget(current, target AGYSyncedAccount) bool {
	return current.ID == target.ID && current.UserID == target.UserID && current.VendorID == target.VendorID &&
		current.IdentityKey != "" && current.IdentityKey == target.IdentityKey &&
		NormalizeEmail(current.Account) == NormalizeEmail(target.Account) && current.Plan == target.Plan &&
		current.CurrentSubmissionID != nil && target.CurrentSubmissionID != nil && *current.CurrentSubmissionID == *target.CurrentSubmissionID &&
		current.RemoteID != nil && target.RemoteID != nil && *current.RemoteID == *target.RemoteID && validSupplierRecordID(*current.RemoteID) &&
		(current.SupplierRecordID == nil || *current.SupplierRecordID == "" || *current.SupplierRecordID == *current.RemoteID)
}

func checkAGYCredentialSubmission(tx *gorm.DB, account AGYSyncedAccount) error {
	if !sameAGYCredentialTarget(account, account) || !strings.HasPrefix(account.Plan, "agy/") {
		return ErrAccountIdentityChanged
	}
	var count int64
	if err := tx.Model(&AGYSubmission{}).Where("id = ? AND user_id = ? AND vendor_id = ? AND status = ? AND remote_id = ? AND LOWER(TRIM(account)) = ?",
		*account.CurrentSubmissionID, account.UserID, account.VendorID, "accepted", *account.RemoteID, NormalizeEmail(account.Account)).Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return ErrAccountIdentityChanged
	}
	if err := tx.Model(&User{}).Where("id = ? AND status = ?", account.UserID, "active").Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return ErrInvalidAPIToken
	}
	if err := tx.Model(&Vendor{}).Where("id = ? AND code = ? AND base_url = ? AND enabled = ?", account.VendorID, "tk-register-0", VendorOrigin, true).Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return ErrAccountIdentityChanged
	}
	return nil
}

// AGYAccountAuthJSONTarget only finds the token owner's accepted local account.
// It never inherits administrator/member visibility or materializes submissions.
func (s *Store) AGYAccountAuthJSONTarget(ctx context.Context, userID uint64, vendorCode, account string) (AGYSyncedAccount, error) {
	var target AGYSyncedAccount
	if userID == 0 || !utf8.ValidString(account) || !agyEmail(NormalizeEmail(account)) || vendorCode != "tk-register-0" {
		return target, ErrNotFound
	}
	db := s.DB.WithContext(ctx)
	var vendor Vendor
	if err := db.Where("code = ?", vendorCode).First(&vendor).Error; err != nil {
		return target, err
	}
	key := accountDigest(idString(userID), idString(vendor.ID), NormalizeEmail(account))
	if err := db.Where("account_key = ? AND user_id = ? AND vendor_id = ?", key, userID, vendor.ID).First(&target).Error; err != nil {
		return target, err
	}
	if target.CurrentSubmissionID == nil {
		return target, vendorError(409, "ACCOUNT_NOT_ACCEPTED", "Only an accepted AGY account can update its Auth JSON.")
	}
	if !strings.HasPrefix(target.Plan, "agy/") || !vendor.Enabled || vendor.BaseURL != VendorOrigin {
		return target, vendorError(409, "AUTH_JSON_UNSUPPORTED", "Auth JSON updates are unavailable for this account.")
	}
	if err := checkAGYCredentialSubmission(db, target); err != nil {
		return target, err
	}
	return target, checkAGYAuthJSONOwnership(db, target)
}

// AGYWebAuthJSONTarget authorizes only the owner or an explicit administrator
// route. Hierarchy visibility never grants credential mutation rights.
func (s *Store) AGYWebAuthJSONTarget(ctx context.Context, actorID, accountID uint64, admin bool) (AGYSyncedAccount, error) {
	var target AGYSyncedAccount
	db := s.DB.WithContext(ctx)
	var actor User
	if err := db.First(&actor, actorID).Error; err != nil {
		return target, err
	}
	if actor.Status != "active" {
		return target, vendorError(401, "UNAUTHENTICATED", "Please sign in again.")
	}
	if admin && actor.Role != "admin" {
		return target, vendorError(403, "FORBIDDEN", "Administrator access is required.")
	}
	query := db.Where("id = ?", accountID)
	if !admin {
		query = query.Where("user_id = ?", actorID)
	}
	if err := query.First(&target).Error; err != nil {
		return target, err
	}
	if target.CurrentSubmissionID == nil {
		return target, vendorError(409, "ACCOUNT_NOT_ACCEPTED", "Only an accepted AGY account can update its Auth JSON.")
	}
	if err := checkAGYCredentialSubmission(db, target); err != nil {
		return target, err
	}
	return target, checkAGYAuthJSONOwnership(db, target)
}

func checkAGYAuthJSONOwnership(tx *gorm.DB, target AGYSyncedAccount) error {
	if target.RemoteID == nil {
		return ErrAccountIdentityChanged
	}
	var count int64
	if err := tx.Model(&AGYSubmission{}).Where("vendor_id = ? AND user_id <> ? AND status = ? AND remote_id IS NOT NULL AND remote_id <> ? AND (LOWER(TRIM(account)) = ? OR remote_id = ?)",
		target.VendorID, target.UserID, "accepted", "", NormalizeEmail(target.Account), *target.RemoteID).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return ErrAccountOwnershipConflict
	}
	if err := tx.Model(&AGYSyncedAccount{}).Where("vendor_id = ? AND user_id <> ? AND current_submission_id IS NOT NULL AND (remote_id = ? OR supplier_record_id = ?)",
		target.VendorID, target.UserID, *target.RemoteID, *target.RemoteID).Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return ErrAccountOwnershipConflict
	}
	return nil
}

func (s *Store) CheckAGYAuthJSONOwnership(ctx context.Context, target AGYSyncedAccount) error {
	db := s.DB.WithContext(ctx)
	var current AGYSyncedAccount
	if err := db.First(&current, target.ID).Error; err != nil {
		return err
	}
	if !sameAGYCredentialTarget(current, target) {
		return ErrAccountIdentityChanged
	}
	if err := checkAGYCredentialSubmission(db, current); err != nil {
		return err
	}
	return checkAGYAuthJSONOwnership(db, current)
}

func checkAGYAuthJSONToken(tx *gorm.DB, audit AGYAccountAuthJSONAudit) error {
	if audit.Source == "web" {
		var actor User
		if err := tx.First(&actor, audit.ActorID).Error; err != nil {
			return err
		}
		if actor.Status != "active" {
			return vendorError(401, "UNAUTHENTICATED", "Please sign in again.")
		}
		if audit.ActorID != audit.OwnerID && actor.Role != "admin" {
			return vendorError(403, "FORBIDDEN", "Administrator access is required.")
		}
		return nil
	}
	if audit.Source != "api" || audit.APITokenID == nil || audit.APITokenRevision == nil || audit.ActorID != audit.OwnerID {
		return ErrInvalidAPIToken
	}
	var token UserAPIToken
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND user_id = ? AND revision = ?", *audit.APITokenID, audit.ActorID, *audit.APITokenRevision).First(&token).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrInvalidAPIToken
		}
		return err
	}
	if token.RevokedAt != nil || token.ExpiresAt != nil && !token.ExpiresAt.After(time.Now().UTC()) {
		return ErrInvalidAPIToken
	}
	if !apiTokenHasScope(token.Scope, AGYAuthJSONUpdateScope) {
		return ErrAPITokenScope
	}
	return nil
}

// BeginAGYAuthJSONUpdate appends an encrypted credential snapshot before dispatch.
// Update rows have no submit execution ID; each request has its own unique ID.
func (s *Store) BeginAGYAuthJSONUpdate(ctx context.Context, target AGYSyncedAccount, actor uint64, requestID, source string, tokenID, revision *uint64, raw json.RawMessage, credentialSources ...string) (AGYAccountAuthJSONAudit, error) {
	var audit AGYAccountAuthJSONAudit
	credentialSource := "json"
	if len(credentialSources) > 1 {
		return audit, validationErrorf("invalid AGY auth update attribution")
	}
	if len(credentialSources) == 1 {
		credentialSource = credentialSources[0]
	}
	if !enumValue(credentialSource, "json", "oauth", "refresh_token") || source == "api" && credentialSource != "json" {
		return audit, validationErrorf("invalid AGY auth update attribution")
	}
	if actor == 0 || (source == "api" && actor != target.UserID) || requestID == "" || len(requestID) > 64 ||
		(source != "web" && source != "api") || (source == "web" && (tokenID != nil || revision != nil)) ||
		(source == "api" && (tokenID == nil || revision == nil || *tokenID == 0 || *revision == 0)) {
		return audit, validationErrorf("invalid AGY auth update attribution")
	}
	normalized, err := ValidateAGYAccountAuthJSON(string(raw), target.Account)
	if err != nil {
		return audit, err
	}
	plaintext, err := jsonText(normalized)
	if err != nil {
		return audit, err
	}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current AGYSyncedAccount
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, target.ID).Error; err != nil {
			return err
		}
		if !sameAGYCredentialTarget(current, target) {
			return ErrAccountIdentityChanged
		}
		if err := checkAGYCredentialSubmission(tx, current); err != nil {
			return err
		}
		if err := checkAGYAuthJSONOwnership(tx, current); err != nil {
			return err
		}
		audit = AGYAccountAuthJSONAudit{AccountID: current.ID, SubmissionID: *current.CurrentSubmissionID, OwnerID: current.UserID,
			ActorID: actor, VendorID: current.VendorID, IdentityKey: current.IdentityKey, RequestID: requestID,
			Source: source, CredentialSource: credentialSource, APITokenID: tokenID, APITokenRevision: revision,
			Operation: "update", Status: "pending", RemoteID: *current.RemoteID, CreatedAt: time.Now().UTC()}
		if err := checkAGYAuthJSONToken(tx, audit); err != nil {
			return err
		}
		audit.AuthJSONCiphertext, err = s.encrypt(agyAuthJSONAuditEncryptionKey(audit), plaintext)
		if err != nil {
			return err
		}
		return tx.Create(&audit).Error
	})
	return audit, err
}

// CheckAGYAuthJSONUpdate runs from the supplier's BeforeUpdate hook after a fresh
// website read. The parent operation holds AGY's operation and collection leases.
func (s *Store) CheckAGYAuthJSONUpdate(ctx context.Context, target AGYSyncedAccount, auditID uint64, recordID string) error {
	if !validSupplierRecordID(recordID) || target.RemoteID == nil || recordID != *target.RemoteID {
		return ErrAccountIdentityChanged
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current AGYSyncedAccount
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, target.ID).Error; err != nil {
			return err
		}
		if !sameAGYCredentialTarget(current, target) {
			return ErrAccountIdentityChanged
		}
		if err := checkAGYCredentialSubmission(tx, current); err != nil {
			return err
		}
		if err := checkAGYAuthJSONOwnership(tx, current); err != nil {
			return err
		}
		var audit AGYAccountAuthJSONAudit
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("account_id = ? AND identity_key = ? AND submission_id = ? AND operation = ?", current.ID, current.IdentityKey, *current.CurrentSubmissionID, "update").Order("id DESC").First(&audit).Error; err != nil {
			return err
		}
		if audit.ID != auditID || audit.Status != "pending" || audit.AuthJSONCiphertext == "" || audit.OwnerID != current.UserID || audit.VendorID != current.VendorID || audit.RemoteID != recordID {
			return ErrAccountIdentityChanged
		}
		return checkAGYAuthJSONToken(tx, audit)
	})
}

// FinishAGYAuthJSONUpdate preserves the dispatched operation's outcome even when
// the local binding changed. Only a current, newest successful update may stamp
// account metadata and enqueue observations. The audit and job commit together;
// snapshots, submissions and proxy audits stay intact.
func (s *Store) FinishAGYAuthJSONUpdate(ctx context.Context, audit AGYAccountAuthJSONAudit, status, recordID, code string, at time.Time) (bool, error) {
	if !enumValue(status, "updated", "rejected", "unknown", "failed") || at.IsZero() || len(code) > 80 || strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-") != "" ||
		((recordID != "" || status == "updated") && !validSupplierRecordID(recordID)) {
		return false, validationErrorf("invalid AGY auth update outcome")
	}
	currentIdentity := false
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current AGYSyncedAccount
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, audit.AccountID).Error; err != nil {
			return err
		}
		var saved AGYAccountAuthJSONAudit
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND account_id = ? AND operation = ?", audit.ID, current.ID, "update").First(&saved).Error; err != nil {
			return err
		}
		if saved.Status != "pending" {
			return nil
		}
		if recordID != "" && recordID != saved.RemoteID {
			return ErrAccountIdentityChanged
		}
		currentIdentity = current.IdentityKey == saved.IdentityKey && current.UserID == saved.OwnerID && current.VendorID == saved.VendorID &&
			current.CurrentSubmissionID != nil && *current.CurrentSubmissionID == saved.SubmissionID && current.RemoteID != nil && *current.RemoteID == saved.RemoteID
		if currentIdentity {
			var newer int64
			if err := agyEditScope(tx.Model(&AGYAccountAuthJSONAudit{}), current).Where("operation = ? AND id > ?", "update", saved.ID).Count(&newer).Error; err != nil {
				return err
			}
			currentIdentity = newer == 0
		}
		refresh := ""
		if status == "updated" && currentIdentity {
			refresh = "queued"
		}
		if err := tx.Model(&saved).Updates(map[string]any{"status": status, "supplier_record_id": recordID, "error_code": code, "finished_at": at.UTC(), "refresh_status": refresh}).Error; err != nil {
			return err
		}
		if status == "updated" && currentIdentity {
			if err := tx.Model(&current).Updates(map[string]any{"supplier_record_id": recordID, "auth_json_updated_at": at.UTC()}).Error; err != nil {
				return err
			}
			saved.Status, saved.FinishedAt = status, agyAuditTime(at.UTC())
			_, err := enqueueAGYAuthJSONSyncTx(tx, saved, current, at)
			return err
		}
		return nil
	})
	return currentIdentity, err
}
