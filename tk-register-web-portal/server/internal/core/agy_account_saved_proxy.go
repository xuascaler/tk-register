package core

import (
	"context"
	"encoding/json"
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// AGYAccountSavedProxy reads the current binding's last confirmed proxy. The
// caller must authorize the acting owner/administrator before obtaining target.
// Unlike the edit form, this does not require valid old account credentials:
// those may be the very credentials the caller needs to replace.
func (s *Store) AGYAccountSavedProxy(ctx context.Context, target AGYSyncedAccount) (string, error) {
	var proxy string
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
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
		var audit AGYAccountProxyURLAudit
		err := agyEditScope(tx, current).Where("status IN ? AND finished_at IS NOT NULL", []string{"accepted", "updated"}).Order("finished_at DESC, id DESC").First(&audit).Error
		if err == nil {
			plain, err := s.decrypt(agyProxyURLAuditEncryptionKey(audit), audit.ProxyURLCiphertext)
			var saved map[string]*string
			if err != nil || json.Unmarshal([]byte(plain), &saved) != nil || len(saved) != 1 {
				return errors.New("saved AGY proxy could not be read")
			}
			value, exists := saved["proxy_url"]
			if !exists || value == nil {
				return errors.New("saved AGY proxy is invalid")
			}
			proxy = *value
		} else if errors.Is(err, ErrNotFound) {
			var submission AGYSubmission
			if err := tx.First(&submission, *current.CurrentSubmissionID).Error; err != nil {
				return err
			}
			plain, err := s.decrypt(agySubmissionSecretKey(submission.UserID, submission.ClientRequestKey), submission.SecretParametersCiphertext)
			if err != nil {
				return errors.New("saved AGY proxy could not be read")
			}
			original, err := agyBackfillObject(plain)
			if err != nil {
				return errors.New("saved AGY proxy could not be read")
			}
			if value, exists := original["proxy_url"]; exists {
				var valid bool
				proxy, valid = value.(string)
				if !valid {
					return errors.New("saved AGY proxy is invalid")
				}
			}
		} else {
			return err
		}
		if len(proxy) > 4096 || proxy != "" && !validAGYProxyURL(proxy) {
			return errors.New("saved AGY proxy is invalid")
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return proxy, nil
}
