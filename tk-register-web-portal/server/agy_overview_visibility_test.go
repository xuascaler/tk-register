package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"goapi-tk-register/server/internal/core"
)

func TestAGYModelVisibilityWebsiteAPIAndClaudeAreIndependent(t *testing.T) {
	a, owner, cookie, _, account, collector := setupAGYAccountSync(t)
	ctx := context.Background()
	now := time.Now().UTC()
	date := now.AddDate(0, 0, -1).Format("2006-01-02")
	day := core.AGYAccountUsageDay{AccountID: account.ID, IdentityKey: account.IdentityKey, UsageDate: date, LastAttemptAt: now, LastSuccessAt: &now}
	if err := a.store.DB.Create(&day).Error; err != nil {
		t.Fatal(err)
	}
	line := core.AGYAccountDailyUsage{DayID: day.ID, Model: "agy-visibility-model", CostCNY: "72.00000000", InputTokens: "9007199254740993", OutputTokens: "2", CacheReadTokens: "3", CacheWriteTokens: "4"}
	if err := a.store.DB.Create(&line).Error; err != nil {
		t.Fatal(err)
	}
	_, adminCookie, _ := vendorSession(t, a, "agy-visibility-admin@example.com", "admin")
	token := lookupToken(t, a, owner.ID)
	body := dailyAPIJSON(owner.Email, []string{account.Account}, date)
	path := fmt.Sprintf("agy/accounts/%d/daily-usage?start_date=%s&end_date=%s", account.ID, date, date)
	patch := func(values map[string]string) {
		t.Helper()
		if err := a.store.PatchSettings(ctx, values, owner.ID); err != nil {
			t.Fatal(err)
		}
	}
	check := func(web, api bool) {
		t.Helper()
		w := apiRequest(t, a, "POST", agyAccountDailyUsageAPIPath, token.PlaintextToken, "application/json", body)
		requireStatus(t, w, 200)
		d := data(t, w)
		if d["model_costs_enabled"] != api || d["summary"].(map[string]any)["cost_usd"] != "10.00" {
			t.Fatal("incorrect API projection", d)
		}
		_, hasModels := d["model_totals"]
		_, hasAccountModels := d["accounts"].([]any)[0].(map[string]any)["models"]
		if hasModels != api || hasAccountModels != api || strings.Contains(w.Body.String(), "agy-visibility-model") != api {
			t.Fatal("API model visibility leaked", d)
		}
		w = request(t, a, "GET", path, nil, cookie, "")
		requireStatus(t, w, 200)
		d = data(t, w)
		_, rows := d["rows"]
		if d["model_costs_enabled"] != web || rows != web || d["total_cost_usd"] != float64(10) {
			t.Fatal("incorrect web projection", d)
		}
		if !web && d["daily_totals"].([]any)[0].(map[string]any)["input_tokens"] != "9007199254740993" {
			t.Fatal("aggregate tokens lost precision", d)
		}
		w = request(t, a, "GET", "admin/"+path, nil, adminCookie, "")
		requireStatus(t, w, 200)
		d = data(t, w)
		if d["model_costs_enabled"] != true || len(d["rows"].([]any)) != 1 {
			t.Fatal("management details hidden", d)
		}
	}
	check(false, false)
	patch(map[string]string{"user_overview_model_costs_enabled": "true", "api_user_overview_model_costs_enabled": "true"})
	check(false, false)
	patch(map[string]string{"agy_user_overview_model_costs_enabled": "true"})
	check(true, false)
	patch(map[string]string{"agy_user_overview_model_costs_enabled": "false", "agy_api_user_overview_model_costs_enabled": "true"})
	check(false, true)
	patch(map[string]string{"model_usage_source": "raw", "agy_user_overview_model_costs_enabled": "true"})
	check(true, true)
	if collector.targetCalls != 0 || collector.fullCalls != 0 {
		t.Fatal("visibility query started supplier collection")
	}
}

func TestAGYOverviewSessionRoutesAndReadOnlyValidation(t *testing.T) {
	a, owner, cookie, csrf, _, collector := setupAGYAccountSync(t)
	_, adminCookie, adminCSRF := vendorSession(t, a, "agy-overview-admin@example.com", "admin")
	for _, route := range []string{"agy/accounts/overview", "admin/agy/accounts/overview", "admin/agy/accounts/overview/sources"} {
		requireStatus(t, request(t, a, "GET", route, nil, nil, ""), 401)
		if strings.HasPrefix(route, "admin/") {
			requireStatus(t, request(t, a, "GET", route, nil, cookie, ""), 403)
		}
	}
	requireStatus(t, request(t, a, "POST", "agy/accounts/overview", map[string]any{}, cookie, csrf), 405)
	requireStatus(t, request(t, a, "POST", "admin/agy/accounts/overview/sources", map[string]any{}, adminCookie, adminCSRF), 405)
	for _, query := range []string{"models=all", "start_date=2026-01-01&end_date=2026-01-05", "period=bad", "range=bad", "period=day&start_date=2026-01-01"} {
		requireStatus(t, request(t, a, "GET", "agy/accounts/overview?"+query, nil, cookie, ""), 400)
	}
	for _, period := range []string{"day", "week", "month", "all_time"} {
		w := request(t, a, "GET", "agy/accounts/overview?period="+period, nil, cookie, "")
		requireStatus(t, w, 200)
		d := data(t, w)
		if d["summary_available"] != false || d["model_costs_enabled"] != false || strings.Contains(w.Body.String(), "model_usage_source") {
			t.Fatal("cache miss projection", d)
		}
	}
	w := request(t, a, "GET", "admin/agy/accounts/overview/sources", nil, adminCookie, "")
	requireStatus(t, w, 200)
	if len(data(t, w)["sources"].([]any)) < 2 {
		t.Fatal("missing admin sources")
	}
	w = request(t, a, "GET", fmt.Sprintf("admin/agy/accounts/overview?sources=%d", owner.ID), nil, adminCookie, "")
	requireStatus(t, w, 200)
	if data(t, w)["sources"].([]any)[0].(map[string]any)["total"] != float64(1) {
		t.Fatal("wrong admin source", w.Body.String())
	}
	w = request(t, a, "GET", "agy/accounts/overview?sources=none", nil, cookie, "")
	requireStatus(t, w, 200)
	if len(data(t, w)["sources"].([]any)) != 0 {
		t.Fatal("empty selection leaked sources")
	}
	if collector.targetCalls != 0 || collector.fullCalls != 0 {
		t.Fatal("overview contacted supplier")
	}
}
