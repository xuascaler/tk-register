package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"goapi-tk-register/server/internal/agybilling"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var agyDailyZone = time.FixedZone("Asia/Shanghai", 8*60*60)

// Successful data and failed attempts are separate: retries never replace a
// successful day with zero, and missing days are never manufactured as usage.
type AGYAccountUsageDay struct {
	ID            uint64 `gorm:"primaryKey"`
	AccountID     uint64 `gorm:"not null;uniqueIndex:idx_agy_daily_account_date,priority:1"`
	IdentityKey   string `gorm:"size:64;not null;uniqueIndex:idx_agy_daily_account_date,priority:2"`
	UsageDate     string `gorm:"size:10;not null;uniqueIndex:idx_agy_daily_account_date,priority:3"`
	LastSuccessAt *time.Time
	EmailMismatch bool      `gorm:"not null;default:false"`
	LastAttemptAt time.Time `gorm:"not null"`
	LastError     string    `gorm:"size:255;not null"`
}
type AGYAccountDailyUsage struct {
	ID               uint64 `gorm:"primaryKey" json:"-"`
	DayID            uint64 `gorm:"not null;uniqueIndex:idx_agy_daily_model,priority:1" json:"-"`
	Model            string `gorm:"size:254;not null;uniqueIndex:idx_agy_daily_model,priority:2" json:"model"`
	InputTokens      string `gorm:"size:30;not null" json:"input_tokens"`
	OutputTokens     string `gorm:"size:30;not null" json:"output_tokens"`
	CacheReadTokens  string `gorm:"size:30;not null" json:"cache_read_tokens"`
	CacheWriteTokens string `gorm:"size:30;not null" json:"cache_write_tokens"`
	CostCNY          string `gorm:"type:decimal(30,8);not null" json:"cost_cny"`
}
type AGYDailyUsageJob struct {
	ID                     uint64    `gorm:"primaryKey"`
	VendorID               uint64    `gorm:"not null;uniqueIndex:idx_agy_daily_vendor_date"`
	UsageDate              string    `gorm:"size:10;not null;uniqueIndex:idx_agy_daily_vendor_date"`
	Status                 string    `gorm:"size:24;not null;index:idx_agy_daily_due,priority:1"`
	NextRunAt              time.Time `gorm:"not null;index:idx_agy_daily_due,priority:2"`
	Attempts               int       `gorm:"not null"`
	LeaseToken             string    `gorm:"size:64;not null"`
	LeaseUntil             *time.Time
	LastError              string `gorm:"size:255;not null"`
	AccountCount           int    `gorm:"not null"`
	ReviewCount            int    `gorm:"not null"`
	CreatedAt              time.Time
	UpdatedAt              time.Time
	FinishedAt             *time.Time
	OverviewState          string `gorm:"size:24;not null;default:'';index:idx_agy_overview_due"`
	OverviewStartedAt      *time.Time
	OverviewFinishedAt     *time.Time
	OverviewRunToken       string `gorm:"size:64;not null;default:''"`
	OverviewLeaseUntil     *time.Time
	OverviewError          string `gorm:"size:255;not null;default:''"`
	OverviewGeneratedViews int    `gorm:"not null;default:0"`
	OverviewFailedViews    int    `gorm:"not null;default:0"`
}

func (AGYAccountUsageDay) TableName() string   { return "agy_account_usage_days" }
func (AGYAccountDailyUsage) TableName() string { return "agy_account_daily_usages" }
func (AGYDailyUsageJob) TableName() string     { return "agy_daily_usage_jobs" }

// At 03:30 Beijing, yesterday becomes due. Before then, the previous day's
// schedule remains due. A bounded seven-day recovery also fills the initial UI.
func AGYDailyUsageDueDate(now time.Time) time.Time {
	local := now.In(agyDailyZone)
	midnight := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, agyDailyZone)
	if local.Hour() < 3 || (local.Hour() == 3 && local.Minute() < 30) {
		return midnight.AddDate(0, 0, -2)
	}
	return midnight.AddDate(0, 0, -1)
}
func (s *Store) EnsureAGYDailyUsageJobs(ctx context.Context, now time.Time) error {
	return s.EnsureAGYDailyUsageBackfill(ctx, now, 7)
}

