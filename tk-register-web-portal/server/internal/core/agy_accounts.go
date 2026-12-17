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

// AGY account projections never use Claude's account or observation tables.
// IDs here are local; RemoteID is the Submit return ID, PlatformAccountID is a1_id.
type AGYSyncedAccount struct {
	ID                  uint64    `gorm:"primaryKey"`
	AccountKey          string    `gorm:"size:64;not null;uniqueIndex:idx_agy_account_key"`
	UserID              uint64    `gorm:"not null;index"`
	VendorID            uint64    `gorm:"not null;index"`
	Account             string    `gorm:"size:254;not null"`
	Plan                string    `gorm:"size:64;not null"`
	LatestSubmissionID  uint64    `gorm:"not null"`
	LatestSubmittedAt   time.Time `gorm:"not null;index"`
	CurrentSubmissionID *uint64   `gorm:"index"`
	SubmissionStatus    string    `gorm:"size:24;not null"`
	RemoteID            *string   `gorm:"size:32"`
	RemoteAlias         *string   `gorm:"size:160"`
	PlatformAccountID   *string   `gorm:"size:32"`
	SupplierRecordID    *string   `gorm:"size:32"`
	IdentityKey         string    `gorm:"size:64;not null"`
	SnapshotStatus      *string   `gorm:"size:80;index"`
	LastSuccessAt       *time.Time
	LastAttemptAt       *time.Time
	AuthJSONUpdatedAt   *time.Time
	LastError           string `gorm:"type:text;not null"`
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

func (AGYSyncedAccount) TableName() string { return "agy_synced_accounts" }

type AGYAccountSnapshot struct {
	ID           uint64    `gorm:"primaryKey"`
	AccountID    uint64    `gorm:"not null;uniqueIndex:idx_agy_snapshot_observation;index"`
	IdentityKey  string    `gorm:"size:64;not null;uniqueIndex:idx_agy_snapshot_observation"`
	SnapshotDate string    `gorm:"size:10;not null;index"`
	CollectedAt  time.Time `gorm:"not null;uniqueIndex:idx_agy_snapshot_observation;index"`
	DataSource   string    `gorm:"size:24;not null"`
	// Nil means this historical observation did not record a plan. Never
	// backfill it from a submission: that would invent a past subscription.
	Plan                  *string `gorm:"size:64"`
	AccountSnapshotValues `gorm:"embedded"`
}

func (AGYAccountSnapshot) TableName() string { return "agy_account_snapshots" }

func agyAccountGroup(tx *gorm.DB, submission AGYSubmission) *gorm.DB {
	return tx.Where("user_id = ? AND vendor_id = ? AND LOWER(TRIM(account)) = ?", submission.UserID, submission.VendorID, NormalizeEmail(submission.Account))
}

func ensureAGYSyncedAccountTx(tx *gorm.DB, anchor AGYSubmission) (AGYSyncedAccount, error) {
	var latest AGYSubmission
	if err := agyAccountGroup(tx.Model(&AGYSubmission{}), anchor).Order("created_at DESC, id DESC").First(&latest).Error; err != nil {
		return AGYSyncedAccount{}, err
	}
	if !strings.HasPrefix(latest.Plan, "agy/") {
		return AGYSyncedAccount{}, validationErrorf("invalid AGY account plan")
	}
	key := accountDigest(idString(latest.UserID), idString(latest.VendorID), NormalizeEmail(latest.Account))
	placeholder := AGYSyncedAccount{AccountKey: key, UserID: latest.UserID, VendorID: latest.VendorID, Account: latest.Account, Plan: latest.Plan, LatestSubmissionID: latest.ID, LatestSubmittedAt: latest.CreatedAt, SubmissionStatus: latest.Status, IdentityKey: accountDigest("agy-unconfirmed", key)}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&placeholder).Error; err != nil {
		return placeholder, err
	}
	var existing AGYSyncedAccount
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("account_key = ?", key).First(&existing).Error; err != nil {
		return existing, err
	}
	if existing.LatestSubmittedAt.After(latest.CreatedAt) || (existing.LatestSubmittedAt.Equal(latest.CreatedAt) && existing.LatestSubmissionID > latest.ID) {
		return existing, nil
	}
	var current AGYSubmission
	err := agyAccountGroup(tx.Model(&AGYSubmission{}), latest).Where("status = ? AND remote_id IS NOT NULL AND remote_id <> ?", "accepted", "").Order("created_at DESC, id DESC").First(&current).Error
	if err != nil && !errors.Is(err, ErrNotFound) {
		return existing, err
	}
	updates := map[string]any{"account": latest.Account, "latest_submission_id": latest.ID, "latest_submitted_at": latest.CreatedAt, "submission_status": latest.Status}
	if err == nil {
		identity := accountDigest("agy", idString(current.VendorID), *current.RemoteID, idString(current.ID))
		if existing.CurrentSubmissionID != nil && existing.RemoteID != nil && *existing.RemoteID == *current.RemoteID && existing.IdentityKey != "" {
			identity = existing.IdentityKey
		}
		projection := existing
		projection.CurrentSubmissionID, projection.RemoteID, projection.IdentityKey, projection.Plan = &current.ID, current.RemoteID, identity, current.Plan
		plan, err := currentAGYAccountPlan(tx, projection)
		if err != nil {
			return existing, err
		}
		updates["current_submission_id"], updates["remote_id"], updates["remote_alias"], updates["plan"], updates["identity_key"] = current.ID, current.RemoteID, current.RemoteAlias, plan, identity
		if existing.IdentityKey != identity {
			updates["snapshot_status"], updates["last_success_at"], updates["last_attempt_at"], updates["last_error"] = nil, nil, nil, ""
			updates["supplier_record_id"], updates["platform_account_id"], updates["auth_json_updated_at"] = nil, nil, nil
		}
	} else {
		updates["plan"] = latest.Plan
	}
	if err := tx.Model(&existing).Updates(updates).Error; err != nil {
		return existing, err
	}
	err = tx.First(&existing, existing.ID).Error
	return existing, err
}

