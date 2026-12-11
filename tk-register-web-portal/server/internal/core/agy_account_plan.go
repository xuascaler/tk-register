package core

import (
	"context"
	"errors"
	"strings"

	"gorm.io/gorm"
)

// Reading a historical supplier plan is deliberately broader than choosing a
// new submit/edit plan (AGYPlans). For example, legacy agy/ultra observations
// remain valid even though new submissions now use the explicit tier names.
func validAGYObservedPlan(plan string) bool {
	return strings.HasPrefix(plan, "agy/") && len(plan) > 4 && len(plan) <= 64 &&
		strings.Trim(plan[4:], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") == ""
}

// CurrentAGYAccountPlan uses the last observed plan, falling back to the accepted
// submission. A successful edit is not an observation: account pages and the
// edit form continue showing the collected plan until synchronization completes.
func (s *Store) CurrentAGYAccountPlan(ctx context.Context, account AGYSyncedAccount) (string, error) {
	return currentAGYAccountPlan(s.DB.WithContext(ctx), account)
}

func currentAGYAccountPlan(tx *gorm.DB, account AGYSyncedAccount) (string, error) {
	if account.CurrentSubmissionID == nil || account.RemoteID == nil {
		return account.Plan, nil
	}
	var submission AGYSubmission
	if err := tx.Where("id = ? AND user_id = ? AND vendor_id = ? AND status = ? AND remote_id = ? AND LOWER(TRIM(account)) = ?",
		*account.CurrentSubmissionID, account.UserID, account.VendorID, "accepted", *account.RemoteID, NormalizeEmail(account.Account)).First(&submission).Error; err != nil {
		return "", err
	}
	plan := submission.Plan
	var observed struct {
		Plan string
	}
	err := tx.Model(&AGYAccountSnapshot{}).Select("plan").Where("account_id = ? AND identity_key = ? AND plan IS NOT NULL AND plan <> ?", account.ID, account.IdentityKey, "").Order("collected_at DESC, id DESC").First(&observed).Error
	if err != nil && !errors.Is(err, ErrNotFound) {
		return "", err
	}
	if err == nil && validAGYObservedPlan(observed.Plan) {
		plan = observed.Plan
	}
	return plan, nil
}