// Backfill is an explicit bounded operation. Reads and ordinary startup never
// download or enqueue an unbounded history; normal recovery remains seven days.
func (s *Store) EnsureAGYDailyUsageBackfill(ctx context.Context, now time.Time, days int) error {
	if days < 1 || days > 30 {
		return validationErrorf("Choose between 1 and 30 days for AGY bill backfill.")
	}
	var vendor Vendor
	err := s.DB.WithContext(ctx).Where("code = ? AND enabled = ?", "tk-register-0", true).First(&vendor).Error
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	due := AGYDailyUsageDueDate(now)
	var existing []string
	if err = s.DB.WithContext(ctx).Model(&AGYDailyUsageJob{}).Where("vendor_id = ? AND usage_date BETWEEN ? AND ?", vendor.ID, due.AddDate(0, 0, 1-days).Format("2006-01-02"), due.Format("2006-01-02")).Pluck("usage_date", &existing).Error; err != nil {
		return err
	}
	present := map[string]bool{}
	for _, date := range existing {
		present[date] = true
	}
	// Most recent day first. Unique vendor/day keys make this safe on restart and
	// across replicas; no network operation or user request holds a DB transaction.
	for i := 0; i < days; i++ {
		date := due.AddDate(0, 0, -i).Format("2006-01-02")
		if present[date] {
			continue
		}
		row := AGYDailyUsageJob{VendorID: vendor.ID, UsageDate: date, Status: "queued", NextRunAt: now, CreatedAt: now, UpdatedAt: now}
		if err = s.DB.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
			return err
		}
	}
	return nil
}
func (s *Store) ClaimAGYDailyUsageJob(ctx context.Context, now time.Time, token string) (*AGYDailyUsageJob, error) {
	if len(token) < 16 || len(token) > 64 {
		return nil, errors.New("invalid worker lease")
	}
	q := s.DB.WithContext(ctx).Model(&AGYDailyUsageJob{}).Where("(status = ? AND next_run_at <= ?) OR (status = ? AND lease_until <= ?)", "queued", now, "running", now)
	var row AGYDailyUsageJob
	if err := q.Order("usage_date DESC").First(&row).Error; errors.Is(err, ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	until := now.Add(BillExportLeaseDuration)
	result := q.Where("id = ?", row.ID).Updates(map[string]any{"status": "running", "lease_token": token, "lease_until": until, "attempts": gorm.Expr("attempts + 1")})
	if result.Error != nil || result.RowsAffected != 1 {
		return nil, result.Error
	}
	row.Status = "running"
	row.LeaseToken = token
	row.LeaseUntil = &until
	row.Attempts++
	return &row, nil
}
func agyDailyClaim(tx *gorm.DB, id uint64, token string) *gorm.DB {
	return tx.Model(&AGYDailyUsageJob{}).Where("id = ? AND status = ? AND lease_token = ?", id, "running", token)
}
func agyDailyActiveClaim(tx *gorm.DB, job AGYDailyUsageJob, now time.Time) *gorm.DB {
	return agyDailyClaim(tx, job.ID, job.LeaseToken).Where("lease_until > ?", now)
}
func agyDailyUpdateResult(result *gorm.DB) error {
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrNotFound
	}
	return nil
}
func (s *Store) DeferAGYDailyUsage(ctx context.Context, job AGYDailyUsageJob, next time.Time, message string, cooldown bool) error {
	status := "queued"
	if !cooldown && job.Attempts >= 6 {
		status = "failed"
	}
	updates := map[string]any{"status": status, "next_run_at": next, "last_error": message, "lease_token": "", "lease_until": nil}
	if cooldown {
		updates["attempts"] = gorm.Expr("CASE WHEN attempts > 0 THEN attempts - 1 ELSE 0 END")
	}
	return agyDailyUpdateResult(agyDailyActiveClaim(s.DB.WithContext(ctx), job, time.Now().UTC()).Updates(updates))
}
func (s *Store) AGYDailyUsageTargets(ctx context.Context, vendorID uint64) ([]agybilling.Account, error) {
	var rows []struct {
		ID                         uint64
		Account, Plan, IdentityKey string
		PlatformAccountID          *string
	}
	err := s.DB.WithContext(ctx).Table("agy_synced_accounts AS a").Select(`a.id,a.account,a.plan,a.identity_key,COALESCE(NULLIF(a.platform_account_id,''),(SELECT NULLIF(s.platform_account_id,'') FROM agy_account_snapshots s WHERE s.account_id=a.id AND s.identity_key=a.identity_key AND s.platform_account_id IS NOT NULL AND s.platform_account_id<>'' ORDER BY s.collected_at DESC,s.id DESC LIMIT 1)) AS platform_account_id`).Where("a.vendor_id = ? AND a.current_submission_id IS NOT NULL", vendorID).Order("a.id").Limit(20001).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if len(rows) > 20000 {
		return nil, errors.New("daily account selection exceeds supported size")
	}
	out := make([]agybilling.Account, 0, len(rows))
	for _, r := range rows {
		id := ""
		if r.PlatformAccountID != nil {
			id = *r.PlatformAccountID
		}
		out = append(out, agybilling.Account{LocalAccountID: idString(r.ID), Account: r.Account, Plan: r.Plan, IdentityKey: r.IdentityKey, PlatformAccountID: id})
	}
	return out, nil
}
func (s *Store) SaveAGYDailyUsageAccount(ctx context.Context, job AGYDailyUsageJob, result agybilling.DailyAccount, now time.Time) error {
	accountID, err := ParseBusinessID(result.LocalAccountID)
	if err != nil {
		return err
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Fence the entire account-day commit against a worker losing its lease.
		var currentJob AGYDailyUsageJob
		if err := agyDailyActiveClaim(tx, job, now).Clauses(clause.Locking{Strength: "UPDATE"}).First(&currentJob).Error; err != nil {
			return err
		}
		if currentJob.VendorID != job.VendorID || currentJob.UsageDate != job.UsageDate {
			return ErrNotFound
		}
		var account AGYSyncedAccount
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND vendor_id = ? AND identity_key = ? AND current_submission_id IS NOT NULL", accountID, job.VendorID, result.IdentityKey).First(&account).Error; err != nil {
			return err
		}
		// The immutable download selection must still identify this same account.
		// A plan change does not affect bill ownership or the stable identity key.
		if NormalizeEmail(account.Account) != NormalizeEmail(result.Account) {
			return ErrNotFound
		}
		platform := ""
		if account.PlatformAccountID != nil {
			platform = strings.TrimSpace(*account.PlatformAccountID)
		}
		if platform == "" {
			var snap AGYAccountSnapshot
			err := tx.Select("platform_account_id").Where("account_id = ? AND identity_key = ? AND platform_account_id IS NOT NULL AND platform_account_id <> ''", account.ID, account.IdentityKey).Order("collected_at DESC, id DESC").First(&snap).Error
			if err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
			if err == nil && snap.PlatformAccountID != nil {
				platform = strings.TrimSpace(*snap.PlatformAccountID)
			}
		}
		if platform != strings.TrimSpace(result.PlatformAccountID) {
			return ErrNotFound
		}
		day := AGYAccountUsageDay{AccountID: accountID, IdentityKey: result.IdentityKey, UsageDate: job.UsageDate, LastAttemptAt: now}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&day).Error; err != nil {
			return err
		}
		if err := tx.Where("account_id = ? AND identity_key = ? AND usage_date = ?", accountID, result.IdentityKey, job.UsageDate).First(&day).Error; err != nil {
			return err
		}
		updates := map[string]any{"last_attempt_at": now, "last_error": result.Error}
		if result.Error == "" && day.LastSuccessAt == nil {
			// The first successful account-day is final. Retrying a partial job
			// never inserts or adds its successful rows a second time.
			rows := make([]AGYAccountDailyUsage, 0, len(result.Rows))
			for _, r := range result.Rows {
				rows = append(rows, AGYAccountDailyUsage{DayID: day.ID, Model: r.Model, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, CacheReadTokens: r.CacheReadTokens, CacheWriteTokens: r.CacheWriteTokens, CostCNY: r.CostCNY})
			}
			if len(rows) > 0 {
				if err := tx.CreateInBatches(&rows, 100).Error; err != nil {
					return err
				}
			}
			updates["last_success_at"] = now
			updates["email_mismatch"] = result.EmailMismatch
		}
		return tx.Model(&day).Updates(updates).Error
	})
}
func (s *Store) CompleteAGYDailyUsage(ctx context.Context, job AGYDailyUsageJob, count, review int, now time.Time) error {
	updates := map[string]any{"status": "succeeded", "lease_token": "", "lease_until": nil, "last_error": "", "account_count": count, "review_count": review, "finished_at": now}
	// Historical backfill does not rebuild every cached view for every old day.
	// A same-day collection retry must not retry an already failed summary build.
	if job.UsageDate == AGYDailyUsageDueDate(now).Format("2006-01-02") {
		updates["overview_state"] = gorm.Expr("CASE WHEN overview_state = '' THEN 'pending' ELSE overview_state END")
	}
	return agyDailyUpdateResult(agyDailyActiveClaim(s.DB.WithContext(ctx), job, now).Updates(updates))
}

