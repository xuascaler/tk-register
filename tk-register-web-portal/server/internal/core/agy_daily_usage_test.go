package core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"goapi-tk-register/server/internal/agybilling"
	"gorm.io/gorm"
)

func agyDailyFixture(t *testing.T) (*Store, User, AGYSyncedAccount, *AGYDailyUsageJob, time.Time) {
	t.Helper()
	s := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	owner := User{Email: "agy-daily-owner@example.com", PasswordHash: "hash", Role: "member", Status: "active", EmailVerifiedAt: now}
	if err := s.CreateUser(ctx, &owner); err != nil {
		t.Fatal(err)
	}
	agyAccountFixtureSubmission(t, s, owner, "agy-daily@example.com", "860001", "accepted", now.Add(-60*24*time.Hour))
	account := agyOnlyAccount(t, s, owner)
	platform := "41253"
	if err := s.DB.Model(&account).Update("platform_account_id", platform).Error; err != nil {
		t.Fatal(err)
	}
	account.PlatformAccountID = &platform
	if err := s.EnsureAGYDailyUsageJobs(ctx, now); err != nil {
		t.Fatal(err)
	}
	job, err := s.ClaimAGYDailyUsageJob(ctx, now, strings.Repeat("a", 32))
	if err != nil || job == nil {
		t.Fatal(job, err)
	}
	return s, owner, account, job, now
}

func agyDailyResult(account AGYSyncedAccount) agybilling.DailyAccount {
	platform := ""
	if account.PlatformAccountID != nil {
		platform = *account.PlatformAccountID
	}
	return agybilling.DailyAccount{LocalAccountID: idString(account.ID), IdentityKey: account.IdentityKey, Account: account.Account, PlatformAccountID: platform, Rows: []agybilling.DailyRow{{Model: "gemini-test", InputTokens: "9007199254740993", OutputTokens: "20", CacheReadTokens: "30", CacheWriteTokens: "40", CostCNY: "72.50000000"}}}
}

func TestAGYDailyUsageScheduleBackfillAndLeaseFencing(t *testing.T) {
	for _, tc := range []struct{ utc, date string }{{"2026-11-14T19:29:59Z", "2026-11-13"}, {"2026-11-14T19:30:00Z", "2026-11-14"}, {"2026-12-31T19:30:00Z", "2026-12-31"}} {
		now, _ := time.Parse(time.RFC3339, tc.utc)
		if got := AGYDailyUsageDueDate(now).Format("2006-01-02"); got != tc.date {
			t.Fatal(got, tc)
		}
	}
	s, _, account, job, now := agyDailyFixture(t)
	ctx := context.Background()
	if err := s.EnsureAGYDailyUsageJobs(ctx, now); err != nil {
		t.Fatal(err)
	}
	var count int64
	s.DB.Model(&AGYDailyUsageJob{}).Count(&count)
	if count != 7 {
		t.Fatal("normal recovery should create seven unique jobs", count)
	}
	if job.LeaseUntil == nil || job.LeaseUntil.Sub(now) != 20*time.Minute {
		t.Fatal("incorrect AGY task lease", job.LeaseUntil)
	}
	if err := s.EnsureAGYDailyUsageBackfill(ctx, now, 30); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureAGYDailyUsageBackfill(ctx, now, 30); err != nil {
		t.Fatal(err)
	}
	s.DB.Model(&AGYDailyUsageJob{}).Count(&count)
	if count != 30 {
		t.Fatal("backfill did not preserve existing jobs", count)
	}
	if err := s.EnsureAGYDailyUsageBackfill(ctx, now, 31); err == nil {
		t.Fatal("unbounded backfill accepted")
	}
	s.DB.Model(&DailyUsageJob{}).Count(&count)
	if count != 0 {
		t.Fatal("AGY scheduling modified Claude jobs")
	}
	before, err := s.ClaimAGYDailyUsageJob(ctx, now.Add(20*time.Minute-time.Second), strings.Repeat("b", 32))
	if err != nil || (before != nil && before.ID == job.ID) {
		t.Fatal("active job reclaimed", before, err)
	}
	expired := now.Add(20 * time.Minute)
	if err = s.SaveAGYDailyUsageAccount(ctx, *job, agyDailyResult(account), expired); !errors.Is(err, ErrNotFound) {
		t.Fatal("expired worker saved account bill", err)
	}
	if err = s.CompleteAGYDailyUsage(ctx, *job, 1, 0, expired); !errors.Is(err, ErrNotFound) {
		t.Fatal("expired worker completed job", err)
	}
	newer, err := s.ClaimAGYDailyUsageJob(ctx, expired, strings.Repeat("c", 32))
	if err != nil || newer == nil || newer.ID != job.ID {
		t.Fatal("expired task not recovered", newer, err)
	}
	if err = s.CompleteAGYDailyUsage(ctx, *job, 1, 0, expired.Add(time.Second)); !errors.Is(err, ErrNotFound) {
		t.Fatal("stale token completed newer job", err)
	}
	if err = s.DeferAGYDailyUsage(ctx, *job, now.Add(time.Hour), "Old task error", false); !errors.Is(err, ErrNotFound) {
		t.Fatal("stale token deferred newer job", err)
	}
	if err = s.DeferAGYDailyUsage(ctx, *newer, now.Add(time.Hour), "Waiting for supplier", true); err != nil {
		t.Fatal(err)
	}
	var saved AGYDailyUsageJob
	s.DB.First(&saved, job.ID)
	if saved.Status != "queued" || saved.Attempts != 1 || saved.LeaseToken != "" {
		t.Fatal("cooldown counted as failed attempt", saved)
	}
}

