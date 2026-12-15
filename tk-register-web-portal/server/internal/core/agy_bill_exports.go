package core

import (
	"context"
	"errors"
	"time"

	"goapi-tk-register/server/internal/billing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// AGYBillExportJob keeps only the selected users' filtered results. Supplier-wide
// source files and website credentials must never be persisted in this table.
type AGYBillExportJob struct {
	ID           uint64              `gorm:"primaryKey"`
	RequestedBy  uint64              `gorm:"not null;index"`
	TargetUserID uint64              `gorm:"not null;index"`
	UserEmail    string              `gorm:"size:50;not null"`
	Users        []AGYBillExportUser `gorm:"foreignKey:JobID;constraint:OnDelete:RESTRICT" json:"-"`
	// Scope is frozen with the selected accounts, not recalculated by the worker.
	IncludeSubUsers     bool       `gorm:"not null;default:false"`
	VendorID            uint64     `gorm:"not null;index"`
	StartDate           string     `gorm:"size:10;not null"`
	EndDate             string     `gorm:"size:10;not null"`
	Timezone            string     `gorm:"size:32;not null"`
	UsageSource         string     `gorm:"size:16;not null;default:cache;index" json:"-"`
	Status              string     `gorm:"size:24;not null;index:idx_agy_bill_export_due,priority:1"`
	AccountCount        int        `gorm:"not null"`
	MatchedAccountCount int        `gorm:"not null;default:0"`
	ReviewAccountCount  int        `gorm:"not null;default:0"`
	IncludedReviewCount int        `gorm:"not null;default:0"`
	RowCount            int        `gorm:"not null;default:0"`
	TotalCNY            string     `gorm:"size:80;not null;default:''"`
	Currency            string     `gorm:"size:8;not null"`
	ErrorCode           string     `gorm:"size:64;not null;default:''"`
	ErrorMessage        string     `gorm:"size:255;not null;default:''"`
	AttemptCount        int        `gorm:"not null;default:0"`
	NextRunAt           time.Time  `gorm:"not null;index:idx_agy_bill_export_due,priority:2"`
	LeaseToken          string     `gorm:"size:64;not null;default:''" json:"-"`
	LeaseUntil          *time.Time `gorm:"index" json:"-"`
	// Native unbounded string/bytes map to MySQL longtext/longblob,
	// PostgreSQL text/bytea, and SQLite text/blob. Bounds are enforced on save.
	ReportJSON string `json:"-"`
	Artifact   []byte `json:"-"`
	CreatedAt  time.Time
	UpdatedAt  time.Time
	FinishedAt *time.Time
	ExpiresAt  time.Time `gorm:"not null;index"`
}

func (AGYBillExportJob) TableName() string { return "agy_bill_export_jobs" }

// AGYBillExportUser freezes the explicitly selected users, including roots without
// their own accounts. Row order preserves the selection order after deduplication.
type AGYBillExportUser struct {
	ID     uint64 `gorm:"primaryKey"`
	JobID  uint64 `gorm:"not null;uniqueIndex:idx_agy_bill_export_user"`
	UserID uint64 `gorm:"not null;uniqueIndex:idx_agy_bill_export_user"`
	Email  string `gorm:"size:50;not null"`
}

func (AGYBillExportUser) TableName() string { return "agy_bill_export_users" }

// AGYBillExportAccount freezes current ownership and the precise ID namespaces at
// job creation. Repeated submissions are represented by one stable account row.
type AGYBillExportAccount struct {
	Job               *AGYBillExportJob `gorm:"foreignKey:JobID;constraint:OnDelete:RESTRICT" json:"-"`
	ID                uint64            `gorm:"primaryKey"`
	JobID             uint64            `gorm:"not null;uniqueIndex:idx_agy_bill_export_account"`
	LocalAccountID    uint64            `gorm:"not null;uniqueIndex:idx_agy_bill_export_account"`
	LocalAccount      *AGYSyncedAccount `gorm:"foreignKey:LocalAccountID;constraint:OnDelete:RESTRICT" json:"-"`
	IdentityKey       string            `gorm:"size:64;not null"`
	Username          string            `gorm:"size:50;not null;default:''"`
	AccountEmail      string            `gorm:"size:254;not null"`
	Plan              string            `gorm:"size:64;not null"`
	PlatformAccountID *string           `gorm:"size:32"`
	SupplierRecordID  *string           `gorm:"size:32"`
	RemoteID          *string           `gorm:"size:32"`
	LatestSubmittedAt *time.Time
}

func (AGYBillExportAccount) TableName() string { return "agy_bill_export_accounts" }

type AGYBillExportOptions struct {
	IncludeSubUsers bool
	UsageSource     string
}

func (s *Store) CreateAGYBillExport(ctx context.Context, actorID, userID uint64, start, end string, now time.Time, options ...AGYBillExportOptions) (AGYBillExportJob, error) {
	return s.CreateAGYBillExportForUsers(ctx, actorID, []uint64{userID}, start, end, now, options...)
}

func (s *Store) CreateAGYBillExportForUsers(ctx context.Context, actorID uint64, userIDs []uint64, start, end string, now time.Time, options ...AGYBillExportOptions) (AGYBillExportJob, error) {
	var job AGYBillExportJob
	var selected AGYBillExportOptions
	if len(options) > 0 {
		selected = options[0]
	}
	if err := ValidateBillExportDates(start, end, now); err != nil {
		return job, err
	}
	if actorID == 0 || len(userIDs) == 0 {
		return job, validationErrorf("Select at least one user.")
	}
	uniqueIDs := make([]uint64, 0, len(userIDs))
	seen := make(map[uint64]bool, len(userIDs))
	for _, id := range userIDs {
		if id == 0 {
			return job, validationErrorf("Select valid users.")
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		uniqueIDs = append(uniqueIDs, id)
	}
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// All exports currently use this one vendor. The short row lock serializes
		// queue admission and prevents simultaneous requests exceeding queue limits.
		var vendor Vendor
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("code = ?", "tk-register-0").First(&vendor).Error; err != nil {
			return err
		}
		var actor User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND role = ? AND status = ?", actorID, "admin", "active").First(&actor).Error; err != nil {
			return err
		}
		// Ordinary administrators are confined to the saved AGY ledger even when
		// the caller supplies Raw or the permission has changed since login.
		source := "cache"
		if actor.IsSuperAdmin {
			source = selected.UsageSource
			if source == "" {
				source = "raw"
			}
			if source != "raw" && source != "cache" {
				return validationErrorf("Choose Raw or Cache bill data.")
			}
		}
		var selectedUsers []User
		if err := tx.Select("id", "email").Where("id IN ?", uniqueIDs).Find(&selectedUsers).Error; err != nil {
			return err
		}
		if len(selectedUsers) != len(uniqueIDs) {
			return ErrNotFound
		}
		byID := make(map[uint64]string, len(selectedUsers))
		for _, user := range selectedUsers {
			byID[user.ID] = user.Email
		}
		users := make([]AGYBillExportUser, 0, len(uniqueIDs))
		for _, id := range uniqueIDs {
			users = append(users, AGYBillExportUser{UserID: id, Email: byID[id]})
		}
		active := []string{"queued", "fetching", "filtering"}
		var global, own int64
		if err := tx.Model(&AGYBillExportJob{}).Where("status IN ?", active).Count(&global).Error; err != nil {
			return err
		}
		if err := tx.Model(&AGYBillExportJob{}).Where("status IN ? AND requested_by = ?", active, actorID).Count(&own).Error; err != nil {
			return err
		}
		if global >= 20 || own >= 5 {
			return validationErrorf("Too many exports are waiting. Wait for an existing export to finish.")
		}
		selection := agyBillExportSelection(tx, vendor.ID)
		if selected.IncludeSubUsers {
			// The closure table includes every depth. EXISTS selects each actual
			// account once even though several ancestors can see the same account.
			selection = selection.Where(`a.user_id IN ? OR EXISTS (
    SELECT 1 FROM user_hierarchy h WHERE h.ancestor_user_id IN ? AND h.descendant_user_id = a.user_id
)`, uniqueIDs, uniqueIDs)
		} else {
			selection = selection.Where("a.user_id IN ?", uniqueIDs)
		}
		var rows []struct {
			AGYBillExportAccount
			ObservedPlan string
		}
		if err := selection.Order("a.id ASC").Limit(20001).Scan(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return validationErrorf("The selected users have no current AGY accounts to export.")
		}
		if len(rows) > 20000 {
			return validationErrorf("The selected users have too many accounts for one export.")
		}
		job = AGYBillExportJob{RequestedBy: actor.ID, UsageSource: source, TargetUserID: users[0].UserID, UserEmail: users[0].Email, IncludeSubUsers: selected.IncludeSubUsers, VendorID: vendor.ID, StartDate: start, EndDate: end, Timezone: "Asia/Shanghai", Status: "queued", AccountCount: len(rows), Currency: "CNY", NextRunAt: now.UTC(), CreatedAt: now.UTC(), ExpiresAt: now.UTC().Add(BillExportRetention)}
		if err := tx.Omit("Users").Create(&job).Error; err != nil {
			return err
		}
		for i := range users {
			users[i].JobID = job.ID
		}
		if err := tx.CreateInBatches(users, 200).Error; err != nil {
			return err
		}
		job.Users = users
		accounts := make([]AGYBillExportAccount, len(rows))
		for i, row := range rows {
			a := row.AGYBillExportAccount
			a.JobID = job.ID
			if validAGYObservedPlan(row.ObservedPlan) {
				a.Plan = row.ObservedPlan
			}
			if a.LatestSubmittedAt != nil && a.LatestSubmittedAt.IsZero() {
				a.LatestSubmittedAt = nil
			}
			if a.LatestSubmittedAt != nil {
				utc := a.LatestSubmittedAt.UTC()
				a.LatestSubmittedAt = &utc
			}
			accounts[i] = a
		}
		return tx.CreateInBatches(accounts, 200).Error
	})
	return job, err
}