type AGYDailyUsageRowDTO struct {
	UsageDate string `json:"date"`
	AGYAccountDailyUsage
	CostUSD float64 `json:"cost_usd"`
}
type AGYDailyUsageDayDTO struct {
	Date          string     `json:"date"`
	Status        string     `json:"status"`
	CollectedAt   *time.Time `json:"collected_at"`
	EmailMismatch bool       `json:"email_mismatch,omitempty"`
	Error         string     `json:"error,omitempty"`
}
type AGYDailyUsageDTO struct {
	UsageBillTotals
	StartDate      string                `json:"start_date"`
	EndDate        string                `json:"end_date"`
	Timezone       string                `json:"timezone"`
	CollectionTime string                `json:"collection_time"`
	Currency       string                `json:"currency"`
	ExchangeRate   float64               `json:"exchange_rate_cny_per_usd"`
	Rows           []AGYDailyUsageRowDTO `json:"rows"`
	Days           []AGYDailyUsageDayDTO `json:"days"`
}

func ValidateAGYDailyUsageRange(start, end string, now time.Time) error {
	a, e1 := time.ParseInLocation("2006-01-02", start, agyDailyZone)
	b, e2 := time.ParseInLocation("2006-01-02", end, agyDailyZone)
	local := now.In(agyDailyZone)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, agyDailyZone)
	if e1 != nil || e2 != nil || a.Format("2006-01-02") != start || b.Format("2006-01-02") != end || b.Before(a) || b.Sub(a) > 89*24*time.Hour || !b.Before(today) {
		return &ValidationError{Message: "Choose up to 90 complete days, ending no later than yesterday."}
	}
	return nil
}

