package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// AGY has one original bill dataset. These caches and refresh requests never
// share rows, publication state or queues with the Claude Overview worker.
type AGYOverviewSummary struct {
	ID       uint64 `gorm:"primaryKey"`
	UserID   uint64 `gorm:"not null;uniqueIndex:idx_agy_overview_user_view_period,priority:1"`
	ViewType string `gorm:"size:16;not null;uniqueIndex:idx_agy_overview_user_view_period,priority:2"`
	Period   string `gorm:"size:16;not null;uniqueIndex:idx_agy_overview_user_view_period,priority:3"`
	OverviewSummaryData
}

func (AGYOverviewSummary) TableName() string { return "agy_overview_summaries" }

type AGYOverviewRefreshRequest struct {
	UserID            uint64    `gorm:"primaryKey;autoIncrement:false"`
	VisibilityVersion uint64    `gorm:"not null"`
	RequestedAt       time.Time `gorm:"not null"`
	RetryAfter        time.Time `gorm:"not null;index"`
}

func (AGYOverviewRefreshRequest) TableName() string { return "agy_overview_refresh_requests" }

type AGYOverviewSummaryClaim struct {
	JobID uint64
	Token string
}

// Existing successful bills need one initial build, not a replay of every old
// daily job. Once initialized, restarts never requeue a failed or finished build.
func (s *Store) initializeAGYOverviewJobs(ctx context.Context) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var latest AGYDailyUsageJob
		err := tx.Where("status = ?", "succeeded").Order("usage_date DESC, id DESC").First(&latest).Error
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := tx.Model(&AGYDailyUsageJob{}).Where("status = ? AND overview_state = ? AND id <> ?", "succeeded", "", latest.ID).Update("overview_state", "skipped").Error; err != nil {
			return err
		}
		return tx.Model(&AGYDailyUsageJob{}).Where("id = ? AND status = ? AND overview_state = ?", latest.ID, "succeeded", "").Update("overview_state", "pending").Error
	})
}

func enqueueAGYOverviewRefresh(tx *gorm.DB, users []User, now time.Time) error {
	if len(users) == 0 {
		return nil
	}
	requests := make([]AGYOverviewRefreshRequest, 0, len(users))
	for _, user := range users {
		requests = append(requests, AGYOverviewRefreshRequest{UserID: user.ID, VisibilityVersion: user.VisibilityVersion, RequestedAt: now, RetryAfter: now})
	}
	return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "user_id"}}, DoUpdates: clause.AssignmentColumns([]string{"visibility_version", "requested_at", "retry_after"})}).Create(&requests).Error
}

// BuildAGYOverviewSummaries freezes all four presets in one read snapshot, then
// atomically publishes them after checking the owner version and daily claim.
// The payload holds decimal CNY and integer Token strings, never converted USD.
func (s *Store) BuildAGYOverviewSummaries(ctx context.Context, viewerID uint64, administrative bool, usageDate, batchID string, now time.Time, claims ...AGYOverviewSummaryClaim) error {
	started := time.Now()
	if viewerID == 0 || len(batchID) == 0 || len(batchID) > 64 || len(claims) > 1 {
		return errors.New("invalid AGY overview build identity")
	}
	if len(claims) == 1 && (claims[0].JobID == 0 || claims[0].Token == "") {
		return errors.New("invalid AGY overview build claim")
	}
	if err := ValidateOverviewRange(usageDate, usageDate, now); err != nil {
		return err
	}
	var records []AGYOverviewSummary
	var daily map[string]string
	view := overviewViewType(administrative)
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		scoped := *s
		scoped.DB = tx
		var user User
		if err := tx.Select("id", "role", "visibility_version").First(&user, viewerID).Error; err != nil {
			return err
		}
		if administrative && user.Role != "admin" {
			return ErrNotFound
		}
		scope, err := scoped.agyOverviewScope(ctx, viewerID, "all", administrative)
		if err != nil {
			return err
		}
		cutoff, _ := time.ParseInLocation("2006-01-02", usageDate, dailyZone)
		cutoff = cutoff.AddDate(0, 0, 1)
		var history agyOverviewDailyHistory
		if !administrative {
			history = make(agyOverviewDailyHistory)
		}
		all, err := scoped.aggregateAGYOverviewWithHistory(ctx, scope, "", "", true, cutoff, history)
		if err != nil {
			return err
		}
		if history != nil {
			if daily, err = history.encode(); err != nil {
				return err
			}
		}
		for _, period := range overviewSummaryPeriods {
			start, err := overviewPeriodStart(period, usageDate, all.EarliestDate)
			if err != nil {
				return err
			}
			out := all
			if period != "all_time" {
				out, err = scoped.aggregateAGYAccountsOverview(ctx, scope, start, usageDate, false, cutoff)
				if err != nil {
					return err
				}
			}
			payload := overviewSummaryPayload{Version: 1, EarliestDate: out.EarliestDate, LatestAccountData: out.LatestAccountData, Sources: []overviewSummarySource{}, Rows: []overviewSummaryUsage{}, ModelCosts: []overviewSummaryModelCost{}, Days: out.Days}
			for _, source := range out.Sources {
				payload.Sources = append(payload.Sources, overviewSummarySource{AccountSource: source.AccountSource, Total: source.Total, Statuses: source.Statuses, CostKnown: source.CostKnown, CollectedDays: source.CollectedDays, TotalCostDays: source.TotalCostDays})
			}
			for _, row := range out.Rows {
				payload.Rows = append(payload.Rows, overviewSummaryUsage{UsageDate: row.UsageDate, Model: row.Model, CostCNY: row.CostCNY, InputTokens: row.InputTokens, OutputTokens: row.OutputTokens, CacheReadTokens: row.CacheReadTokens, CacheWriteTokens: row.CacheWriteTokens})
			}
			for _, cost := range out.ModelCosts {
				payload.ModelCosts = append(payload.ModelCosts, overviewSummaryModelCost{SourceID: cost.SourceID, Model: cost.Model, CostCNY: cost.CostCNY})
			}
			encoded, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			records = append(records, AGYOverviewSummary{UserID: viewerID, ViewType: view, Period: period, OverviewSummaryData: OverviewSummaryData{VisibilityVersion: user.VisibilityVersion, StartDate: start, EndDate: usageDate, Timezone: "Asia/Shanghai", PayloadJSON: string(encoded), BatchID: batchID, AccountsAsOf: now.UTC()}})
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		publishedAt := now.Add(time.Since(started)).UTC()
		if len(claims) == 1 {
			var job AGYDailyUsageJob
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&job, claims[0].JobID).Error; err != nil {
				return err
			}
			if job.Status != "succeeded" || job.OverviewState != "running" || job.OverviewRunToken != claims[0].Token || job.OverviewLeaseUntil == nil || !job.OverviewLeaseUntil.After(publishedAt) || job.UsageDate != usageDate {
				return errors.New("AGY overview build claim is no longer active")
			}
		}
		var user User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "role", "visibility_version").First(&user, viewerID).Error; err != nil {
			return err
		}
		if administrative && user.Role != "admin" {
			return ErrNotFound
		}
		if !administrative && user.VisibilityVersion != records[0].VisibilityVersion {
			return ErrOverviewVisibilityChanged
		}
		var newer int64
		if err := tx.Model(&AGYOverviewSummary{}).Where("user_id = ? AND view_type = ? AND end_date > ?", viewerID, view, usageDate).Count(&newer).Error; err != nil {
			return err
		}
		if newer > 0 {
			return errors.New("a newer AGY overview summary is already published")
		}
		for i := range records {
			records[i].GeneratedAt = publishedAt
		}
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "user_id"}, {Name: "view_type"}, {Name: "period"}}, DoUpdates: clause.AssignmentColumns([]string{"visibility_version", "start_date", "end_date", "timezone", "payload_json", "batch_id", "generated_at", "accounts_as_of"})}).Create(&records).Error; err != nil {
			return err
		}
		if !administrative {
			if err := publishAGYOverviewDaily(tx, user, daily, publishedAt); err != nil {
				return err
			}
			return tx.Where("user_id = ? AND visibility_version = ?", viewerID, user.VisibilityVersion).Delete(&AGYOverviewRefreshRequest{}).Error
		}
		return nil
	})
}