// Startup reconciliation is explicit and idempotent. Reads never materialize
// accounts; previously accepted AGY submissions receive one initial sync job.
func (s *Store) EnsureAGYSyncedAccounts(ctx context.Context) error {
	var latest []AGYSubmission
	q := s.DB.WithContext(ctx).Table("agy_submissions AS s").Where(`NOT EXISTS (SELECT 1 FROM agy_submissions AS newer WHERE newer.user_id = s.user_id AND newer.vendor_id = s.vendor_id AND LOWER(TRIM(newer.account)) = LOWER(TRIM(s.account)) AND (newer.created_at > s.created_at OR (newer.created_at = s.created_at AND newer.id > s.id)))`)
	if err := q.Find(&latest).Error; err != nil {
		return err
	}
	for _, record := range latest {
		if err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			account, err := ensureAGYSyncedAccountTx(tx, record)
			if err != nil {
				return err
			}
			if account.CurrentSubmissionID == nil {
				return nil
			}
			var accepted AGYSubmission
			if err = tx.First(&accepted, *account.CurrentSubmissionID).Error; err != nil {
				return err
			}
			return enqueueAGYPostSubmissionSyncTx(tx, accepted, account, time.Now().UTC())
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) agyAccountDTO(ctx context.Context, row AGYSyncedAccount) (AccountDTO, error) {
	out := AccountDTO{ID: idString(row.ID), Account: row.Account, Plan: row.Plan, VendorID: idString(row.VendorID), LatestSubmissionID: idString(row.LatestSubmissionID), SubmissionStatus: row.SubmissionStatus, RemoteID: row.RemoteID, PlatformAccountID: row.PlatformAccountID, LastSuccessAt: row.LastSuccessAt, LastAttemptAt: row.LastAttemptAt, LastError: AGYDisplayText(row.LastError), SupplierRecordID: row.SupplierRecordID, AuthJSONUpdatedAt: row.AuthJSONUpdatedAt}
	plan, err := currentAGYAccountPlan(s.DB.WithContext(ctx), row)
	if err != nil {
		return out, err
	}
	out.Plan = plan
	if !row.LatestSubmittedAt.IsZero() {
		at := row.LatestSubmittedAt.UTC()
		out.LatestSubmittedAt = &at
	}
	if row.CurrentSubmissionID != nil {
		v := idString(*row.CurrentSubmissionID)
		out.CurrentSubmissionID = &v
	}
	var vendor Vendor
	if err := s.DB.WithContext(ctx).First(&vendor, row.VendorID).Error; err != nil {
		return out, err
	}
	out.VendorName = AGYDisplayText(vendor.Name)
	var snap AGYAccountSnapshot
	err = s.DB.WithContext(ctx).Where("account_id = ? AND identity_key = ?", row.ID, row.IdentityKey).Order("collected_at DESC, id DESC").First(&snap).Error
	if errors.Is(err, ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	rate, err := s.ExchangeRate(ctx)
	if err != nil {
		return out, err
	}
	dto := agySnapshotDTO(snap, rate)
	out.Snapshot = &dto
	return out, nil
}
func agySnapshotDTO(row AGYAccountSnapshot, rate float64) AccountSnapshotDTO {
	out := snapshotDTO(AccountSnapshot{ID: row.ID, AccountID: row.AccountID, SnapshotDate: row.SnapshotDate, CollectedAt: row.CollectedAt, DataSource: row.DataSource, AccountSnapshotValues: row.AccountSnapshotValues}, rate)
	if out.UpstreamErrorMessage != nil {
		clean := AGYDisplayText(*out.UpstreamErrorMessage)
		out.UpstreamErrorMessage = &clean
	}
	return out
}

func (s *Store) ListAGYAccounts(ctx context.Context, viewerID uint64, admin bool, page int, search, status, sources string) (AccountPage, error) {
	out := AccountPage{Items: []AccountDTO{}, Page: page, PageSize: 20}
	if err := validAccountFilter(page, search, status); err != nil {
		return out, err
	}
	if viewerID == 0 {
		return out, ErrNotFound
	}
	q := s.DB.WithContext(ctx).Model(&AGYSyncedAccount{})
	if admin && sources != "" && sources != "all" {
		if len(sources) > 8192 {
			return out, vendorError(400, "INVALID_SOURCE", "Invalid source selection.")
		}
		validSources, err := s.AdminOverviewSources(ctx, viewerID)
		if err != nil {
			return out, err
		}
		valid := map[string]bool{}
		for _, source := range validSources {
			valid[source.ID] = true
		}
		ownerIDs := []uint64{}
		if sources != "none" {
			for _, raw := range strings.Split(sources, ",") {
				id := viewerID
				value := raw
				if value != "myself" {
					var err error
					id, err = ParseBusinessID(value)
					if err != nil {
						return out, vendorError(400, "INVALID_SOURCE", "Choose existing users from the source list.")
					}
					if id == viewerID {
						value = "myself"
					}
				}
				if !valid[value] {
					return out, vendorError(400, "INVALID_SOURCE", "Choose existing users from the source list.")
				}
				ownerIDs = append(ownerIDs, id)
			}
		}
		if len(ownerIDs) == 0 {
			q = q.Where("1 = 0")
		} else {
			q = q.Where("user_id IN ?", ownerIDs)
		}
	}
	if !admin {
		scope, err := s.ResolveVisibility(ctx, viewerID, sources)
		if err != nil {
			return out, err
		}
		q = q.Where("user_id IN (?)", scope.Owners(s.DB.WithContext(ctx)))
	}
	var matchingOwners *gorm.DB
	if strings.TrimSpace(search) != "" {
		if admin {
			matchingOwners = s.DB.WithContext(ctx).Model(&User{}).Select("id").Where("LOWER(email) LIKE ? ESCAPE '!'", escapedSearch(search))
			descendants := s.DB.WithContext(ctx).Model(&UserHierarchy{}).Select("descendant_user_id").Where("ancestor_user_id IN (?)", matchingOwners)
			q = q.Where("LOWER(account) LIKE ? ESCAPE '!' OR remote_id = ? OR platform_account_id = ? OR user_id IN (?) OR user_id IN (?)", escapedSearch(search), strings.TrimSpace(search), strings.TrimSpace(search), matchingOwners, descendants)
		} else {
			q = q.Where("LOWER(account) LIKE ? ESCAPE '!' OR remote_id = ? OR platform_account_id = ?", escapedSearch(search), strings.TrimSpace(search), strings.TrimSpace(search))
		}
	}
	if status == "unknown" {
		q = q.Where("snapshot_status IS NULL OR snapshot_status IN ?", []string{"", "unknown"})
	} else if status != "" && status != "all" {
		q = q.Where("snapshot_status = ?", status)
	}
	if err := q.Count(&out.Total).Error; err != nil {
		return out, err
	}
	if matchingOwners != nil {
		q = q.Clauses(clause.OrderBy{Expression: clause.Expr{SQL: "CASE WHEN user_id IN (?) THEN 0 ELSE 1 END, latest_submitted_at DESC, id DESC", Vars: []any{matchingOwners}}})
	} else if !admin {
		q = q.Clauses(clause.OrderBy{Expression: clause.Expr{SQL: "CASE WHEN user_id = ? THEN 0 ELSE 1 END, latest_submitted_at DESC, id DESC", Vars: []any{viewerID}}})
	} else {
		q = q.Order("latest_submitted_at DESC, id DESC")
	}
	var rows []AGYSyncedAccount
	if err := q.Limit(out.PageSize).Offset((page - 1) * out.PageSize).Find(&rows).Error; err != nil {
		return out, err
	}
	ctx, err := s.WithExchangeRate(ctx)
	if err != nil {
		return out, err
	}
	for _, row := range rows {
		dto, err := s.agyAccountDTO(ctx, row)
		if err == nil {
			if admin {
				err = s.accountOwner(ctx, row.UserID, &dto)
			} else {
				err = s.decorateVisibleAccount(ctx, viewerID, row.UserID, &dto)
			}
		}
		if err != nil {
			return out, err
		}
		out.Items = append(out.Items, dto)
	}
	return out, nil
}
func (s *Store) AGYAccount(ctx context.Context, viewerID, id uint64, admin bool) (AccountDTO, error) {
	if viewerID == 0 || id == 0 {
		return AccountDTO{}, ErrNotFound
	}
	q := s.DB.WithContext(ctx).Where("id = ?", id)
	if !admin {
		scope := &UserVisibility{ViewerID: viewerID, All: true}
		q = q.Where("user_id IN (?)", scope.Owners(s.DB.WithContext(ctx)))
	}
	var row AGYSyncedAccount
	if err := q.First(&row).Error; err != nil {
		return AccountDTO{}, err
	}
	dto, err := s.agyAccountDTO(ctx, row)
	if err == nil {
		if admin {
			err = s.accountOwner(ctx, row.UserID, &dto)
		} else {
			err = s.decorateVisibleAccount(ctx, viewerID, row.UserID, &dto)
		}
	}
	return dto, err
}
func (s *Store) AGYCollectionTargets(ctx context.Context, userID, accountID uint64) ([]AGYSyncedAccount, error) {
	q := s.DB.WithContext(ctx).Model(&AGYSyncedAccount{}).Where("current_submission_id IS NOT NULL AND remote_id IS NOT NULL")
	q = q.Where("vendor_id IN (?)", s.DB.Model(&Vendor{}).Select("id").Where("enabled = ? AND code = ? AND base_url = ?", true, "tk-register-0", VendorOrigin)).Where("user_id IN (?)", s.DB.Model(&User{}).Select("id").Where("status = ?", "active"))
	if userID != 0 {
		q = q.Where("user_id = ?", userID)
	}
	if accountID != 0 {
		q = q.Where("id = ?", accountID)
	}
	var rows []AGYSyncedAccount
	err := q.Order("id ASC").Find(&rows).Error
	return rows, err
}

func agyCheckCollectionTarget(account AGYSyncedAccount, identity string, submissionID uint64) error {
	if account.IdentityKey != identity || account.CurrentSubmissionID == nil || *account.CurrentSubmissionID != submissionID {
		return ErrAccountIdentityChanged
	}
	return nil
}
func (s *Store) RecordAGYAccountSnapshotWithInterval(ctx context.Context, id uint64, identity string, submissionID uint64, values AccountSnapshotValues, at time.Time, timezone string, interval int, plans ...string) error {
	var plan *string
	if len(plans) > 1 || len(plans) == 1 && !validAGYObservedPlan(plans[0]) {
		return validationErrorf("invalid observed AGY plan")
	}
	if len(plans) == 1 {
		value := plans[0]
		plan = &value
	}
	if interval < 60 || interval > 604800 {
		return validationErrorf("invalid collection interval")
	}
	if values.SupplierRecordID != "" && !validSupplierRecordID(values.SupplierRecordID) {
		return validationErrorf("invalid supplier account ID")
	}
	if values.UpstreamErrorMessage != nil {
		clean := AGYDisplayText(safemessage.Text(*values.UpstreamErrorMessage))
		values.UpstreamErrorMessage = &clean
	}
	if err := validateSnapshot(values); err != nil {
		return err
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil || at.IsZero() {
		return validationErrorf("invalid snapshot time or timezone")
	}
	at = at.UTC()
	values.CollectionIntervalSeconds = &interval
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var account AGYSyncedAccount
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&account, id).Error; err != nil {
			return err
		}
		if err := agyCheckCollectionTarget(account, identity, submissionID); err != nil {
			return err
		}
		if values.SupplierRecordID != "" && (account.RemoteID == nil || *account.RemoteID != values.SupplierRecordID) {
			return ErrAccountIdentityChanged
		}
		if account.PlatformAccountID != nil && values.PlatformAccountID != nil && *account.PlatformAccountID != *values.PlatformAccountID {
			return ErrAccountIdentityChanged
		}
		// Scheduled reads omit the reason. Carry a completed lookup (including
		// an explicit empty result) only across identical consecutive states.
		if values.UpstreamErrorMessage == nil && values.UpstreamStatusRaw != nil && values.AccountStatus != nil && *values.AccountStatus != "active" {
			var previous AGYAccountSnapshot
			err := tx.Select("account_status", "upstream_status_raw", "upstream_error_message").
				Where("account_id = ? AND identity_key = ? AND collected_at <= ?", id, identity, at).
				Order("collected_at DESC, id DESC").First(&previous).Error
			if err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
			if previous.AccountStatus != nil && *previous.AccountStatus == *values.AccountStatus && previous.UpstreamStatusRaw != nil && *previous.UpstreamStatusRaw == *values.UpstreamStatusRaw {
				values.UpstreamErrorMessage = previous.UpstreamErrorMessage
			}
		}
		snap := AGYAccountSnapshot{AccountID: id, IdentityKey: identity, SnapshotDate: at.In(loc).Format("2006-01-02"), CollectedAt: at, DataSource: "website", Plan: plan, AccountSnapshotValues: values}
		result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&snap)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return nil
		}
		currentPlan, err := currentAGYAccountPlan(tx, account)
		if err != nil {
			return err
		}
		if account.LastAttemptAt != nil && account.LastAttemptAt.After(at) {
			if account.LastSuccessAt == nil || account.LastSuccessAt.Before(at) {
				return tx.Model(&account).Updates(map[string]any{"last_success_at": at, "snapshot_status": values.AccountStatus, "plan": currentPlan}).Error
			}
			return tx.Model(&account).Update("plan", currentPlan).Error
		}
		updates := map[string]any{"last_success_at": at, "last_attempt_at": at, "last_error": "", "snapshot_status": values.AccountStatus, "plan": currentPlan}
		// Credential edits are projected only when an observation is saved. The
		// timestamp remains the confirmed credential-write time, not sync time.
		var auth AGYAccountAuthJSONAudit
		authErr := agyEditScope(tx, account).Where("operation = ? AND status = ? AND finished_at IS NOT NULL AND finished_at <= ?", "update", "updated", at).Order("finished_at DESC, id DESC").First(&auth).Error
		if authErr != nil && !errors.Is(authErr, ErrNotFound) {
			return authErr
		}
		if authErr == nil && (account.AuthJSONUpdatedAt == nil || account.AuthJSONUpdatedAt.Before(*auth.FinishedAt)) {
			updates["auth_json_updated_at"] = auth.FinishedAt
		}
		if values.SupplierRecordID != "" {
			updates["supplier_record_id"] = values.SupplierRecordID
		}
		if values.PlatformAccountID != nil {
			updates["platform_account_id"] = values.PlatformAccountID
		}
		return tx.Model(&account).Updates(updates).Error
	})
}
func (s *Store) RecordAGYAccountFailure(ctx context.Context, id uint64, identity string, submissionID uint64, message string, at time.Time) error {
	if at.IsZero() {
		return validationErrorf("invalid collection time")
	}
	at = at.UTC()
	message = AGYDisplayText(safemessage.Text(message))
	if message == "" {
		message = "Account collection failed. Please try again."
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var account AGYSyncedAccount
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&account, id).Error; err != nil {
			return err
		}
		if err := agyCheckCollectionTarget(account, identity, submissionID); err != nil {
			return err
		}
		if account.LastAttemptAt != nil && account.LastAttemptAt.After(at) {
			return nil
		}
		return tx.Model(&account).Updates(map[string]any{"last_attempt_at": at, "last_error": message}).Error
	})
}