// Match currentAGYAccountPlan and AGYDailyUsageTargets in one query. A plan
// change preserves identity. Neither an old binding nor an unobserved edit can
// supply a new plan or platform ID for the snapshot.
func agyBillExportSelection(tx *gorm.DB, vendorID uint64) *gorm.DB {
	return tx.Table("agy_synced_accounts AS a").
		Joins("JOIN users owner ON owner.id = a.user_id").
		Joins(`LEFT JOIN agy_submissions sub ON sub.id = a.current_submission_id
			AND sub.user_id = a.user_id AND sub.vendor_id = a.vendor_id AND sub.status = 'accepted'
			AND sub.remote_id = a.remote_id AND LOWER(TRIM(sub.account)) = LOWER(TRIM(a.account))`).
		Select(`a.id AS local_account_id, a.identity_key, owner.email AS username, a.account AS account_email,
			COALESCE(sub.plan, a.plan) AS plan, a.remote_id, a.supplier_record_id, a.latest_submitted_at,
			(SELECT snap.plan FROM agy_account_snapshots snap
				WHERE snap.account_id = a.id AND snap.identity_key = a.identity_key AND snap.plan <> ''
				ORDER BY snap.collected_at DESC, snap.id DESC LIMIT 1) AS observed_plan,
			COALESCE(NULLIF(a.platform_account_id, ''), (SELECT snap.platform_account_id FROM agy_account_snapshots snap
				WHERE snap.account_id = a.id AND snap.identity_key = a.identity_key AND snap.platform_account_id <> ''
				ORDER BY snap.collected_at DESC, snap.id DESC LIMIT 1)) AS platform_account_id`).
		Where("a.vendor_id = ? AND a.plan LIKE ?", vendorID, "agy/%")
}

