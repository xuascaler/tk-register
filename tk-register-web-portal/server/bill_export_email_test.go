package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
	"goapi-tk-register/server/internal/billing"
	"goapi-tk-register/server/internal/core"
)

func TestBillEmailMismatchFromCollectionToRawAndCache(t *testing.T) {
	ctx := context.Background()
	a, owner, member, _, agy, _ := setupAGYAccountSync(t)
	admin, cookie, csrf := vendorSession(t, a, core.InitialSuperAdminEmail, "admin")
	seedAdminSubmission(t, a, owner.ID, configuredVendor(t, a, admin.ID), agy.Account, "accepted", time.Now())
	claude := syncTarget(t, a, owner.ID)
	configureSync(t, a, admin.ID, true)
	if err := a.store.DB.Model(&claude).Update("platform_account_id", "19115").Error; err != nil {
		t.Fatal(err)
	}
	if err := a.store.DB.Model(&agy).Update("platform_account_id", "41686").Error; err != nil {
		t.Fatal(err)
	}

	// The supplier returns both providers in one file. The same local email
	// also occurs on a third, unrelated ID that must not affect either bill.
	book := excelize.NewFile()
	defer book.Close()
	for i, row := range [][]string{
		{"邮箱", "平台账号ID", "模型", "输入Token", "输出Token", "缓存读Token", "缓存写Token", "消费(人民币/元)", "备注"},
		{agy.Account, "99999", "foreign", "800", "900", "0", "0", "999", ""},
		{"supplier-only@example.com", "19115", "claude-sonnet", "12", "2", "3", "4", "1.25", ""},
		{"supplier-only@example.com", "41686", "gemini", "34", "6", "7", "8", "2.75", ""},
	} {
		if err := book.SetSheetRow("Sheet1", fmt.Sprintf("A%d", i+1), &row); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := book.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	a.billExporter = &fakeBillExporter{raw: raw.Bytes()}
	a.agyBillExporter = &fakeAGYBillExporter{raw: raw.Bytes()}
	a.agyBillRangeExporter = &fakeAGYBillRangeExporter{raw: raw.Bytes()}

	for _, tt := range []struct {
		name, prefix, platformID, tokens, cost string
		accountID                              uint64
		collect, export                        func(context.Context) error
		jobTable                               string
	}{
		{"Claude", "", "19115", "12", "1.25", claude.ID, a.processDailyUsage, a.processBillExport, "daily_usage_jobs"},
		{"AGY", "agy/", "41686", "34", "2.75", agy.ID, a.processAGYDailyUsage, a.processAGYBillExport, "agy_daily_usage_jobs"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.collect(ctx); err != nil {
				t.Fatal(err)
			}
			var job struct {
				UsageDate                 string
				AccountCount, ReviewCount int
			}
			if err := a.store.DB.Table(tt.jobTable).Where("status = ?", "succeeded").Take(&job).Error; err != nil || job.AccountCount != 1 || job.ReviewCount != 1 {
				t.Fatal("expected one successfully collected, flagged account", job, err)
			}
			route := fmt.Sprintf("%saccounts/%d/daily-usage?start_date=%s&end_date=%s", tt.prefix, tt.accountID, job.UsageDate, job.UsageDate)
			w := request(t, a, "GET", route, nil, member, "")
			requireStatus(t, w, 200)
			day := data(t, w)["days"].([]any)[0].(map[string]any)
			if day["status"] != "complete" || day["error"] != nil || day["email_mismatch"] != true || day["collected_at"] == nil {
				t.Fatal("email warning must not mark the day unavailable", day)
			}

			for _, source := range []string{"raw", "cache"} {
				t.Run(source, func(t *testing.T) {
					base := "admin/" + tt.prefix + "bill-exports"
					body := map[string]any{"user_ids": []string{fmt.Sprint(owner.ID)}, "start_date": job.UsageDate, "end_date": job.UsageDate, "model_usage_source": source}
					w := request(t, a, "POST", base, body, cookie, csrf)
					requireStatus(t, w, 200)
					path := base + "/" + data(t, w)["id"].(string)
					if err := tt.export(ctx); err != nil {
						t.Fatal(err)
					}
					w = request(t, a, "GET", path, nil, cookie, "")
					requireStatus(t, w, 200)
					meta := data(t, w)
					if meta["status"] != "completed" || meta["total_cny"] != tt.cost {
						t.Fatal("wrong bill total", meta)
					}
					for _, field := range []string{"account_count", "summary_count", "matched_account_count", "review_account_count", "row_count"} {
						if meta[field] != float64(1) {
							t.Fatalf("%s must count the account once: %v", field, meta)
						}
					}
					getRow := func(view string) any {
						t.Helper()
						w := request(t, a, "GET", path+"/results?view="+view, nil, cookie, "")
						requireStatus(t, w, 200)
						items := data(t, w)["items"].([]any)
						if len(items) != 1 || strings.Contains(w.Body.String(), "supplier-only@") {
							t.Fatal("unexpected rows or leaked supplier email", view, items)
						}
						return items[0]
					}
					summary := getRow("summary").(map[string]any)
					review := getRow("review").(map[string]any)
					detail := getRow("details").([]any)
					if summary["status"] != "needs_review" || summary["amount_cny"] != tt.cost || review["reason"] != billing.EmailMismatchReason || review["account"] != agy.Account || detail[1] != agy.Account || detail[2] != tt.platformID || detail[5] != tt.tokens || detail[9] != tt.cost {
						t.Fatal("billed account should retain its warning and local identity", summary, review, detail)
					}
				})
			}
		})
	}
}
