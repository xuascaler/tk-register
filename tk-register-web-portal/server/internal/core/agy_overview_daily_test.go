package core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func readPersonalAGYDate(t *testing.T, s *Store, viewerID uint64, sources, date string, now time.Time) AccountsOverview {
	t.Helper()
	out, err := s.ReadAGYOverviewDailySummary(context.Background(), viewerID, sources, date, now)
	if err != nil || out.SummaryAvailable == nil || !*out.SummaryAvailable || out.SummaryPeriod != "date" ||
		out.StartDate != date || out.EndDate != date || len(out.Days) != 1 || out.Days[0].Date != date ||
		len(out.DailyCosts) != 1 || out.DailyCosts[0].Date != date || out.Timezone != "Asia/Shanghai" || out.CollectionTime != "03:30" {
		t.Fatalf("unexpected daily cache result for %s: %+v %v", date, out, err)
	}
	return out
}

func TestAGYOverviewDailyCacheOnlyExactSourcesAndCurrentStatus(t *testing.T) {
	ctx := context.Background()
	s, owner, _, job, now := agySummaryFixture(t)
	b := hierarchyChild(t, s, owner, "agy-date-b@example.com")
	c := hierarchyChild(t, s, b, "agy-date-c@example.com")
	cutoff, _ := time.Parse("2006-01-02", job.UsageDate)
	date := cutoff.AddDate(0, 0, -90).Format("2006-01-02")
	for _, member := range []User{b, c} {
		agyAccountFixtureSubmission(t, s, member, "agy-date-"+idString(member.ID)+"@example.com", idString(member.ID+400), "accepted", now)
		account := agyOnlyAccount(t, s, member)
		if err := s.DB.Model(&account).Updates(map[string]any{"snapshot_status": "active", "last_success_at": now}).Error; err != nil {
			t.Fatal(err)
		}
		day := AGYAccountUsageDay{AccountID: account.ID, IdentityKey: account.IdentityKey, UsageDate: date, LastSuccessAt: &now, LastAttemptAt: now}
		if err := s.DB.Create(&day).Error; err != nil {
			t.Fatal(err)
		}
		line := AGYAccountDailyUsage{DayID: day.ID, Model: "gemini-test", CostCNY: "36.25", InputTokens: "9007199254740993", OutputTokens: "2", CacheReadTokens: "3", CacheWriteTokens: "4"}
		if err := s.DB.Create(&line).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.BuildAGYOverviewSummaries(ctx, owner.ID, true, job.UsageDate, "admin", now); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := s.DB.Model(&AGYOverviewDailySummary{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("admin build wrote personal history", count, err)
	}
	if err := s.BuildAGYOverviewSummaries(ctx, owner.ID, false, job.UsageDate, "personal", now); err != nil {
		t.Fatal(err)
	}
	// No live lookup or fallback to a bill scan is allowed on any date, even
	// with a source selection, a missing date or a changed exchange rate.
	if err := s.DB.Migrator().DropTable(&AGYAccountDailyUsage{}, &AGYAccountUsageDay{}, &AGYSyncedAccount{}); err != nil {
		t.Fatal(err)
	}
	all := readPersonalAGYDate(t, s, owner.ID, "all", date, now)
	if len(all.Sources) != 2 || len(all.Rows) != 1 || len(all.ModelCosts) != 2 || all.Days[0].Collected != 3 || all.Days[0].Expected != 3 ||
		all.Rows[0].CostCNY != "145.00000001" || all.Rows[0].InputTokens != "27021597764222979" || all.TotalCostUSD == nil || *all.TotalCostUSD != 20 {
		t.Fatalf("unexpected exact daily aggregation: %+v", all)
	}
	if err := s.PatchSettings(ctx, map[string]string{"exchange_rate_cny_per_usd": "14.5"}, owner.ID); err != nil {
		t.Fatal(err)
	}
	child := readPersonalAGYDate(t, s, owner.ID, idString(b.ID), date, now)
	if len(child.Sources) != 1 || child.Sources[0].ID != idString(b.ID) || child.Sources[0].Total != 2 || child.Sources[0].Statuses["active"] != 2 ||
		child.Sources[0].CostKnown != 2 || child.Days[0].Collected != 2 || child.Days[0].Expected != 2 || len(child.ModelCosts) != 1 || len(child.Rows) != 1 ||
		child.Rows[0].InputTokens != "18014398509481986" || child.Rows[0].OutputTokens != "4" || child.Rows[0].CacheReadTokens != "6" || child.Rows[0].CacheWriteTokens != "8" ||
		child.TotalCostUSD == nil || *child.TotalCostUSD != 5 || child.Rows[0].CostUSD != 5 || child.ModelCosts[0].CostUSD != 5 {
		t.Fatalf("incorrect direct member roll-up, precise counters or conversion: %+v", child)
	}
	if _, err := s.ReadAGYOverviewDailySummary(ctx, owner.ID, idString(c.ID), date, now); err == nil {
		t.Fatal("non-direct member accepted as a source")
	}
	missing := readPersonalAGYDate(t, s, owner.ID, idString(b.ID), job.UsageDate, now)
	if missing.TotalCostUSD != nil || missing.Days[0].Collected != 0 || missing.Days[0].Expected != 2 || len(missing.Sources) != 1 || missing.Sources[0].Statuses["active"] != 2 || missing.Sources[0].CostUSD != nil {
		t.Fatal("a source without any bill lost status or inherited other costs", missing)
	}
	none := readPersonalAGYDate(t, s, owner.ID, "none", date, now)
	if len(none.Sources)+len(none.ModelCosts)+len(none.Rows) != 0 || none.TotalCostUSD != nil || none.Days[0].Collected != 0 {
		t.Fatal("empty selection leaked bill", none)
	}
}

func TestAGYOverviewDailyMissingZeroVisibilityAndDateValidation(t *testing.T) {
	ctx := context.Background()
	s, owner, account, job, now := agySummaryFixture(t)
	cutoff, _ := time.Parse("2006-01-02", job.UsageDate)
	day := AGYAccountUsageDay{AccountID: account.ID, IdentityKey: account.IdentityKey, UsageDate: cutoff.AddDate(0, 0, -1).Format("2006-01-02"), LastSuccessAt: &now, LastAttemptAt: now}
	if err := s.DB.Create(&day).Error; err != nil {
		t.Fatal(err)
	}
	unavailable := func(refreshing bool) {
		t.Helper()
		out, err := s.ReadAGYOverviewDailySummary(ctx, owner.ID, "myself", day.UsageDate, now)
		if err != nil || out.SummaryAvailable == nil || *out.SummaryAvailable || out.SummaryRefreshing != refreshing || len(out.Sources)+len(out.Rows)+len(out.Days) != 0 || out.TotalCostUSD != nil {
			t.Fatal("unpublished or stale data disclosed", out, err)
		}
	}
	unavailable(false)
	build := func() {
		t.Helper()
		if err := s.BuildAGYOverviewSummaries(ctx, owner.ID, false, job.UsageDate, "daily", now); err != nil {
			t.Fatal(err)
		}
	}
	build()
	zero := readPersonalAGYDate(t, s, owner.ID, "myself", day.UsageDate, now)
	if zero.Days[0].Collected != 1 || zero.Days[0].Status != "complete" || zero.TotalCostUSD == nil || *zero.TotalCostUSD != 0 || zero.Sources[0].CostUSD == nil || *zero.Sources[0].CostUSD != 0 || len(zero.Rows) != 0 {
		t.Fatal("successful empty bill not preserved", zero)
	}
	missing := readPersonalAGYDate(t, s, owner.ID, "myself", "1970-01-01", now)
	if missing.TotalCostUSD != nil || missing.Days[0].Collected != 0 || missing.Days[0].Status != "missing" || len(missing.Sources) != 1 || missing.Sources[0].Total != 1 || missing.Sources[0].CostUSD != nil {
		t.Fatal("missing bill showed zero or lost account status", missing)
	}
	// 16:00 UTC is midnight in Shanghai. Yesterday can be selected before
	// today's publication without silently substituting the latest preset.
	midnight := cutoff.AddDate(0, 0, 1).Add(16 * time.Hour)
	yesterday := cutoff.AddDate(0, 0, 1).Format("2006-01-02")
	waiting := readPersonalAGYDate(t, s, owner.ID, "all", yesterday, midnight)
	if waiting.TotalCostUSD != nil || waiting.Days[0].Collected != 0 {
		t.Fatal("unpublished date was silently replaced", waiting)
	}
	for _, date := range []string{"", "1969-12-31", "2024-2-02", "2025-02-29", midnight.In(agyDailyZone).Format("2006-01-02")} {
		var validation *ValidationError
		if _, err := s.ReadAGYOverviewDailySummary(ctx, owner.ID, "all", date, midnight); !errors.As(err, &validation) {
			t.Fatal("expected invalid date", date, err)
		}
	}
	if err := s.DB.Where("user_id = ? AND usage_date = ?", owner.ID, job.UsageDate).Delete(&AGYOverviewDailySummary{}).Error; err != nil {
		t.Fatal(err)
	}
	unavailable(false)
	build()
	hierarchyChild(t, s, owner, "agy-date-new@example.com")
	unavailable(true)
	build()
	if got := readPersonalAGYDate(t, s, owner.ID, "all", day.UsageDate, now); len(got.Sources) != 2 || got.Days[0].Collected != 1 {
		t.Fatal("historical dates not rebuilt under new visibility", got)
	}
}

func TestAGYOverviewDailyAtomicCorrectionAndIdentityRemoval(t *testing.T) {
	ctx := context.Background()
	s, owner, account, job, now := agySummaryFixture(t)
	build := func(batch string, offset time.Duration) error {
		return s.BuildAGYOverviewSummaries(ctx, owner.ID, false, job.UsageDate, batch, now.Add(offset))
	}
	if err := build("first", 0); err != nil {
		t.Fatal(err)
	}
	var rows []AGYOverviewDailySummary
	if err := s.DB.Order("usage_date").Find(&rows).Error; err != nil || len(rows) != 2 {
		t.Fatal("unexpected history size", len(rows), err)
	}
	if strings.Contains(rows[0].PayloadJSON, "cost_usd") || !strings.Contains(rows[0].PayloadJSON, "72.50000001") {
		t.Fatal("unexpected stored bill", rows[0].PayloadJSON)
	}
	date := rows[0].UsageDate
	if err := s.DB.Model(&AGYAccountDailyUsage{}).Where("day_id IN (?)", s.DB.Model(&AGYAccountUsageDay{}).Select("id").Where("usage_date = ?", date)).Update("cost_cny", "145").Error; err != nil {
		t.Fatal(err)
	}
	callback := "test:agy_daily_summary_fail"
	if err := s.DB.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "agy_overview_daily_summaries" {
			tx.AddError(errors.New("interrupted daily publication"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := build("interrupted", time.Hour); err == nil {
		t.Fatal("partial write reported success")
	}
	s.DB.Callback().Create().Remove(callback)
	var presets int64
	if err := s.DB.Model(&AGYOverviewSummary{}).Where("batch_id = ?", "first").Count(&presets).Error; err != nil || presets != 4 {
		t.Fatal("failed historical write partially replaced presets", presets, err)
	}
	if before := readPersonalAGYDate(t, s, owner.ID, "all", date, now); before.TotalCostUSD == nil || *before.TotalCostUSD != 10 {
		t.Fatal("incomplete bill correction became visible", before)
	}
	if err := build("corrected", 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	if after := readPersonalAGYDate(t, s, owner.ID, "all", date, now); after.TotalCostUSD == nil || *after.TotalCostUSD != 20 {
		t.Fatal("historical bill correction was missed", after)
	}
	var updated []AGYOverviewDailySummary
	if err := s.DB.Order("usage_date").Find(&updated).Error; err != nil || len(updated) != 2 || !updated[0].GeneratedAt.After(rows[0].GeneratedAt) || !updated[1].GeneratedAt.Equal(rows[1].GeneratedAt) {
		t.Fatal("only changed dates should be republished", updated, err)
	}
	if err := s.DB.Model(&account).Update("identity_key", strings.Repeat("f", 64)).Error; err != nil {
		t.Fatal(err)
	}
	if err := build("changed", 3*time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Find(&updated).Error; err != nil || len(updated) != 1 || updated[0].UsageDate != job.UsageDate {
		t.Fatal("expected only empty cutoff marker after identity change", updated, err)
	}
	if old := readPersonalAGYDate(t, s, owner.ID, "all", date, now); old.TotalCostUSD != nil || len(old.Rows) != 0 || old.Days[0].Collected != 0 {
		t.Fatal("obsolete identity bill survived rebuild", old)
	}
}
