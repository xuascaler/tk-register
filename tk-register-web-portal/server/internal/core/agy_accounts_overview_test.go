package core

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func TestAGYOverviewScopeHistoricalCoveragePrecisionAndIsolation(t *testing.T) {
	s, owner, vendor, version := syncFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, _ := s.DB.DB()
	db.SetMaxOpenConns(1)
	b := hierarchyChild(t, s, owner, "agy-overview-b@example.com")
	c := hierarchyChild(t, s, owner, "agy-overview-c@example.com")
	d := hierarchyChild(t, s, b, "agy-overview-hidden-child@example.com")
	other := User{Email: "agy-overview-outside@example.com", PasswordHash: "fake", Role: "member", EmailVerifiedAt: time.Now()}
	if err := s.CreateUser(ctx, &other); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	for i, user := range []User{owner, b, c, d, other} {
		agyAccountFixtureSubmission(t, s, user, "agy-overview-"+idString(user.ID)+"@example.com", idString(user.ID+100), "accepted", now.Add(time.Duration(i)*time.Second))
		account := agyOnlyAccount(t, s, user)
		if err := s.DB.Model(&account).Updates(map[string]any{"created_at": now, "snapshot_status": "active", "last_success_at": now, "last_error": "A later refresh failed"}).Error; err != nil {
			t.Fatal(err)
		}
		// Snapshot costs deliberately differ from the period's bill total.
		cost, currency := 999999.0, "CNY"
		snapshot := AGYAccountSnapshot{AccountID: account.ID, IdentityKey: account.IdentityKey, SnapshotDate: "2026-11-16", CollectedAt: now, DataSource: "website", AccountSnapshotValues: AccountSnapshotValues{CostTotal: &cost, Currency: &currency}}
		if err := s.DB.Create(&snapshot).Error; err != nil {
			t.Fatal(err)
		}
		for _, date := range []string{"2026-07-10", "2026-11-14", "2026-11-15"} {
			if user.ID == c.ID && date == "2026-11-14" {
				continue
			}
			day := AGYAccountUsageDay{AccountID: account.ID, IdentityKey: account.IdentityKey, UsageDate: date, LastSuccessAt: &now, LastAttemptAt: now, LastError: "A later retry failed; saved data is retained"}
			if err := s.DB.Create(&day).Error; err != nil {
				t.Fatal(err)
			}
			if date == "2026-11-15" {
				continue // Successful zero, independent of the presence of model rows.
			}
			for _, model := range []string{"gemini-carbon", "gemini-neon"} {
				row := AGYAccountDailyUsage{DayID: day.ID, Model: model, InputTokens: "9007199254740993", OutputTokens: "20", CacheReadTokens: "0", CacheWriteTokens: "0", CostCNY: "72.50000000"}
				if err := s.DB.Create(&row).Error; err != nil {
					t.Fatal(err)
				}
			}
		}
		old := AGYAccountUsageDay{AccountID: account.ID, IdentityKey: strings.Repeat("z", 64), UsageDate: "2025-01-01", LastSuccessAt: &now, LastAttemptAt: now}
		if err := s.DB.Create(&old).Error; err != nil {
			t.Fatal(err)
		}
		oldLine := AGYAccountDailyUsage{DayID: old.ID, Model: "wrong-identity", InputTokens: "1", OutputTokens: "1", CacheReadTokens: "0", CacheWriteTokens: "0", CostCNY: "999999"}
		if err := s.DB.Create(&oldLine).Error; err != nil {
			t.Fatal(err)
		}
	}
	// A same-owner Claude account and bill must never appear in AGY.
	syncSubmission(t, s, owner.ID, vendor.ID, version.ID, "claude-separate@example.com", "claude/cc-pro", "accepted", "999", now)
	var claude SyncedAccount
	if err := s.DB.Where("user_id = ?", owner.ID).First(&claude).Error; err != nil {
		t.Fatal(err)
	}
	claudeDay := AccountUsageDay{AccountID: claude.ID, IdentityKey: claude.IdentityKey, UsageDate: "2026-11-14", LastSuccessAt: &now, LastAttemptAt: now}
	if err := s.DB.Create(&claudeDay).Error; err != nil {
		t.Fatal(err)
	}
	claudeRow := AccountDailyUsage{DayID: claudeDay.ID, Model: "claude-only", CostCNY: "99999", InputTokens: "1", OutputTokens: "0", CacheReadTokens: "0", CacheWriteTokens: "0"}
	if err := s.DB.Create(&claudeRow).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.PatchSettings(ctx, map[string]string{"exchange_rate_cny_per_usd": "7.25"}, owner.ID); err != nil {
		t.Fatal(err)
	}
	// The provider's sole dataset is unchanged by Claude's modified-data context.
	out, err := s.AGYAccountsOverview(WithModelUsageSource(ctx, "modified"), owner.ID, "all", "", "", false, now)
	if err != nil {
		t.Fatal(err)
	}
	if out.CollectionTime != "03:30" || out.ModelUsageSource != "" || out.StartDate != "2026-11-09" || out.EndDate != "2026-11-15" || len(out.Sources) != 3 || out.ExchangeRate != 7.25 {
		t.Fatalf("wrong provider defaults %+v", out)
	}
	var total int64
	var cost float64
	for _, source := range out.Sources {
		total += source.Total
		if source.CostUSD != nil {
			cost += *source.CostUSD
		}
		if source.Statuses["active"] != source.Total {
			t.Fatal("transient collection failure replaced account status")
		}
		if source.CostKnown != source.Total {
			t.Fatal("a confirmed zero day must count as a known bill", source)
		}
		if source.ID == idString(b.ID) && source.Total != 2 {
			t.Fatal("personal descendants did not roll up to the direct member")
		}
	}
	if total != 4 || cost != 60 || out.TotalCostUSD == nil || *out.TotalCostUSD != 60 {
		t.Fatalf("bill joins or snapshots changed totals count=%d cost=%f out=%+v", total, cost, out.TotalCostUSD)
	}
	if len(out.Rows) != 2 || out.Rows[0].CostUSD != 30 || out.Rows[0].CostCNY != "217.5" || out.Rows[0].InputTokens != "27021597764222979" {
		t.Fatalf("decimal or integer precision lost: %+v", out.Rows)
	}
	if out.Days[5].Status != "complete" || out.Days[5].Collected != 3 || out.Days[5].Expected != 4 || out.Days[6].Collected != 4 || out.Days[0].Status != "missing" {
		t.Fatalf("invalid historical coverage: %+v", out.Days)
	}
	raw, _ := json.Marshal(out)
	for _, forbidden := range []string{d.Email, other.Email, "wrong-identity", "claude-only", "identity_key", "999999"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatal("private or unrelated data exposed", forbidden)
		}
	}
	all, err := s.AGYAccountsOverview(ctx, owner.ID, "myself", "", "", true, now)
	if err != nil || all.StartDate != "2026-07-10" || len(all.Days) < 90 || len(all.Sources) != 1 || all.Days[0].Expected != 1 || all.Days[0].Collected != 1 {
		t.Fatalf("history before local submission must remain usable: %+v %v", all, err)
	}
	for _, source := range []string{idString(d.ID), idString(other.ID)} {
		if _, err := s.AGYAccountsOverview(ctx, owner.ID, source, "", "", false, now); err == nil {
			t.Fatal("invalid personal source accepted", source)
		}
	}
	admin, err := s.AGYAdminAccountsOverview(ctx, owner.ID, "all", "2026-11-14", "2026-11-15", false, now)
	if err != nil {
		t.Fatal(err)
	}
	var adminTotal int64
	for _, source := range admin.Sources {
		adminTotal += source.Total
		if (source.ID == idString(b.ID) || source.ID == idString(d.ID)) && source.Total != 1 {
			t.Fatal("management must group by actual owner", source)
		}
	}
	if adminTotal != 5 {
		t.Fatal("management total", adminTotal)
	}
	if _, err := s.AGYAdminAccountsOverview(ctx, owner.ID, "nonexistent", "", "", true, now); err == nil {
		t.Fatal("invalid administrative source accepted")
	}
	// A caller-owned transaction can reuse the exact projection without needing
	// another connection or opening a nested transaction.
	if err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		inner := *s
		inner.DB = tx
		scope, err := inner.agyOverviewScope(ctx, owner.ID, "myself", false)
		if err != nil {
			return err
		}
		_, err = inner.aggregateAGYAccountsOverview(ctx, scope, "2026-11-14", "2026-11-15", false, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var claudeRows int64
	if err := s.DB.Model(&AccountDailyUsage{}).Count(&claudeRows).Error; err != nil || claudeRows != 1 {
		t.Fatal("AGY read changed Claude data", claudeRows, err)
	}
}

