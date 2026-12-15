package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

type fakeAGYBillExporter struct {
	raw          []byte
	err          error
	calls        int
	start, end   string
	beforeReturn func()
}

func (f *fakeAGYBillExporter) ExportAGYBills(_ context.Context, _, _, start, end string) ([]byte, error) {
	f.calls++
	f.start, f.end = start, end
	if f.beforeReturn != nil {
		f.beforeReturn()
	}
	return f.raw, f.err
}

func TestAGYDailyWorkerRetriesChangedMappingInsteadOfFinishing(t *testing.T) {
	a, owner, _, _, account, _ := setupAGYAccountSync(t)
	configureSync(t, a, owner.ID, true)
	if err := a.store.DB.Model(&core.AGYSyncedAccount{}).Where("id = ?", account.ID).Update("platform_account_id", "41169").Error; err != nil {
		t.Fatal(err)
	}
	a.agyBillExporter = &fakeAGYBillExporter{raw: agyDailyTestWorkbook(t, account.Account), beforeReturn: func() {
		if err := a.store.DB.Model(&core.AGYSyncedAccount{}).Where("id = ?", account.ID).Update("platform_account_id", "41200").Error; err != nil {
			t.Fatal(err)
		}
	}}
	if err := a.processAGYDailyUsage(context.Background()); err != nil {
		t.Fatal(err)
	}
	var job core.AGYDailyUsageJob
	if err := a.store.DB.Order("usage_date DESC").First(&job).Error; err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := a.store.DB.Model(&core.AGYAccountUsageDay{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if job.Status != "queued" || job.LastError == "" || count != 0 {
		t.Fatal("changed mapping was not retried", job, count)
	}
}

func agyDailyTestWorkbook(t *testing.T, email string) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer f.Close()
	for r, row := range [][]string{{"邮箱", "平台账号ID", "模型", "输入Token", "输出Token", "缓存读Token", "缓存写Token", "消费(人民币/元)", "备注"}, {email, "41169", "gemini-4-carbon", "9007199254740993", "2", "3", "4", "12.34000001", ""}} {
		for c, value := range row {
			cell, _ := excelize.CoordinatesToCellName(c+1, r+1)
			if err := f.SetCellStr("Sheet1", cell, value); err != nil {
				t.Fatal(err)
			}
		}
	}
	b, err := f.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestAGYDailyWorkerStoresIndependentDayAndRetainsCooldown(t *testing.T) {
	for _, limited := range []bool{false, true} {
		t.Run(fmt.Sprint(limited), func(t *testing.T) {
			a, owner, _, _, account, _ := setupAGYAccountSync(t)
			configureSync(t, a, owner.ID, true)
			ctx := context.Background()
			if err := a.store.DB.Model(&core.AGYSyncedAccount{}).Where("id = ?", account.ID).Update("platform_account_id", "41169").Error; err != nil {
				t.Fatal(err)
			}
			if err := a.redis.Set(ctx, redisPrefix+"bill-export:lease", "claude", time.Minute).Err(); err != nil {
				t.Fatal(err)
			}
			fake := &fakeAGYBillExporter{raw: agyDailyTestWorkbook(t, account.Account), beforeReturn: func() {
				if a.redis.Exists(ctx, agyBillExportLeaseKey).Val() != 1 || a.redis.Get(ctx, redisPrefix+"bill-export:lease").Val() != "claude" {
					t.Fatal("wrong daily download gate")
				}
			}}
			if limited {
				fake.err = &supplier.Error{Code: supplier.CodeRateLimited, RetryAfterSeconds: 300, Stage: "bill_export", Deferred: true}
			}
			a.agyBillExporter = fake
			if err := a.processAGYDailyUsage(ctx); err != nil {
				t.Fatal(err)
			}
			date := core.AGYDailyUsageDueDate(time.Now()).Format("2006-01-02")
			var job core.AGYDailyUsageJob
			if err := a.store.DB.Where("usage_date = ?", date).First(&job).Error; err != nil {
				t.Fatal(err)
			}
			out, err := a.store.AGYAccountDailyUsage(ctx, account.ID, date, date)
			if err != nil {
				t.Fatal(err)
			}
			if limited {
				if job.Status != "queued" || job.Attempts != 0 || job.NextRunAt.Before(time.Now().Add(250*time.Second)) || len(out.Rows) != 0 {
					t.Fatal("AGY cooldown consumed attempt or invented bill", job, out)
				}
			} else if job.Status != "succeeded" || len(out.Rows) != 1 || out.Rows[0].CostCNY != "12.34000001" || out.Rows[0].InputTokens != "9007199254740993" {
				t.Fatal("AGY day not saved exactly", job, out)
			}
			if fake.calls != 1 || fake.start != date || fake.end != date {
				t.Fatal("not a single-day AGY download", fake.calls, fake.start, fake.end)
			}
			for _, model := range []any{&core.AccountUsageDay{}, &core.AccountDailyUsage{}, &core.DailyUsageJob{}} {
				var count int64
				if err := a.store.DB.Model(model).Count(&count).Error; err != nil || count != 0 {
					t.Fatal("AGY wrote Claude billing tables", err, count)
				}
			}
			if a.redis.Exists(ctx, agyBillExportLeaseKey).Val() != 0 {
				t.Fatal("export lease was not released")
			}
		})
	}
}

func TestAGYDailyBusyExportGateDefersWithoutAttempt(t *testing.T) {
	a, owner, _, _, account, _ := setupAGYAccountSync(t)
	configureSync(t, a, owner.ID, true)
	ctx := context.Background()
	if err := a.store.DB.Model(&core.AGYSyncedAccount{}).Where("id = ?", account.ID).Update("platform_account_id", "41169").Error; err != nil {
		t.Fatal(err)
	}
	fake := &fakeAGYBillExporter{raw: agyDailyTestWorkbook(t, account.Account)}
	a.agyBillExporter = fake
	if err := a.redis.Set(ctx, agyBillExportLeaseKey, "other-owner", time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	if err := a.processAGYDailyUsage(ctx); !errors.Is(err, errAGYDailyExportBusy) {
		t.Fatal("busy gate not respected", err)
	}
	var job core.AGYDailyUsageJob
	if err := a.store.DB.Order("usage_date DESC").First(&job).Error; err != nil {
		t.Fatal(err)
	}
	if job.Attempts != 0 || job.Status != "queued" || job.LeaseToken != "" || fake.calls != 0 {
		t.Fatal("busy download consumed work", job, fake.calls)
	}
	if a.redis.Get(ctx, agyBillExportLeaseKey).Val() != "other-owner" {
		t.Fatal("released another export's lease")
	}
	if agyDailyUsageDelay(errAGYDailyExportBusy) != time.Second || agyDailyUsageDelay(nil) != 30*time.Second {
		t.Fatal("wrong AGY worker delay")
	}
}

func TestAGYDailyUsageRoutePermissionsBoundsAndSingleView(t *testing.T) {
	a, owner, cookie, _, account, _ := setupAGYAccountSync(t)
	_, otherCookie, _ := vendorSession(t, a, "agy-daily-other@example.com", "member")
	parent, parentCookie, _ := vendorSession(t, a, "agy-daily-parent@example.com", "member")
	if _, err := a.store.LinkExistingMember(context.Background(), parent.ID, parent.AuthVersion, owner.ID, owner.AuthVersion, owner.MembershipVersion); err != nil {
		t.Fatal(err)
	}
	_, adminCookie, _ := vendorSession(t, a, "agy-daily-admin@example.com", "admin")
	path := fmt.Sprintf("agy/accounts/%d/daily-usage", account.ID)
	requireStatus(t, request(t, a, "GET", path, nil, nil, ""), 401)
	requireStatus(t, request(t, a, "GET", path, nil, otherCookie, ""), 404)
	for _, tc := range []struct {
		name  string
		admin bool
	}{{"owner", false}, {"parent", false}, {"admin", true}} {
		c, p := cookie, path
		if tc.name == "parent" {
			c = parentCookie
		}
		if tc.admin {
			c = adminCookie
			p = "admin/" + path
		}
		w := request(t, a, "GET", p, nil, c, "")
		requireStatus(t, w, 200)
		for _, secret := range []string{owner.Email, "password", "identity_key", "lease_token", "model_usage_source", "modified"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("AGY response leaks or applies Claude view", secret)
			}
		}
	}
	requireStatus(t, request(t, a, "GET", path+"?start_date=2026-01-01&end_date=2026-06-01", nil, cookie, ""), 400)
	requireStatus(t, request(t, a, "GET", path+"?start_date=2026-01-01", nil, cookie, ""), 400)
}