// A read never starts collection or summary generation. Membership-invalid
// caches are unavailable until the separate AGY refresh request is processed.
func (s *Store) ReadAGYOverviewSummary(ctx context.Context, viewerID uint64, administrative bool, period string, now time.Time) (AccountsOverview, error) {
	end := now.In(dailyZone).AddDate(0, 0, -1).Format("2006-01-02")
	start, err := overviewPeriodStart(period, end, nil)
	if err != nil {
		return AccountsOverview{}, err
	}
	available := false
	out := AccountsOverview{StartDate: start, EndDate: end, Timezone: "Asia/Shanghai", CollectionTime: "03:30", SummaryAvailable: &available, SummaryPeriod: period, Sources: []OverviewSource{}, Rows: []DailyUsageRowDTO{}, ModelCosts: []OverviewModelCost{}, Days: []OverviewDay{}}
	out.ExchangeRate, err = s.ExchangeRate(ctx)
	if err != nil {
		return out, err
	}
	var saved AGYOverviewSummary
	query := s.DB.WithContext(ctx).Where("user_id = ? AND view_type = ? AND period = ?", viewerID, overviewViewType(administrative), period)
	if administrative {
		query = query.Where("EXISTS (SELECT 1 FROM users WHERE users.id = ? AND users.role = ?)", viewerID, "admin")
	} else {
		query = query.Where("EXISTS (SELECT 1 FROM users WHERE users.id = ? AND users.visibility_version = agy_overview_summaries.visibility_version)", viewerID)
	}
	err = query.First(&saved).Error
	if errors.Is(err, ErrNotFound) {
		if !administrative {
			var count int64
			if err := s.DB.WithContext(ctx).Model(&AGYOverviewRefreshRequest{}).Where("user_id = ?", viewerID).Count(&count).Error; err != nil {
				return out, err
			}
			out.SummaryRefreshing = count > 0
		}
		return out, nil
	}
	if err != nil {
		return out, err
	}
	var payload overviewSummaryPayload
	if err := json.Unmarshal([]byte(saved.PayloadJSON), &payload); err != nil {
		return out, err
	}
	if payload.Version != 1 {
		return out, fmt.Errorf("unsupported AGY overview summary version %d", payload.Version)
	}
	available = true
	out.SummaryGeneratedAt = &saved.GeneratedAt
	out.StartDate, out.EndDate, out.Timezone = saved.StartDate, saved.EndDate, saved.Timezone
	out.EarliestDate, out.LatestAccountData = payload.EarliestDate, payload.LatestAccountData
	for _, source := range payload.Sources {
		statuses := source.Statuses
		if statuses == nil {
			statuses = map[string]int64{}
		}
		out.Sources = append(out.Sources, OverviewSource{AccountSource: source.AccountSource, Total: source.Total, Statuses: statuses, CostKnown: source.CostKnown, CollectedDays: source.CollectedDays, TotalCostDays: source.TotalCostDays})
	}
	if err := out.assignOverviewModels(payload.Rows, payload.ModelCosts); err != nil {
		return out, err
	}
	out.Days = payload.Days
	if err := out.setModelBillTotals(); err != nil {
		return out, err
	}
	err = ProjectOverviewBilling(&out)
	return out, err
}