func TestAGYOverviewZeroMissingSelectionsAndExchangeRate(t *testing.T) {
	s, owner, account, _, now := agyDailyFixture(t)
	ctx := context.Background()
	yesterday := now.In(agyDailyZone).AddDate(0, 0, -1).Format("2006-01-02")
	day := AGYAccountUsageDay{AccountID: account.ID, IdentityKey: account.IdentityKey, UsageDate: yesterday, LastAttemptAt: now}
	if err := s.DB.Create(&day).Error; err != nil {
		t.Fatal(err)
	}
	missing, err := s.AGYAccountsOverview(ctx, owner.ID, "myself", yesterday, yesterday, false, now)
	if err != nil || missing.Sources[0].CostUSD != nil || missing.TotalCostUSD != nil || missing.Days[0].Collected != 0 {
		t.Fatalf("failed collection was represented as zero: %+v %v", missing, err)
	}
	if err := s.DB.Model(&day).Update("last_success_at", now).Error; err != nil {
		t.Fatal(err)
	}
	zero, err := s.AGYAccountsOverview(ctx, owner.ID, "myself", yesterday, yesterday, false, now)
	if err != nil || zero.TotalCostUSD == nil || *zero.TotalCostUSD != 0 || zero.Sources[0].CostUSD == nil || *zero.Sources[0].CostUSD != 0 || zero.Sources[0].CostKnown != 1 || len(zero.Rows) != 0 || zero.TotalCostDays != 1 {
		t.Fatalf("successful empty bill was not zero: %+v %v", zero, err)
	}
	none, err := s.AGYAccountsOverview(ctx, owner.ID, "none", "", "", true, now)
	if err != nil || len(none.Sources) != 0 || none.TotalCostUSD != nil || none.EarliestDate != nil {
		t.Fatalf("empty source selection leaked data: %+v %v", none, err)
	}
	for i, amount := range []string{"0.12500001", "0.12499999"} {
		row := AGYAccountDailyUsage{DayID: day.ID, Model: "gemini-" + idString(uint64(i+1)), CostCNY: amount, InputTokens: "9007199254740993", OutputTokens: "0", CacheReadTokens: "0", CacheWriteTokens: "0"}
		if err := s.DB.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, rate := range []string{"2.5", "5"} {
		if err := s.PatchSettings(ctx, map[string]string{"exchange_rate_cny_per_usd": rate}, owner.ID); err != nil {
			t.Fatal(err)
		}
		out, err := s.AGYAccountsOverview(ctx, owner.ID, "all", yesterday, yesterday, false, now)
		if err != nil {
			t.Fatal(err)
		}
		want := 0.1
		if rate == "5" {
			want = 0.05
		}
		if out.TotalCostUSD == nil || math.Abs(*out.TotalCostUSD-want) > 1e-10 {
			t.Fatal("wrong current-rate conversion", out.TotalCostUSD, rate)
		}
		var cost float64
		for _, row := range out.Rows {
			cost += row.CostUSD
			if row.InputTokens != "9007199254740993" {
				t.Fatal("token precision lost")
			}
		}
		if math.Abs(cost-want) > 1e-10 || math.Abs(*out.Sources[0].CostUSD-want) > 1e-10 {
			t.Fatal("source/model/day USD cents do not reconcile")
		}
		FilterOverviewBillingModels(&out, map[string]bool{})
		if out.TotalCostUSD != nil || out.Sources[0].CostUSD != nil || out.Sources[0].Total != 1 || len(out.Rows) != 0 {
			t.Fatal("empty model selection changed account counts or returned a bill total")
		}
	}
}