func agyBillExportMetadata(db *gorm.DB) *gorm.DB {
	return agyBillExportWithUsers(db).Omit("report_json", "artifact", "lease_token")
}

func agyBillExportWithUsers(db *gorm.DB) *gorm.DB {
	return db.Preload("Users", func(tx *gorm.DB) *gorm.DB { return tx.Order("id ASC") })
}

// Scope metadata, JSON and file payloads equally, including direct requests for old job IDs.
func (s *Store) visibleAGYBillExports(ctx context.Context, actorID uint64) *gorm.DB {
	return s.DB.WithContext(ctx).Model(&AGYBillExportJob{}).Where(`EXISTS (
		SELECT 1 FROM users u WHERE u.id=? AND u.role=? AND u.status=?
		AND (u.is_super_admin=? OR agy_bill_export_jobs.usage_source=?)
	)`, actorID, "admin", "active", true, "cache")
}

func (s *Store) AGYBillExport(ctx context.Context, actorID, id uint64) (AGYBillExportJob, error) {
	var job AGYBillExportJob
	if id == 0 {
		return job, ErrNotFound
	}
	err := agyBillExportMetadata(s.visibleAGYBillExports(ctx, actorID)).First(&job, id).Error
	return job, err
}
func (s *Store) AGYBillExportData(ctx context.Context, actorID, id uint64) (AGYBillExportJob, error) {
	var job AGYBillExportJob
	if id == 0 {
		return job, ErrNotFound
	}
	err := agyBillExportWithUsers(s.visibleAGYBillExports(ctx, actorID)).First(&job, id).Error
	return job, err
}
func (s *Store) RecentAGYBillExports(ctx context.Context, actorID uint64) ([]AGYBillExportJob, error) {
	jobs := []AGYBillExportJob{}
	err := agyBillExportMetadata(s.visibleAGYBillExports(ctx, actorID)).Order("id DESC").Limit(20).Find(&jobs).Error
	return jobs, err
}
func (s *Store) AGYBillExportAccounts(ctx context.Context, id uint64) ([]AGYBillExportAccount, error) {
	rows := []AGYBillExportAccount{}
	if id == 0 {
		return rows, ErrNotFound
	}
	err := s.DB.WithContext(ctx).Where("job_id = ?", id).Order("id ASC").Find(&rows).Error
	return rows, err
}

