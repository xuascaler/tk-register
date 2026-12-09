package core

import (
	"context"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"time"
)

// Scheduling state belongs to AGY; settings remain shared with Claude.
type AGYAccountSyncState struct {
	AccountSyncState  `gorm:"embedded"`
	ConfigFingerprint string `gorm:"size:64;not null;default:''" json:"-"`
}

func (AGYAccountSyncState) TableName() string { return "agy_account_sync_states" }
func agyScheduleFingerprint(v Values) string {
	configured := "no"
	if AccountSyncConfigured(v) {
		configured = "yes"
	}
	return accountDigest(v.String("account_sync_enabled"), v.String("account_sync_interval_seconds"), v.String("account_sync_website_username"), configured)
}
func (s *Store) ClaimScheduledAGYAccountSync(ctx context.Context, now time.Time) (*AccountSyncClaim, error) {
	var claim *AccountSyncClaim
	now = now.UTC().Truncate(time.Millisecond)
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		values, err := s.values(tx)
		if err != nil {
			return err
		}
		var state AGYAccountSyncState
		if err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&state, 1).Error; err != nil {
			return err
		}
		fingerprint := agyScheduleFingerprint(values)
		if fingerprint != state.ConfigFingerprint {
			state.ConfigFingerprint = fingerprint
			state.ScheduleRevision++
			var next *time.Time
			if AccountSyncConfigured(values) {
				at := now.Add(AccountSyncInterval(values))
				if state.ScheduleRevision == 1 {
					at = now
				}
				next = &at
			}
			state.NextRunAt = next
			if err = tx.Model(&state).Updates(map[string]any{"config_fingerprint": fingerprint, "schedule_revision": state.ScheduleRevision, "next_run_at": next}).Error; err != nil {
				return err
			}
		}
		if !AccountSyncConfigured(values) || state.NextRunAt == nil || now.Before(*state.NextRunAt) {
			return nil
		}
		next := nextCollectionSlot(*state.NextRunAt, now, AccountSyncInterval(values))
		if state.Status == "running" && state.LastStartedAt != nil && now.Before(state.LastStartedAt.Add(7*time.Minute)) {
			return tx.Model(&state).Update("next_run_at", next).Error
		}
		if err = tx.Model(&state).Updates(map[string]any{"last_started_at": now, "last_finished_at": nil, "last_error": "", "status": "running", "next_run_at": next}).Error; err != nil {
			return err
		}
		claim = &AccountSyncClaim{StartedAt: now, ScheduleRevision: state.ScheduleRevision}
		return nil
	})
	return claim, err
}
func (s *Store) FinishScheduledAGYAccountSync(ctx context.Context, claim AccountSyncClaim, at time.Time, message string, retryAt time.Time, skipped, partial bool) error {
	at = at.UTC().Truncate(time.Millisecond)
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		values, err := s.values(tx)
		if err != nil {
			return err
		}
		var state AGYAccountSyncState
		if err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&state, 1).Error; err != nil {
			return err
		}
		if state.Status != "running" || state.LastStartedAt == nil || !state.LastStartedAt.Equal(claim.StartedAt.UTC().Truncate(time.Millisecond)) {
			return nil
		}
		updates := map[string]any{"last_finished_at": at, "last_error": agyJobMessage(message), "status": "failed"}
		if skipped {
			updates["status"] = "skipped"
		} else if partial {
			updates["status"] = "partial"
		} else if message == "" {
			updates["status"], updates["last_success_at"] = "succeeded", at
		}
		fingerprint := agyScheduleFingerprint(values)
		if fingerprint != state.ConfigFingerprint {
			updates["config_fingerprint"], updates["schedule_revision"] = fingerprint, state.ScheduleRevision+1
			if AccountSyncConfigured(values) {
				updates["next_run_at"] = at.Add(AccountSyncInterval(values))
			} else {
				updates["next_run_at"] = nil
			}
		} else if AccountSyncConfigured(values) && state.NextRunAt != nil {
			next := nextCollectionSlot(*state.NextRunAt, at, AccountSyncInterval(values))
			if !retryAt.IsZero() {
				next = collectionSlotAtOrAfter(next, retryAt, AccountSyncInterval(values))
			}
			updates["next_run_at"] = next
		}
		return tx.Model(&state).Updates(updates).Error
	})
}