func TestAGYDailyUsageExactValuesRetryZeroAndIsolation(t *testing.T) {
	s, owner, account, job, now := agyDailyFixture(t)
	ctx := context.Background()
	if err := s.PatchSettings(ctx, map[string]string{"exchange_rate_cny_per_usd": "7.25"}, owner.ID); err != nil {
		t.Fatal(err)
	}
	result := agyDailyResult(account)
	for i := 0; i < 2; i++ {
		// The warning belongs to the first successful bill, even after a clean retry.
		result.EmailMismatch = i == 0
		if err := s.SaveAGYDailyUsageAccount(ctx, *job, result, now); err != nil {
			t.Fatal(err)
		}
	}
	date := job.UsageDate
	out, err := s.AGYAccountDailyUsage(WithModelUsageSource(ctx, "modified"), account.ID, date, date)
	if err != nil {
		t.Fatal(err)
	}
	if out.CollectionTime != "03:30" || out.ModelUsageSource != "" || len(out.Rows) != 1 || out.Rows[0].InputTokens != "9007199254740993" || out.Rows[0].CostUSD != 10 || out.TotalCostUSD == nil || *out.TotalCostUSD != 10 || out.Days[0].Status != "complete" {
		t.Fatalf("incorrect unadjusted AGY bill: %+v", out)
	}
	for _, model := range []any{&AccountUsageDay{}, &AccountDailyUsage{}, &AccountDailyUsageModified{}, &AccountDailyFableRatio{}} {
		var count int64
		if err = s.DB.Model(model).Count(&count).Error; err != nil || count != 0 {
			t.Fatal("AGY touched Claude billing tables", model, count, err)
		}
	}
	result.Error = "Multiple local accounts share this platform account ID."
	result.Rows = nil
	if err = s.SaveAGYDailyUsageAccount(ctx, *job, result, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	out, err = s.AGYAccountDailyUsage(ctx, account.ID, date, date)
	if err != nil || !out.Days[0].EmailMismatch || out.Days[0].Status != "stale" || len(out.Rows) != 1 || out.TotalCostUSD == nil || *out.TotalCostUSD != 10 {
		t.Fatal("failure erased successful bill", out, err)
	}
	result.Error = ""
	if err = s.SaveAGYDailyUsageAccount(ctx, *job, result, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	out, err = s.AGYAccountDailyUsage(ctx, account.ID, date, date)
	if err != nil || !out.Days[0].EmailMismatch || out.Days[0].Status != "complete" || len(out.Rows) != 1 {
		t.Fatal("later empty bill revised successful day", out, err)
	}
	if err = s.CompleteAGYDailyUsage(ctx, *job, 1, 0, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	emptyJob, err := s.ClaimAGYDailyUsageJob(ctx, now.Add(3*time.Second), strings.Repeat("d", 32))
	if err != nil || emptyJob == nil {
		t.Fatal(err)
	}
	if err = s.SaveAGYDailyUsageAccount(ctx, *emptyJob, result, now.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	out, err = s.AGYAccountDailyUsage(ctx, account.ID, emptyJob.UsageDate, emptyJob.UsageDate)
	if err != nil || len(out.Rows) != 0 || out.Days[0].Status != "complete" || out.TotalCostUSD == nil || *out.TotalCostUSD != 0 {
		t.Fatal("known empty bill did not preserve zero", out, err)
	}
	first, _ := time.Parse("2006-01-02", emptyJob.UsageDate)
	missing := first.AddDate(0, 0, -1).Format("2006-01-02")
	out, err = s.AGYAccountDailyUsage(ctx, account.ID, missing, missing)
	if err != nil || out.TotalCostUSD != nil || out.Days[0].CollectedAt != nil {
		t.Fatal("uncollected day displayed as zero", out, err)
	}
}

func TestAGYDailyUsageMappingIdentityAndAtomicity(t *testing.T) {
	s, _, account, job, now := agyDailyFixture(t)
	ctx := context.Background()
	result := agyDailyResult(account)
	if err := s.DB.Callback().Create().Before("gorm:create").Register("agy_daily_write_fail", func(tx *gorm.DB) {
		if tx.Statement.Table == "agy_account_daily_usages" {
			tx.AddError(errors.New("simulated write failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveAGYDailyUsageAccount(ctx, *job, result, now); err == nil {
		t.Fatal("write failure ignored")
	}
	s.DB.Callback().Create().Remove("agy_daily_write_fail")
	var count int64
	s.DB.Model(&AGYAccountUsageDay{}).Count(&count)
	if count != 0 {
		t.Fatal("partially successful account day committed")
	}
	if err := s.DB.Model(&account).Update("plan", "agy/ultra").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.SaveAGYDailyUsageAccount(ctx, *job, result, now); err != nil {
		t.Fatal("plan change incorrectly changed billing identity", err)
	}
	if err := s.DB.Model(&account).Update("platform_account_id", "41254").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.SaveAGYDailyUsageAccount(ctx, *job, result, now); !errors.Is(err, ErrNotFound) {
		t.Fatal("stale platform mapping saved", err)
	}
	if err := s.DB.Model(&account).Updates(map[string]any{"platform_account_id": "41253", "account": "other@example.com"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.SaveAGYDailyUsageAccount(ctx, *job, result, now); !errors.Is(err, ErrNotFound) {
		t.Fatal("stale account email saved", err)
	}
	if err := s.DB.Model(&account).Updates(map[string]any{"account": account.Account, "identity_key": "replacement-identity"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.SaveAGYDailyUsageAccount(ctx, *job, result, now); !errors.Is(err, ErrNotFound) {
		t.Fatal("old lifetime bill written", err)
	}
	out, err := s.AGYAccountDailyUsage(ctx, account.ID, job.UsageDate, job.UsageDate)
	if err != nil || len(out.Rows) != 0 || out.TotalCostUSD != nil {
		t.Fatal("old identity inherited", out, err)
	}
}

func TestAGYDailyUsageTargetSnapshotFallbackAndReview(t *testing.T) {
	s, _, account, job, now := agyDailyFixture(t)
	ctx := context.Background()
	platform := *account.PlatformAccountID
	if err := s.DB.Model(&account).Update("platform_account_id", nil).Error; err != nil {
		t.Fatal(err)
	}
	account.PlatformAccountID = &platform
	snap := AGYAccountSnapshot{AccountID: account.ID, IdentityKey: account.IdentityKey, SnapshotDate: job.UsageDate, CollectedAt: now, DataSource: "website", AccountSnapshotValues: AccountSnapshotValues{PlatformAccountID: account.PlatformAccountID}}
	if err := s.DB.Create(&snap).Error; err != nil {
		t.Fatal(err)
	}
	targets, err := s.AGYDailyUsageTargets(ctx, account.VendorID)
	if err != nil || len(targets) != 1 || targets[0].PlatformAccountID != *account.PlatformAccountID {
		t.Fatal("snapshot platform mapping not resolved", targets, err)
	}
	result := agyDailyResult(account)
	result.Error = "The AGY bill account mapping could not be verified."
	result.Rows = nil
	if err = s.SaveAGYDailyUsageAccount(ctx, *job, result, now); err != nil {
		t.Fatal(err)
	}
	out, err := s.AGYAccountDailyUsage(ctx, account.ID, job.UsageDate, job.UsageDate)
	if err != nil || out.TotalCostUSD != nil || out.Days[0].Status != "failed" || out.Days[0].Error == "" {
		t.Fatal("mapping failure became zero usage", out, err)
	}
	result = agyDailyResult(account)
	if err = s.SaveAGYDailyUsageAccount(ctx, *job, result, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	out, err = s.AGYAccountDailyUsage(ctx, account.ID, job.UsageDate, job.UsageDate)
	if err != nil || out.TotalCostUSD == nil || out.Days[0].Status != "complete" {
		t.Fatal("failed account-day could not recover", out, err)
	}
}