// Caller must authorize the stable account ID before calling this method.
func (s *Store) AGYAccountDailyUsage(ctx context.Context, id uint64, start, end string) (AGYDailyUsageDTO, error) {
	var out AGYDailyUsageDTO
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		scoped := *s
		scoped.DB = tx
		var err error
		out, err = scoped.readAGYAccountDailyUsage(ctx, id, start, end)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: s.DB.Dialector.Name() != "sqlite"})
	return out, err
}

func (s *Store) readAGYAccountDailyUsage(ctx context.Context, id uint64, start, end string) (AGYDailyUsageDTO, error) {
	out := AGYDailyUsageDTO{StartDate: start, EndDate: end, Timezone: "Asia/Shanghai", CollectionTime: "03:30", Currency: "CNY", Rows: []AGYDailyUsageRowDTO{}, Days: []AGYDailyUsageDayDTO{}}
	var err error
	out.ExchangeRate, err = s.ExchangeRate(ctx)
	if err != nil {
		return out, err
	}
	var account AGYSyncedAccount
	if err = s.DB.WithContext(ctx).First(&account, id).Error; err != nil {
		return out, err
	}
	var days []AGYAccountUsageDay
	if err = s.DB.WithContext(ctx).Where("account_id = ? AND identity_key = ? AND usage_date BETWEEN ? AND ?", id, account.IdentityKey, start, end).Find(&days).Error; err != nil {
		return out, err
	}
	err = s.DB.WithContext(ctx).Table("agy_account_daily_usages AS u").
		Joins("JOIN agy_account_usage_days d ON d.id=u.day_id").
		Where("d.account_id = ? AND d.identity_key = ? AND d.usage_date BETWEEN ? AND ? AND d.last_success_at IS NOT NULL", id, account.IdentityKey, start, end).
		Select("u.*,d.usage_date").Order("d.usage_date DESC,u.model ASC").Limit(10001).Scan(&out.Rows).Error
	if err != nil {
		return out, err
	}
	if len(out.Rows) > 10000 {
		return out, fmt.Errorf("daily usage selection exceeds supported size")
	}
	costByDate := map[string]*big.Rat{}
	for _, row := range out.Rows {
		if err = addUsageCost(costByDate, row.UsageDate, row.CostCNY); err != nil {
			return out, err
		}
	}
	var jobs []AGYDailyUsageJob
	if err = s.DB.WithContext(ctx).Select("usage_date,status,last_error").Where("vendor_id = ? AND usage_date BETWEEN ? AND ?", account.VendorID, start, end).Find(&jobs).Error; err != nil {
		return out, err
	}
	byDay := map[string]AGYAccountUsageDay{}
	coverage := []OverviewDay{}
	byJob := map[string]AGYDailyUsageJob{}
	for _, d := range days {
		byDay[d.UsageDate] = d
	}
	for _, j := range jobs {
		byJob[j.UsageDate] = j
	}
	first, _ := time.ParseInLocation("2006-01-02", start, agyDailyZone)
	last, _ := time.ParseInLocation("2006-01-02", end, agyDailyZone)
	for date := first; !date.After(last); date = date.AddDate(0, 0, 1) {
		key := date.Format("2006-01-02")
		d := byDay[key]
		j := byJob[key]
		item := AGYDailyUsageDayDTO{Date: key, Status: "missing"}
		day := OverviewDay{Date: key, Expected: 1}
		available := d.LastSuccessAt != nil
		if available {
			day.Collected = 1
			item.Status = "complete"
			item.CollectedAt = d.LastSuccessAt
			item.EmailMismatch = d.EmailMismatch
		}
		coverage = append(coverage, day)
		if d.LastError != "" {
			item.Status = "failed"
			item.Error = d.LastError
			if available {
				item.Status = "stale"
			}
		} else if item.Status == "missing" && j.LastError != "" {
			item.Error = j.LastError
			item.Status = "failed"
		} else if item.Status == "missing" && (j.Status == "running" || j.Status == "queued") {
			item.Status = "pending"
		}
		out.Days = append(out.Days, item)
	}
	if err = out.setDailyCosts(costByDate, coverage, out.ExchangeRate); err != nil {
		return out, err
	}
	err = out.allocateModelCents()
	return out, err
}

func (out *AGYDailyUsageDTO) allocateModelCents() error {
	exchange, ok := new(big.Rat).SetString(strconv.FormatFloat(out.ExchangeRate, 'f', -1, 64))
	if !ok || exchange.Sign() <= 0 {
		return errors.New("invalid exchange rate")
	}
	byDate := map[string][]int{}
	for i, row := range out.Rows {
		byDate[row.UsageDate] = append(byDate[row.UsageDate], i)
	}
	for _, bill := range out.DailyCosts {
		indices := byDate[bill.Date]
		if len(indices) == 0 {
			continue
		}
		parts := make([]overviewMoneyPart, len(indices))
		for j, i := range indices {
			row := out.Rows[i]
			value, ok := new(big.Rat).SetString(row.CostCNY)
			if !ok {
				return errors.New("invalid model cost")
			}
			parts[j] = overviewMoneyPart{key: row.Model, amount: value.Mul(value.Quo(value, exchange), big.NewRat(100, 1))}
		}
		cents, err := allocateOverviewCents(parts, big.NewInt(bill.cents))
		if err != nil {
			return err
		}
		for j, i := range indices {
			out.Rows[i].CostUSD = float64(cents[j]) / 100
		}
	}
	return nil
}
