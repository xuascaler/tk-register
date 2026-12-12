package core

import (
	"context"
	"errors"
	"strings"
	"time"

	"goapi-tk-register/server/internal/safemessage"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Source=submit/edit/auth_json schedules five website observations; Source=manual schedules
// one observation in the independent worker. Jobs never resend upstream writes.
type AGYAccountPostSubmitSyncJob struct {
	ID                  uint64    `gorm:"primaryKey"`
	SubmissionID        uint64    `gorm:"not null;index"`
	SubmissionTriggerID *uint64   `gorm:"uniqueIndex:idx_agy_sync_submission_trigger"`
	EditAuditID         *uint64   `gorm:"uniqueIndex:idx_agy_sync_edit_trigger"`
	AuthJSONAuditID     *uint64   `gorm:"uniqueIndex:idx_agy_sync_auth_trigger"`
	AccountID           uint64    `gorm:"not null;index"`
	UserID              uint64    `gorm:"not null;index"`
	IdentityKey         string    `gorm:"size:64;not null"`
	Source              string    `gorm:"size:16;not null"`
	Status              string    `gorm:"size:24;not null;index:idx_agy_sync_due,priority:1"`
	AttemptCount        int       `gorm:"not null;default:0"`
	SuccessCount        int       `gorm:"not null;default:0"`
	FailureCount        int       `gorm:"not null;default:0"`
	NextRunAt           time.Time `gorm:"not null;index:idx_agy_sync_due,priority:2"`
	CreatedAt           time.Time `gorm:"not null"`
	StartedAt           *time.Time
	FinishedAt          *time.Time
	LastError           string `gorm:"size:255;not null;default:''"`
}

func (AGYAccountPostSubmitSyncJob) TableName() string { return "agy_account_post_submit_sync_jobs" }

func (s *Store) migrateAGYEditSyncJob(ctx context.Context) error {
	tx := s.DB.WithContext(ctx)
	// SQLite cannot add a column carrying UNIQUE. GORM's cached single-column
	// uniqueIndex marks this field unique before AddColumn on an existing table.
	// Add the nullable column first; AutoMigrate creates its separate unique index.
	if tx.Dialector.Name() == "sqlite" && tx.Migrator().HasTable(&AGYAccountPostSubmitSyncJob{}) {
		for _, column := range []string{"edit_audit_id", "auth_json_audit_id"} {
			if !tx.Migrator().HasColumn(&AGYAccountPostSubmitSyncJob{}, column) {
				if err := tx.Exec("ALTER TABLE `agy_account_post_submit_sync_jobs` ADD COLUMN `" + column + "` integer").Error; err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func enqueueAGYPostSubmissionSyncTx(tx *gorm.DB, submission AGYSubmission, account AGYSyncedAccount, at time.Time) error {
	if submission.Status != "accepted" || submission.RemoteID == nil || strings.TrimSpace(*submission.RemoteID) == "" || account.CurrentSubmissionID == nil || *account.CurrentSubmissionID != submission.ID {
		return nil
	}
	job := AGYAccountPostSubmitSyncJob{SubmissionID: submission.ID, SubmissionTriggerID: &submission.ID, AccountID: account.ID, UserID: account.UserID, IdentityKey: account.IdentityKey, Source: "submit", Status: "pending", CreatedAt: at.UTC(), NextRunAt: at.UTC().Add(postSubmissionSyncInterval)}
	return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&job).Error
}

// The caller finalizes the successful edit and enqueues its observation job in
// the same transaction. The accepted submission remains the account binding;
// the independent edit trigger allows subsequent edits of that same account.
func enqueueAGYPostEditSyncTx(tx *gorm.DB, audit AGYAccountEditAudit, account AGYSyncedAccount, at time.Time) (AGYAccountPostSubmitSyncJob, error) {
	var job AGYAccountPostSubmitSyncJob
	if at.IsZero() || audit.ID == 0 || audit.Status != "updated" || audit.FinishedAt == nil ||
		account.RemoteID == nil || *account.RemoteID != audit.RemoteID || account.VendorID != audit.VendorID ||
		account.ID != audit.AccountID || account.UserID != audit.OwnerID || agyCheckCollectionTarget(account, audit.IdentityKey, audit.SubmissionID) != nil {
		return job, ErrAccountIdentityChanged
	}
	job = AGYAccountPostSubmitSyncJob{SubmissionID: audit.SubmissionID, EditAuditID: &audit.ID, AccountID: account.ID, UserID: account.UserID, IdentityKey: account.IdentityKey, Source: "edit", Status: "pending", CreatedAt: at.UTC(), NextRunAt: at.UTC().Add(postSubmissionSyncInterval)}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&job).Error; err != nil {
		return job, err
	}
	var saved AGYAccountPostSubmitSyncJob
	if err := tx.Where("edit_audit_id = ? AND account_id = ? AND source = ?", audit.ID, account.ID, "edit").First(&saved).Error; err != nil {
		return job, err
	}
	if saved.SubmissionID != audit.SubmissionID || saved.IdentityKey != audit.IdentityKey || saved.UserID != audit.OwnerID || saved.SubmissionTriggerID != nil || saved.AuthJSONAuditID != nil {
		return job, ErrAccountIdentityChanged
	}
	return saved, nil
}

func (s *Store) AGYAccountEditSyncJob(ctx context.Context, accountID, auditID uint64) (AGYAccountPostSubmitSyncJob, error) {
	var job AGYAccountPostSubmitSyncJob
	err := s.DB.WithContext(ctx).Where("account_id = ? AND edit_audit_id = ? AND source = ?", accountID, auditID, "edit").First(&job).Error
	return job, err
}

// Credential updates have their own trigger instead of inventing an account
// edit audit. The caller completes the successful credential audit in this tx.
func enqueueAGYAuthJSONSyncTx(tx *gorm.DB, audit AGYAccountAuthJSONAudit, account AGYSyncedAccount, at time.Time) (AGYAccountPostSubmitSyncJob, error) {
	var job AGYAccountPostSubmitSyncJob
	if at.IsZero() || audit.ID == 0 || audit.Status != "updated" || audit.Operation != "update" || audit.FinishedAt == nil ||
		account.RemoteID == nil || *account.RemoteID != audit.RemoteID || account.VendorID != audit.VendorID ||
		account.ID != audit.AccountID || account.UserID != audit.OwnerID || agyCheckCollectionTarget(account, audit.IdentityKey, audit.SubmissionID) != nil {
		return job, ErrAccountIdentityChanged
	}
	job = AGYAccountPostSubmitSyncJob{SubmissionID: audit.SubmissionID, AuthJSONAuditID: &audit.ID, AccountID: account.ID, UserID: account.UserID, IdentityKey: account.IdentityKey, Source: "auth_json", Status: "pending", CreatedAt: at.UTC(), NextRunAt: at.UTC().Add(postSubmissionSyncInterval)}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&job).Error; err != nil {
		return job, err
	}
	var saved AGYAccountPostSubmitSyncJob
	if err := tx.Where("auth_json_audit_id = ? AND account_id = ? AND source = ?", audit.ID, account.ID, "auth_json").First(&saved).Error; err != nil {
		return job, err
	}
	if saved.SubmissionID != audit.SubmissionID || saved.IdentityKey != audit.IdentityKey || saved.UserID != audit.OwnerID || saved.SubmissionTriggerID != nil || saved.EditAuditID != nil {
		return job, ErrAccountIdentityChanged
	}
	return saved, nil
}

func (s *Store) AGYAccountAuthJSONSyncJob(ctx context.Context, accountID, auditID uint64) (AGYAccountPostSubmitSyncJob, error) {
	var job AGYAccountPostSubmitSyncJob
	err := s.DB.WithContext(ctx).Where("account_id = ? AND auth_json_audit_id = ? AND source = ?", accountID, auditID, "auth_json").First(&job).Error
	return job, err
}

func (s *Store) EnqueueAGYManualSync(ctx context.Context, id uint64, identity string, submissionID uint64, at time.Time) (AGYAccountPostSubmitSyncJob, error) {
	var job AGYAccountPostSubmitSyncJob
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var account AGYSyncedAccount
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&account, id).Error; err != nil {
			return err
		}
		if err := agyCheckCollectionTarget(account, identity, submissionID); err != nil {
			return err
		}
		err := tx.Where("account_id = ? AND identity_key = ? AND submission_id = ? AND source = ? AND status IN ?", id, identity, submissionID, "manual", []string{"pending", "running"}).Order("id DESC").First(&job).Error
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		job = AGYAccountPostSubmitSyncJob{SubmissionID: submissionID, AccountID: id, UserID: account.UserID, IdentityKey: identity, Source: "manual", Status: "pending", CreatedAt: at.UTC(), NextRunAt: at.UTC()}
		return tx.Create(&job).Error
	})
	return job, err
}
func (s *Store) AGYAccountSyncJob(ctx context.Context, accountID, jobID uint64) (AGYAccountPostSubmitSyncJob, error) {
	var job AGYAccountPostSubmitSyncJob
	err := s.DB.WithContext(ctx).Where("id = ? AND account_id = ?", jobID, accountID).First(&job).Error
	return job, err
}
func (s *Store) NextAGYPostSubmissionSyncJob(ctx context.Context, now time.Time) (*AGYAccountPostSubmitSyncJob, error) {
	var job AGYAccountPostSubmitSyncJob
	err := s.DB.WithContext(ctx).Where("status = ? AND next_run_at <= ?", "pending", now.UTC()).Order("next_run_at ASC, id ASC").First(&job).Error
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &job, nil
}
func (s *Store) DeferAGYPostSubmissionSyncJob(ctx context.Context, id uint64, now time.Time) error {
	return s.DB.WithContext(ctx).Model(&AGYAccountPostSubmitSyncJob{}).Where("id = ? AND status = ? AND next_run_at <= ?", id, "pending", now.UTC()).Update("next_run_at", now.UTC().Add(5*time.Second)).Error
}
func (s *Store) ClaimAGYPostSubmissionSyncJob(ctx context.Context, id uint64, now time.Time) (*AGYAccountPostSubmitSyncJob, error) {
	var job *AGYAccountPostSubmitSyncJob
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row AGYAccountPostSubmitSyncJob
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND status = ? AND next_run_at <= ?", id, "pending", now.UTC()).First(&row).Error
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		limit := postSubmissionSyncMaxAttempts
		if row.Source == "manual" {
			limit = 1
		}
		if row.AttemptCount >= limit {
			return nil
		}
		at := now.UTC().Truncate(time.Millisecond)
		result := tx.Model(&row).Where("status = ? AND attempt_count = ?", "pending", row.AttemptCount).Updates(map[string]any{"status": "running", "started_at": at, "finished_at": nil, "last_error": "", "attempt_count": row.AttemptCount + 1})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return nil
		}
		row.Status = "running"
		row.StartedAt = &at
		row.FinishedAt = nil
		row.LastError = ""
		job = &row
		return nil
	})
	return job, err
}
func (s *Store) AGYPostSubmissionSyncTarget(ctx context.Context, job AGYAccountPostSubmitSyncJob) (AGYSyncedAccount, error) {
	var target AGYSyncedAccount
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The lock survives when called from the worker's result transaction.
		// A recovered/reclaimed attempt cannot save against the newer claim.
		var running AGYAccountPostSubmitSyncJob
		if err := agyClaimQuery(tx.Clauses(clause.Locking{Strength: "UPDATE"}), job).First(&running).Error; err != nil {
			if errors.Is(err, ErrNotFound) {
				return ErrPostSubmissionSyncIneligible
			}
			return err
		}
		if running.AccountID != job.AccountID || running.SubmissionID != job.SubmissionID || running.IdentityKey != job.IdentityKey || running.UserID != job.UserID || running.Source != job.Source || !sameOptionalUint64(running.EditAuditID, job.EditAuditID) || !sameOptionalUint64(running.AuthJSONAuditID, job.AuthJSONAuditID) || !sameOptionalUint64(running.SubmissionTriggerID, job.SubmissionTriggerID) {
			return ErrPostSubmissionSyncIneligible
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&target, job.AccountID).Error; err != nil {
			return err
		}
		if target.UserID != job.UserID || agyCheckCollectionTarget(target, job.IdentityKey, job.SubmissionID) != nil {
			return ErrPostSubmissionSyncIneligible
		}
		if job.Source == "edit" {
			if job.EditAuditID == nil || job.SubmissionTriggerID != nil || job.AuthJSONAuditID != nil {
				return ErrPostSubmissionSyncIneligible
			}
			var audit AGYAccountEditAudit
			if err := agyEditScope(tx, target).Where("id = ? AND status = ? AND finished_at IS NOT NULL", *job.EditAuditID, "updated").First(&audit).Error; err != nil {
				if errors.Is(err, ErrNotFound) {
					return ErrPostSubmissionSyncIneligible
				}
				return err
			}
			var newer int64
			if err := agyEditScope(tx.Model(&AGYAccountEditAudit{}), target).Where("id > ? AND status = ? AND finished_at IS NOT NULL", audit.ID, "updated").Count(&newer).Error; err != nil {
				return err
			}
			if newer != 0 {
				return ErrPostSubmissionSyncIneligible
			}
		} else if job.Source == "auth_json" {
			if job.AuthJSONAuditID == nil || job.SubmissionTriggerID != nil || job.EditAuditID != nil {
				return ErrPostSubmissionSyncIneligible
			}
			var audit AGYAccountAuthJSONAudit
			if err := agyEditScope(tx, target).Where("id = ? AND operation = ? AND status = ? AND finished_at IS NOT NULL", *job.AuthJSONAuditID, "update", "updated").First(&audit).Error; err != nil {
				if errors.Is(err, ErrNotFound) {
					return ErrPostSubmissionSyncIneligible
				}
				return err
			}
			var newer int64
			if err := agyEditScope(tx.Model(&AGYAccountAuthJSONAudit{}), target).Where("operation = ? AND id > ? AND status = ? AND finished_at IS NOT NULL", "update", audit.ID, "updated").Count(&newer).Error; err != nil {
				return err
			}
			if newer != 0 {
				return ErrPostSubmissionSyncIneligible
			}
		} else if job.AuthJSONAuditID != nil || job.EditAuditID != nil {
			return ErrPostSubmissionSyncIneligible
		}
		var count int64
		if err := tx.Model(&AGYSubmission{}).Where("id = ? AND user_id = ? AND vendor_id = ? AND status = ? AND remote_id = ?", job.SubmissionID, job.UserID, target.VendorID, "accepted", target.RemoteID).Count(&count).Error; err != nil {
			return err
		}
		if count != 1 {
			return ErrPostSubmissionSyncIneligible
		}
		if err := tx.Model(&User{}).Where("id = ? AND status = ?", job.UserID, "active").Count(&count).Error; err != nil {
			return err
		}
		if count != 1 {
			return ErrPostSubmissionSyncIneligible
		}
		if err := tx.Model(&Vendor{}).Where("id = ? AND code = ? AND base_url = ? AND enabled = ?", target.VendorID, "tk-register-0", VendorOrigin, true).Count(&count).Error; err != nil {
			return err
		}
		if count != 1 {
			return ErrPostSubmissionSyncIneligible
		}
		return nil
	})
	return target, err
}
func sameOptionalUint64(a, b *uint64) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}
func agyClaimQuery(tx *gorm.DB, job AGYAccountPostSubmitSyncJob) *gorm.DB {
	if job.StartedAt == nil {
		return tx.Where("1 = 0")
	}
	return tx.Where("id = ? AND status = ? AND attempt_count = ? AND started_at = ?", job.ID, "running", job.AttemptCount, job.StartedAt.UTC().Truncate(time.Millisecond))
}
func agyJobMessage(value string) string {
	value = AGYDisplayText(safemessage.Text(value))
	if len(value) > 255 {
		return "Account sync failed. Previously collected data is retained."
	}
	return value
}
func (s *Store) FinishAGYPostSubmissionSyncJob(ctx context.Context, job AGYAccountPostSubmitSyncJob, status, message string, at, retryAt time.Time) error {
	if !enumValue(status, "succeeded", "failed", "skipped") || at.IsZero() {
		return validationErrorf("invalid AGY sync completion")
	}
	message = agyJobMessage(message)
	if status == "succeeded" {
		message = ""
	}
	updates := map[string]any{"status": status, "finished_at": at.UTC(), "last_error": message}
	if status == "succeeded" {
		updates["success_count"] = gorm.Expr("success_count + 1")
	} else if status == "failed" {
		updates["failure_count"] = gorm.Expr("failure_count + 1")
	}
	if (job.Source == "submit" || job.Source == "edit" || job.Source == "auth_json") && status != "skipped" && job.AttemptCount < postSubmissionSyncMaxAttempts {
		next := at.UTC().Add(postSubmissionSyncInterval)
		if retryAt.After(next) {
			next = retryAt.UTC()
		}
		if upper := at.UTC().Add(7 * 24 * time.Hour); next.After(upper) {
			next = upper
		}
		updates["status"], updates["finished_at"], updates["next_run_at"] = "pending", nil, next
	}
	return agyClaimQuery(s.DB.WithContext(ctx).Model(&AGYAccountPostSubmitSyncJob{}), job).Updates(updates).Error
}
func (s *Store) DeferClaimedAGYPostSubmissionSyncJob(ctx context.Context, job AGYAccountPostSubmitSyncJob, nextRunAt, now time.Time, message string) error {
	if job.AttemptCount < 1 || job.StartedAt == nil || now.IsZero() {
		return validationErrorf("invalid deferred AGY sync claim")
	}
	next := nextRunAt.UTC()
	if !next.After(now) {
		next = now.UTC().Add(time.Second)
	}
	if upper := now.UTC().Add(7 * 24 * time.Hour); next.After(upper) {
		next = upper
	}
	return agyClaimQuery(s.DB.WithContext(ctx).Model(&AGYAccountPostSubmitSyncJob{}), job).Updates(map[string]any{"status": "pending", "attempt_count": job.AttemptCount - 1, "started_at": nil, "finished_at": nil, "next_run_at": next, "last_error": agyJobMessage(message)}).Error
}
func (s *Store) RecoverAGYPostSubmissionSyncJobs(ctx context.Context, now time.Time) error {
	var jobs []AGYAccountPostSubmitSyncJob
	if err := s.DB.WithContext(ctx).Where("status = ? AND started_at < ?", "running", now.UTC().Add(-2*time.Minute)).Find(&jobs).Error; err != nil {
		return err
	}
	for _, job := range jobs {
		if err := s.FinishAGYPostSubmissionSyncJob(ctx, job, "failed", "Automatic account sync was interrupted. Previously collected data is retained.", now, time.Time{}); err != nil {
			return err
		}
	}
	return nil
}
