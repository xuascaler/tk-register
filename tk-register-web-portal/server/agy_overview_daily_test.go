package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"goapi-tk-register/server/internal/core"
)

func TestAGYOverviewDailyPersonalRoute(t *testing.T) {
	a, owner, cookie, _, account, collector := setupAGYAccountSync(t)
	ctx := context.Background()
	now := time.Now().In(time.FixedZone("Asia/Shanghai", 8*60*60))
	date := now.AddDate(0, 0, -40).Format(time.DateOnly)
	yesterday := now.AddDate(0, 0, -1).Format(time.DateOnly)
	const path = "agy/accounts/overview?"
	query := "date=" + date
	_, adminCookie, _ := vendorSession(t, a, "agy-date-admin@example.com", "admin")
	requireStatus(t, request(t, a, "GET", path+query, nil, nil, ""), 401)
	requireStatus(t, request(t, a, "GET", "admin/"+path+query, nil, adminCookie, ""), 400)
	for _, q := range []string{"date=", "date=2026-02-30", "date=1969-12-31", "date=" + now.Format(time.DateOnly),
		"date=" + now.AddDate(0, 0, 1).Format(time.DateOnly), query + "&" + query, query + "&start_date=",
		query + "&end_date=" + date, query + "&range=all", query + "&period=day", query + "&models=all"} {
		requireStatus(t, request(t, a, "GET", path+q, nil, cookie, ""), 400)
	}
	read := func(params string) map[string]any {
		t.Helper()
		w := request(t, a, "GET", path+query+params, nil, cookie, "")
		requireStatus(t, w, 200)
		d := data(t, w)
		if d["start_date"] != date || d["end_date"] != date || d["summary_period"] != "date" {
			t.Fatal("date was replaced by a preset", d)
		}
		return d
	}
	if read("")["summary_available"] != false {
		t.Fatal("an unpublished day must be unavailable")
	}
	day := core.AGYAccountUsageDay{AccountID: account.ID, IdentityKey: account.IdentityKey, UsageDate: date, LastAttemptAt: now, LastSuccessAt: &now}
	if err := a.store.DB.Create(&day).Error; err != nil {
		t.Fatal(err)
	}
	line := core.AGYAccountDailyUsage{DayID: day.ID, Model: "agy-date-model", CostCNY: "72.00000000", InputTokens: "9007199254740993", OutputTokens: "2", CacheReadTokens: "3", CacheWriteTokens: "4"}
	if err := a.store.DB.Create(&line).Error; err != nil {
		t.Fatal(err)
	}
	if err := a.store.BuildAGYOverviewSummaries(ctx, owner.ID, false, yesterday, "test", now); err != nil {
		t.Fatal(err)
	}
	admin := request(t, a, "GET", "admin/"+path+"start_date="+date+"&end_date="+yesterday, nil, adminCookie, "")
	requireStatus(t, admin, 200)
	if d := data(t, admin); d["start_date"] != date || d["end_date"] != yesterday || !strings.Contains(admin.Body.String(), line.Model) {
		t.Fatal("admin range no longer returns model details")
	}
	// A change in the underlying bill is only visible after the next publication.
	if err := a.store.DB.Model(&line).Update("cost_cny", "144.00000000").Error; err != nil {
		t.Fatal(err)
	}
	for _, params := range []string{"", "&sources=all", "&sources=myself"} {
		d := read(params)
		if d["summary_available"] != true || d["model_costs_enabled"] != false || d["rows"] != nil || d["model_costs"] != nil {
			t.Fatal("unexpected visibility on cached data", d)
		}
		total := d["daily_totals"].([]any)[0].(map[string]any)
		if total["date"] != date || total["cost_usd"] != float64(10) || total["input_tokens"] != line.InputTokens {
			t.Fatal("unexpected cached amount or token count", total)
		}
	}
	if d := read("&sources=none"); len(d["sources"].([]any)) > 0 || len(d["daily_totals"].([]any)) > 0 {
		t.Fatal("empty selection returned usage")
	}
	if err := a.store.PatchSettings(ctx, map[string]string{"agy_user_overview_model_costs_enabled": "true"}, owner.ID); err != nil {
		t.Fatal(err)
	}
	if d := read("&models=" + line.Model); d["rows"].([]any)[0].(map[string]any)["model"] != line.Model || d["daily_totals"] != nil {
		t.Fatal("website switch did not apply to cached usage", d)
	}
	if d := read("&models=none"); len(d["rows"].([]any)) != 0 {
		t.Fatal("model filtering returned unexpected usage")
	}
	if collector.fullCalls != 0 || collector.targetCalls != 0 {
		t.Fatal("reading daily summaries started account collection")
	}
}

func TestAGYOverviewDailyUpgradeBackfillsPersonalOnlyOnce(t *testing.T) {
	a, _, _ := fixture(t)
	admin := addUser(t, a, "personal-history@example.com", "admin")
	ctx := context.Background()
	now := time.Now().UTC()
	date := now.AddDate(0, 0, -3).Format(time.DateOnly)
	for _, management := range []bool{false, true} {
		if err := a.store.BuildAGYOverviewSummaries(ctx, admin.ID, management, date, "legacy", now); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate an upgrade with an empty new table and existing presets.
	if err := a.store.DB.Where("user_id = ?", admin.ID).Delete(&core.AGYOverviewDailySummary{}).Error; err != nil {
		t.Fatal(err)
	}
	var first time.Time
	for i := 0; i < 2; i++ {
		if err := a.processAGYOverviewSummaries(ctx); err != nil {
			t.Fatal(err)
		}
		var day core.AGYOverviewDailySummary
		if err := a.store.DB.Where("user_id = ? AND usage_date = ?", admin.ID, date).First(&day).Error; err != nil {
			t.Fatal(err)
		}
		var personal core.AGYOverviewSummary
		if err := a.store.DB.Where("user_id = ? AND view_type = ? AND period = ?", admin.ID, "personal", "day").First(&personal).Error; err != nil {
			t.Fatal(err)
		}
		if personal.EndDate != date || personal.BatchID == "legacy" || i > 0 && !first.Equal(personal.GeneratedAt) {
			t.Fatal("backfill changed cutoff or reprocessed personal summaries")
		}
		first = personal.GeneratedAt
	}
	var unchanged int64
	if err := a.store.DB.Model(&core.AGYOverviewSummary{}).Where("user_id = ? AND view_type = ? AND batch_id = ?", admin.ID, "admin", "legacy").Count(&unchanged).Error; err != nil || unchanged != 4 {
		t.Fatal("management summaries were changed", unchanged, err)
	}
}
