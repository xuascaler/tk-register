package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"goapi-tk-register/server/internal/core"
)

func TestAGYDailyUsageAPIOwnershipAvailabilityAndSingleDataset(t *testing.T) {
	a, owner, cookie, _, account, collector := setupAGYAccountSync(t)
	if err := a.store.PatchSettings(context.Background(), map[string]string{"agy_user_overview_model_costs_enabled": "true", "agy_api_user_overview_model_costs_enabled": "true"}, owner.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	const date = "2026-01-05"
	seed := func(name string, success bool, amount string) core.AGYSyncedAccount {
		t.Helper()
		seedAGYLookupSubmission(t, a, owner.ID, account.VendorID, name, "accepted", name, now)
		var target core.AGYSyncedAccount
		if err := a.store.DB.Where("account = ?", name).First(&target).Error; err != nil {
			t.Fatal(err)
		}
		day := core.AGYAccountUsageDay{AccountID: target.ID, IdentityKey: target.IdentityKey, UsageDate: date, LastAttemptAt: now}
		if success {
			day.LastSuccessAt = &now
		}
		if err := a.store.DB.Create(&day).Error; err != nil {
			t.Fatal(err)
		}
		if amount != "" {
			row := core.AGYAccountDailyUsage{DayID: day.ID, Model: "gemini-test", InputTokens: "9007199254740993", OutputTokens: "2", CacheReadTokens: "3", CacheWriteTokens: "4", CostCNY: amount}
			if err := a.store.DB.Create(&row).Error; err != nil {
				t.Fatal(err)
			}
		}
		return target
	}
	paid := seed("agy-bill-paid@example.com", true, "72.00000000")
	zero := seed("agy-bill-zero@example.com", true, "")
	missing := seed("agy-bill-missing@example.com", false, "")
	old := seed("agy-bill-old@example.com", true, "999.00000000")
	if err := a.store.DB.Model(&old).Update("identity_key", "new-identity").Error; err != nil {
		t.Fatal(err)
	}
	token := lookupToken(t, a, owner.ID)
	body := dailyAPIJSON(strings.ToUpper(owner.Email), []string{strings.ToUpper(paid.Account), zero.Account, missing.Account, old.Account, "unowned@example.com", paid.Account}, date)
	var before int64
	a.store.DB.Model(&core.AGYDailyUsageJob{}).Count(&before)
	w := apiRequest(t, a, "POST", agyAccountDailyUsageAPIPath, token.PlaintextToken, "application/json", body)
	requireStatus(t, w, 200)
	out := data(t, w)
	summary := out["summary"].(map[string]any)
	if out["model_costs_enabled"] != true || summary["requested_accounts"] != float64(5) || summary["available_accounts"] != float64(2) || summary["cost_cny"] != "72.00000000" || summary["cost_usd"] != "10.00" {
		t.Fatalf("wrong AGY totals: %v", out)
	}
	items := out["accounts"].([]any)
	for i, status := range []string{"ok", "ok", "no_data", "no_data", "not_found"} {
		if items[i].(map[string]any)["status"] != status {
			t.Fatalf("wrong availability: %v", items)
		}
	}
	if items[1].(map[string]any)["cost_usd"] != "0.00" || items[2].(map[string]any)["cost_usd"] != nil {
		t.Fatal("zero and missing were conflated")
	}
	if len(out["model_totals"].([]any)) != 1 || strings.Contains(w.Body.String(), "model_usage_source") {
		t.Fatal("AGY must expose one model dataset")
	}
	page := request(t, a, "GET", fmt.Sprintf("agy/accounts/%d/daily-usage?start_date=%s&end_date=%s", paid.ID, date, date), nil, cookie, "")
	requireStatus(t, page, 200)
	pageData := data(t, page)
	if pageData["collection_time"] != "03:30" || len(pageData["rows"].([]any)) != 1 {
		t.Fatal("wrong AGY page data", pageData)
	}
	if pageData["rows"].([]any)[0].(map[string]any)["input_tokens"] != "9007199254740993" {
		t.Fatal("large token value lost precision")
	}
	var after int64
	a.store.DB.Model(&core.AGYDailyUsageJob{}).Count(&after)
	if before != after || collector.targetCalls != 0 || collector.fullCalls != 0 {
		t.Fatal("read started collection")
	}
	other, otherCookie, _ := vendorSession(t, a, "agy-bills-other@example.com", "member")
	otherToken := lookupToken(t, a, other.ID)
	requireStatus(t, apiRequest(t, a, "POST", agyAccountDailyUsageAPIPath, otherToken.PlaintextToken, "application/json", body), 404)
	w = apiRequest(t, a, "POST", agyAccountDailyUsageAPIPath, otherToken.PlaintextToken, "application/json", dailyAPIJSON(other.Email, []string{paid.Account}, date))
	requireStatus(t, w, 200)
	if data(t, w)["accounts"].([]any)[0].(map[string]any)["status"] != "not_found" {
		t.Fatal("cross-owner bill exposed")
	}
	requireStatus(t, request(t, a, "GET", fmt.Sprintf("agy/accounts/%d/daily-usage", paid.ID), nil, otherCookie, ""), 404)
}

func TestAGYDailyUsageAPIValidation(t *testing.T) {
	a, owner, _, _, account, _ := setupAGYAccountSync(t)
	token := lookupToken(t, a, owner.ID)
	body := dailyAPIJSON(owner.Email, []string{account.Account}, "2026-01-05")
	for _, tc := range []struct {
		method, path, mime, body string
		status                   int
	}{
		{"GET", agyAccountDailyUsageAPIPath, "application/json", body, 405},
		{"POST", agyAccountDailyUsageAPIPath + "?source=raw", "application/json", body, 400},
		{"POST", agyAccountDailyUsageAPIPath, "text/plain", body, 415},
		{"POST", agyAccountDailyUsageAPIPath, "application/json", `{"username":"duplicate",` + body[1:], 400},
		{"POST", agyAccountDailyUsageAPIPath, "application/json", dailyAPIJSON(owner.Email, []string{account.Account}, "9999-12-31"), 400},
	} {
		requireStatus(t, apiRequest(t, a, tc.method, tc.path, token.PlaintextToken, tc.mime, tc.body), tc.status)
	}
	requireStatus(t, apiRequest(t, a, "POST", agyAccountDailyUsageAPIPath, "invalid", "application/json", body), 401)
}