// Cache reads the original successful AGY daily bills for the frozen account
// identities. There is no adjustment, overview aggregation or upstream fallback.
func (s *Store) AGYBillExportRows(ctx context.Context, jobID uint64) ([]billing.StoredUsageRow, error) {
	var rows []billing.StoredUsageRow
	err := s.DB.WithContext(ctx).Table("agy_bill_export_jobs j").
		Joins("JOIN agy_bill_export_accounts a ON a.job_id=j.id").
		Joins("JOIN agy_account_usage_days d ON d.account_id=a.local_account_id AND d.identity_key=a.identity_key AND d.usage_date BETWEEN j.start_date AND j.end_date AND d.last_success_at IS NOT NULL").
		Joins("JOIN agy_account_daily_usages u ON u.day_id=d.id").
		Where("j.id=? AND j.usage_source=?", jobID, "cache").
		Select("a.local_account_id, d.usage_date, d.email_mismatch, u.model, u.cost_cny, u.input_tokens, u.output_tokens, u.cache_read_tokens, u.cache_write_tokens").
		Order("a.id, d.usage_date, u.model").Limit(billing.MaxRows + 1).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if len(rows) > billing.MaxRows {
		return nil, validationErrorf("This export is too large. Select a shorter date range.")
	}
	return rows, nil
}

