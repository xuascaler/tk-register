package core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func agySummaryFixture(t *testing.T) (*Store, User, AGYSyncedAccount, *AGYDailyUsageJob, time.Time) {
	t.Helper()
	s, owner, account, job, now := agyDailyFixture(t)
	if err := s.DB.Model(&owner).Updates(map[string]any{"role": "admin", "is_super_admin": true}).Error; err != nil {
		t.Fatal(err)
	}
	owner.Role, owner.IsSuperAdmin = "admin", true
	if err := s.PatchSettings(context.Background(), map[string]string{"exchange_rate_cny_per_usd": "7.25"}, owner.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveAGYDailyUsageAccount(context.Background(), *job, agyDailyResult(account), now); err != nil {
		t.Fatal(err)
	}
	// A bill from before this account's TK creation must remain in All time.
	date, _ := time.Parse("2006-01-02", job.UsageDate)
	day := AGYAccountUsageDay{AccountID: account.ID, IdentityKey: account.IdentityKey, UsageDate: date.AddDate(0, 0, -90).Format("2006-01-02"), LastSuccessAt: &now, LastAttemptAt: now}
	if err := s.DB.Create(&day).Error; err != nil {
		t.Fatal(err)
	}
	line := AGYAccountDailyUsage{DayID: day.ID, Model: "gemini-test", CostCNY: "72.50000001", InputTokens: "9007199254740993", OutputTokens: "20", CacheReadTokens: "30", CacheWriteTokens: "40"}
	if err := s.DB.Create(&line).Error; err != nil {
		t.Fatal(err)
	}
	return s, owner, account, job, now
}

func readAGYSummary(t *testing.T, s *Store, id uint64, admin bool, period string, now time.Time) AccountsOverview {
	t.Helper()
	out, err := s.ReadAGYOverviewSummary(context.Background(), id, admin, period, now)
	if err != nil || out.SummaryAvailable == nil || !*out.SummaryAvailable {
		t.Fatal("summary unavailable", out, err)
	}
	return out
}

func TestAGYOverviewSummariesKeepExactBillsAndIndependentTables(t *testing.T) {
	s, owner, _, job, now := agySummaryFixture(t)
	db, _ := s.DB.DB()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, admin := range []bool{false, true} {
		if err := s.BuildAGYOverviewSummaries(ctx, owner.ID, admin, job.UsageDate, "agy-batch", now); err != nil {
			t.Fatal(err)
		}
	}
	var records []AGYOverviewSummary
	if err := s.DB.Find(&records).Error; err != nil || len(records) != 8 {
		t.Fatal(len(records), err)
	}
	for _, record := range records {
		if strings.Contains(record.PayloadJSON, "cost_usd") || strings.Contains(record.PayloadJSON, "exchange_rate") || record.BatchID != "agy-batch" {
			t.Fatal("summary persisted converted amount or wrong batch", record)
		}
	}
	all := readAGYSummary(t, s, owner.ID, false, "all_time", now)
	if all.TotalCostUSD == nil || *all.TotalCostUSD != 20 || len(all.Rows) != 2 || all.Rows[0].InputTokens != "9007199254740993" || all.CollectionTime != "03:30" {
		t.Fatalf("incorrect exact history or total: %+v", all)
	}
	day := readAGYSummary(t, s, owner.ID, false, "day", now)
	if day.TotalCostUSD == nil || *day.TotalCostUSD != 10 || len(day.Rows) != 1 {
		t.Fatal("incorrect day bill", day)
	}
	if err := s.PatchSettings(ctx, map[string]string{"exchange_rate_cny_per_usd": "14.5"}, owner.ID); err != nil {
		t.Fatal(err)
	}
	converted := readAGYSummary(t, s, owner.ID, false, "day", now)
	if converted.TotalCostUSD == nil || *converted.TotalCostUSD != 5 {
		t.Fatal("cached amount did not follow current rate", converted)
	}
	for _, table := range []any{&OverviewSummary{}, &OverviewSummaryModified{}} {
		var count int64
		if err := s.DB.Model(table).Count(&count).Error; err != nil || count != 0 {
			t.Fatal("AGY wrote Claude overview", count, err)
		}
	}
}

func TestAGYOverviewSummaryMissingZeroAndVisibilityRefresh(t *testing.T) {
	s, owner, account, job, now := agySummaryFixture(t)
	ctx := context.Background()
	missing, err := s.ReadAGYOverviewSummary(ctx, owner.ID, false, "week", now)
	if err != nil || missing.SummaryAvailable == nil || *missing.SummaryAvailable || missing.SummaryRefreshing || missing.TotalCostUSD != nil {
		t.Fatal("missing summary fabricated data", missing, err)
	}
	if err := s.DB.Where("day_id IN (?)", s.DB.Model(&AGYAccountUsageDay{}).Select("id").Where("account_id = ? AND usage_date = ?", account.ID, job.UsageDate)).Delete(&AGYAccountDailyUsage{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.BuildAGYOverviewSummaries(ctx, owner.ID, false, job.UsageDate, "zero-batch", now); err != nil {
		t.Fatal(err)
	}
	zero := readAGYSummary(t, s, owner.ID, false, "day", now)
	if zero.TotalCostUSD == nil || *zero.TotalCostUSD != 0 || len(zero.Rows) != 0 || zero.Days[0].Collected != 1 {
		t.Fatal("successful empty bill is not zero", zero)
	}
	hierarchyChild(t, s, owner, "agy-summary-new-member@example.com")
	var agyRequests, claudeRequests int64
	s.DB.Model(&AGYOverviewRefreshRequest{}).Where("user_id = ?", owner.ID).Count(&agyRequests)
	s.DB.Model(&OverviewRefreshRequest{}).Where("user_id = ?", owner.ID).Count(&claudeRequests)
	if agyRequests != 1 || claudeRequests != 1 {
		t.Fatal("membership must enqueue two independent refresh requests", agyRequests, claudeRequests)
	}
	stale, err := s.ReadAGYOverviewSummary(ctx, owner.ID, false, "day", now)
	if err != nil || stale.SummaryAvailable == nil || *stale.SummaryAvailable || !stale.SummaryRefreshing || len(stale.Rows) != 0 {
		t.Fatal("membership-invalid cache leaked", stale, err)
	}
	if err := s.BuildAGYOverviewSummaries(ctx, owner.ID, false, job.UsageDate, "member-batch", now); err != nil {
		t.Fatal(err)
	}
	s.DB.Model(&AGYOverviewRefreshRequest{}).Where("user_id = ?", owner.ID).Count(&agyRequests)
	s.DB.Model(&OverviewRefreshRequest{}).Where("user_id = ?", owner.ID).Count(&claudeRequests)
	if agyRequests != 0 || claudeRequests != 1 {
		t.Fatal("AGY consumed Claude's independent request", agyRequests, claudeRequests)
	}
}

func TestAGYOverviewPublicationFencesExpiredAndChangedClaims(t *testing.T) {
	s, owner, _, job, now := agySummaryFixture(t)
	ctx := context.Background()
	if err := s.BuildAGYOverviewSummaries(ctx, owner.ID, false, job.UsageDate, "old-good", now); err != nil {
		t.Fatal(err)
	}
	expired := now.Add(-time.Second)
	if err := s.DB.Model(job).Updates(map[string]any{"status": "succeeded", "overview_state": "running", "overview_run_token": "new-token", "overview_lease_until": expired}).Error; err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"old-token", "new-token"} {
		if err := s.BuildAGYOverviewSummaries(ctx, owner.ID, false, job.UsageDate, "stale-batch", now, AGYOverviewSummaryClaim{JobID: job.ID, Token: token}); err == nil {
			t.Fatal("expired or superseded claim published", token)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.BuildAGYOverviewSummaries(cancelled, owner.ID, false, job.UsageDate, "cancelled", now); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled build accepted", err)
	}
	var count int64
	if err := s.DB.Model(&AGYOverviewSummary{}).Where("batch_id = ?", "old-good").Count(&count).Error; err != nil || count != 4 {
		t.Fatal("failed batch partly replaced successful presets", count, err)
	}
	// An interrupted batch insert must retain every previous preset atomically.
	callback := "test:agy_summary_visibility"
	defer s.DB.Callback().Create().Remove(callback)
	if err := s.DB.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "agy_overview_summaries" {
			tx.AddError(errors.New("simulated insert interruption"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.BuildAGYOverviewSummaries(ctx, owner.ID, false, job.UsageDate, "interrupted", now); err == nil {
		t.Fatal("interrupted publication succeeded")
	}
	s.DB.Model(&AGYOverviewSummary{}).Where("batch_id = ?", "old-good").Count(&count)
	if count != 4 {
		t.Fatal("interrupted insert replaced saved batch", count)
	}
}

func TestAGYOverviewBootstrapQueuesOnlyLatestSuccessfulLegacyJob(t *testing.T) {
	s := testStore(t)
	jobs := []AGYDailyUsageJob{{VendorID: 1, UsageDate: "2026-01-01", Status: "succeeded"}, {VendorID: 1, UsageDate: "2026-01-02", Status: "succeeded"}, {VendorID: 1, UsageDate: "2026-01-03", Status: "running"}}
	if err := s.DB.Create(&jobs).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.initializeAGYOverviewJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Order("usage_date").Find(&jobs).Error; err != nil {
		t.Fatal(err)
	}
	if jobs[0].OverviewState != "skipped" || jobs[1].OverviewState != "pending" || jobs[2].OverviewState != "" {
		t.Fatal("incorrect legacy summary bootstrap", jobs)
	}
	s.DB.Model(&jobs[1]).Update("overview_state", "failed")
	if err := s.initializeAGYOverviewJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.DB.First(&jobs[1], jobs[1].ID)
	if jobs[1].OverviewState != "failed" {
		t.Fatal("restart retried failed summary")
	}
}
