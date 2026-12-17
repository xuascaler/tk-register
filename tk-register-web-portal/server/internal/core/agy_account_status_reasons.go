package core

import (
	"context"
	"errors"

	"goapi-tk-register/server/internal/safemessage"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Only the latest successful observation of a confirmed AGY website row
// can receive a reason. A subsequent failed collection leaves it eligible.
func agyMissingReasonQuery(db *gorm.DB) *gorm.DB {
	return db.Table("agy_synced_accounts AS a").
		Select("a.id AS account_id, s.id AS snapshot_id, a.identity_key, a.supplier_record_id, s.account_status AS status, s.upstream_status_raw").
		Joins("JOIN vendors AS v ON v.id = a.vendor_id").
		Joins("JOIN users AS u ON u.id = a.user_id").
		Joins("JOIN agy_account_snapshots AS s ON s.account_id = a.id AND s.identity_key = a.identity_key AND s.collected_at = a.last_success_at").
		Where("v.enabled = ? AND v.code = ? AND v.base_url = ? AND u.status = ?", true, "tk-register-0", VendorOrigin, "active").
		Where("a.current_submission_id IS NOT NULL AND a.supplier_record_id = a.remote_id AND a.supplier_record_id <> ''").
		Where("s.upstream_error_message IS NULL AND s.upstream_status_raw IS NOT NULL AND s.upstream_status_raw <> ''").
		Where("s.account_status IN ?", []string{"banned", "offline", "sync_failed", "login_failed", "bound_failed"})
}

func (s *Store) MissingAGYAccountReasons(ctx context.Context, after uint64, limit int) ([]AccountReasonTarget, error) {
	if limit < 1 || limit > 100 {
		return nil, validationErrorf("invalid reason batch size")
	}
	rows := []AccountReasonTarget{}
	err := agyMissingReasonQuery(s.DB.WithContext(ctx)).Where("a.id > ?", after).
		Order("a.id ASC").Limit(limit).Scan(&rows).Error
	return rows, err
}

// SaveAGYAccountReason locks the same account as the snapshot writer, then
// rechecks eligibility after the network read before updating just the reason.
func (s *Store) SaveAGYAccountReason(ctx context.Context, target AccountReasonTarget, reason string) (bool, error) {
	clean := AGYDisplayText(safemessage.Text(reason))
	saved := false
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var account AGYSyncedAccount
		err := tx.Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", target.AccountID).Take(&account).Error
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		var latest AccountReasonTarget
		err = agyMissingReasonQuery(tx).Where("a.id = ?", account.ID).Take(&latest).Error
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if latest != target {
			return nil
		}
		result := tx.Model(&AGYAccountSnapshot{}).Where("id = ? AND upstream_error_message IS NULL", target.SnapshotID).
			UpdateColumn("upstream_error_message", clean)
		saved = result.RowsAffected == 1
		return result.Error
	})
	return saved, err
}