// Claim uses a compare-and-swap even when a distributed worker mutex is held.
// A crashed worker's lease becomes reclaimable; its stale token cannot publish.
func (s *Store) ClaimAGYBillExport(ctx context.Context, now, leaseUntil time.Time, token string) (*AGYBillExportJob, error) {
	if len(token) < 16 || len(token) > 64 || !leaseUntil.After(now) {
		return nil, validationErrorf("Invalid export worker claim.")
	}
	eligible := "expires_at > ? AND ((status = ? AND next_run_at <= ?) OR (status IN ? AND lease_until <= ?))"
	args := []any{now.UTC(), "queued", now.UTC(), []string{"fetching", "filtering"}, now.UTC()}
	for i := 0; i < 3; i++ {
		var job AGYBillExportJob
		err := agyBillExportMetadata(s.DB.WithContext(ctx)).Where(eligible, args...).Order("next_run_at ASC, id ASC").First(&job).Error
		if errors.Is(err, ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		result := s.DB.WithContext(ctx).Model(&AGYBillExportJob{}).Where("id = ?", job.ID).Where(eligible, args...).Updates(map[string]any{"status": "fetching", "lease_token": token, "lease_until": leaseUntil.UTC(), "attempt_count": gorm.Expr("attempt_count + 1"), "error_code": "", "error_message": ""})
		if result.Error != nil {
			return nil, result.Error
		}
		if result.RowsAffected == 1 {
			job.Status = "fetching"
			job.LeaseToken = token
			job.LeaseUntil = &leaseUntil
			job.AttemptCount++
			job.ErrorCode = ""
			job.ErrorMessage = ""
			return &job, nil
		}
	}
	return nil, nil
}
func (s *Store) agyBillExportClaim(ctx context.Context, id uint64, token string) *gorm.DB {
	return s.DB.WithContext(ctx).Model(&AGYBillExportJob{}).Where("id = ? AND lease_token = ? AND status IN ?", id, token, []string{"fetching", "filtering"})
}
func (s *Store) SetAGYBillExportStage(ctx context.Context, id uint64, token, status string) error {
	if status != "filtering" {
		return validationErrorf("Invalid export stage.")
	}
	return billExportClaimResult(s.agyBillExportClaim(ctx, id, token).Update("status", status))
}
func (s *Store) DeferAGYBillExport(ctx context.Context, id uint64, token string, next time.Time, reason string) error {
	return billExportClaimResult(s.agyBillExportClaim(ctx, id, token).Updates(map[string]any{"status": "queued", "next_run_at": next.UTC(), "lease_token": "", "lease_until": nil, "error_code": "WAITING", "error_message": safeBillExportError(reason)}))
}
func (s *Store) FailAGYBillExport(ctx context.Context, id uint64, token, code, message string, now time.Time) error {
	if len(code) > 64 {
		code = "EXPORT_FAILED"
	}
	return billExportClaimResult(s.agyBillExportClaim(ctx, id, token).Where("lease_until > ? AND expires_at > ?", now.UTC(), now.UTC()).Updates(map[string]any{"status": "failed", "error_code": code, "error_message": safeBillExportError(message), "finished_at": now.UTC(), "lease_token": "", "lease_until": nil, "report_json": "", "artifact": nil}))
}
func (s *Store) CompleteAGYBillExport(ctx context.Context, id uint64, token string, result BillExportResult, now time.Time) error {
	if err := result.validate(); err != nil {
		return err
	}
	return billExportClaimResult(s.agyBillExportClaim(ctx, id, token).Where("lease_until > ? AND expires_at > ?", now.UTC(), now.UTC()).Updates(map[string]any{"status": "completed", "matched_account_count": result.MatchedAccountCount, "review_account_count": result.ReviewAccountCount, "included_review_count": result.IncludedReviewCount, "row_count": result.RowCount, "total_cny": result.TotalCNY, "report_json": result.ReportJSON, "artifact": result.Artifact, "finished_at": now.UTC(), "expires_at": now.UTC().Add(BillExportRetention), "error_code": "", "error_message": "", "lease_token": "", "lease_until": nil}))
}

// Metadata and the immutable account selection are retained for audit. Expired
// files/results are removed in a bounded UPDATE; active expired jobs terminate.
func (s *Store) ExpireAGYBillExports(ctx context.Context, now time.Time) error {
	if err := s.DB.WithContext(ctx).Model(&AGYBillExportJob{}).Where("expires_at <= ? AND status IN ?", now.UTC(), []string{"queued", "fetching", "filtering"}).Updates(map[string]any{"status": "failed", "error_code": "EXPIRED", "error_message": "This export expired before it finished.", "finished_at": now.UTC(), "lease_token": "", "lease_until": nil}).Error; err != nil {
		return err
	}
	return s.DB.WithContext(ctx).Model(&AGYBillExportJob{}).Where("expires_at <= ? AND (artifact IS NOT NULL OR report_json <> '')", now.UTC()).Updates(map[string]any{"artifact": nil, "report_json": ""}).Error
}
