package main

import (
	"bytes"
	"context"
	"fmt"
	"mime"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

type fakeAGYBillRangeExporter struct {
	raw          []byte
	err          error
	calls        int
	start, end   string
	beforeReturn func()
}

func (f *fakeAGYBillRangeExporter) ExportAGYBillRange(_ context.Context, _, _, start, end string) ([]byte, error) {
	f.calls++
	if f.beforeReturn != nil {
		f.beforeReturn()
	}
	f.start, f.end = start, end
	return f.raw, f.err
}

func TestAGYBillExportHTTPSourceAndOrganization(t *testing.T) {
	a, owner, memberCookie, memberCSRF, account, _ := setupAGYAccountSync(t)
	admin, cookie, csrf := vendorSession(t, a, "bill-admin@example.com", "admin")
	_, superCookie, superCSRF := vendorSession(t, a, core.InitialSuperAdminEmail, "admin")
	if err := a.store.DB.Model(&account).Update("platform_account_id", "41169").Error; err != nil {
		t.Fatal(err)
	}
	ctx, now := context.Background(), time.Now().UTC()
	const start, end = "2026-01-01", "2026-01-02"
	for _, date := range []string{start, end} {
		day := core.AGYAccountUsageDay{AccountID: account.ID, IdentityKey: account.IdentityKey, UsageDate: date, LastSuccessAt: &now, LastAttemptAt: now}
		if err := a.store.DB.Create(&day).Error; err != nil {
			t.Fatal(err)
		}
		line := core.AGYAccountDailyUsage{DayID: day.ID, Model: "agy-cache-model", CostCNY: "3.12345678", InputTokens: "9007199254740993", OutputTokens: "1", CacheReadTokens: "0", CacheWriteTokens: "0"}
		if err := a.store.DB.Create(&line).Error; err != nil {
			t.Fatal(err)
		}
	}
	// IDs can overlap. A saved Claude line for the same user must not enter AGY.
	seedAdminSubmission(t, a, owner.ID, configuredVendor(t, a, admin.ID), "claude-only@example.com", "accepted", now)
	claude := syncTarget(t, a, owner.ID)
	if claude.ID != account.ID {
		t.Fatal("fixture needs overlapping local IDs")
	}
	day := core.AccountUsageDay{AccountID: claude.ID, IdentityKey: claude.IdentityKey, UsageDate: start, LastSuccessAt: &now, LastAttemptAt: now}
	if err := a.store.DB.Create(&day).Error; err != nil {
		t.Fatal(err)
	}
	other := core.AccountDailyUsageModified{DayID: day.ID, Model: "claude-only-model", CostCNY: "85", InputTokens: "1", OutputTokens: "2", CacheReadTokens: "3", CacheWriteTokens: "4"}
	if err := a.store.DB.Create(&other).Error; err != nil {
		t.Fatal(err)
	}

	agyRaw := &fakeAGYBillRangeExporter{raw: agyDailyTestWorkbook(t, account.Account)}
	claudeRaw, daily := &fakeBillExporter{}, &fakeAGYBillExporter{}
	a.agyBillRangeExporter, a.billExporter, a.agyBillExporter = agyRaw, claudeRaw, daily
	const base = "admin/agy/bill-exports"
	body := map[string]any{"user_ids": []string{fmt.Sprint(owner.ID)}, "start_date": start, "end_date": end, "include_sub_users": true}
	requireStatus(t, request(t, a, "GET", base, nil, nil, ""), 401)
	requireStatus(t, request(t, a, "POST", base, body, cookie, ""), 403)
	requireStatus(t, request(t, a, "POST", base, body, memberCookie, memberCSRF), 403)
	for _, tt := range []struct {
		name, source        string
		cookie              *http.Cookie
		csrf                string
		wantRaw, showSource bool
	}{
		{"default raw", "", superCookie, superCSRF, true, true},
		{"explicit raw", "raw", superCookie, superCSRF, true, true},
		{"explicit cache", "cache", superCookie, superCSRF, false, true},
		{"ordinary default", "", cookie, csrf, false, false},
		{"ordinary cannot force raw", "raw", cookie, csrf, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			delete(body, "model_usage_source")
			if tt.source != "" {
				body["model_usage_source"] = tt.source
			}
			w := request(t, a, "POST", base, body, tt.cookie, tt.csrf)
			requireStatus(t, w, 200)
			meta := data(t, w)
			if meta["organization"] != "agy" || meta["account_count"] != float64(1) || meta["include_sub_users"] != true {
				t.Fatal("wrong scope", meta)
			}
			path := base + "/" + meta["id"].(string)
			before := agyRaw.calls
			if err := a.processAGYBillExport(ctx); err != nil {
				t.Fatal(err)
			}
			wantSource, model, cost, tokens, calls := "cache", "agy-cache-model", "6.24691356", "18014398509481986", 0
			if tt.wantRaw {
				wantSource, model, cost, tokens, calls = "raw", "gemini-4-carbon", "12.34000001", "9007199254740993", 1
				if agyRaw.start != start || agyRaw.end != end {
					t.Fatal("range not forwarded")
				}
				for _, suffix := range []string{"", "/results?view=details", "/download"} {
					requireStatus(t, request(t, a, "GET", path+suffix, nil, cookie, ""), 404)
				}
			}
			if agyRaw.calls-before != calls || claudeRaw.calls != 0 || daily.calls != 0 {
				t.Fatal("wrong supplier access")
			}
			w = request(t, a, "GET", path, nil, tt.cookie, "")
			requireStatus(t, w, 200)
			result := data(t, w)
			if result["status"] != "completed" || result["total_cny"] != cost || result["summary_count"] != float64(1) || result["organization"] != "agy" {
				t.Fatal("wrong result", result)
			}
			for _, dto := range []map[string]any{meta, result} {
				if tt.showSource && dto["model_usage_source"] != wantSource || !tt.showSource && dto["model_usage_source"] != nil {
					t.Fatal("source visibility", dto)
				}
			}
			w = request(t, a, "GET", path+"/results?view=details", nil, tt.cookie, "")
			requireStatus(t, w, 200)
			rows := data(t, w)["items"].([]any)
			if len(rows) != 1 {
				t.Fatal("unexpected rows", rows)
			}
			detail := rows[0].([]any)
			if detail[0] != owner.Email || detail[1] != account.Account || detail[4] != model || detail[5] != tokens || detail[9] != cost {
				t.Fatal("unexpected details", detail)
			}
			w = request(t, a, "GET", path+"/download", nil, tt.cookie, "")
			requireStatus(t, w, 200)
			_, params, err := mime.ParseMediaType(w.Header().Get("Content-Disposition"))
			if err != nil || !strings.HasPrefix(params["filename"], "agy-bills_") || params["filename"] != meta["download_filename"] {
				t.Fatal("wrong filename", params, err)
			}
			book, err := excelize.OpenReader(bytes.NewReader(w.Body.Bytes()))
			if err != nil {
				t.Fatal(err)
			}
			defer book.Close()
			for cell, want := range map[string]string{"A1": "AGY bill export", "B7": account.Account, "E7": model, "F7": tokens, "J7": cost} {
				if got, err := book.GetCellValue("Bill details", cell, excelize.Options{RawCellValue: true}); err != nil || got != want {
					t.Fatalf("%s = %q, want %q, %v", cell, got, want, err)
				}
			}
		})
	}
	const claudeBase = "admin/bill-exports"
	delete(body, "model_usage_source")
	w := request(t, a, "POST", claudeBase, body, cookie, csrf)
	requireStatus(t, w, 200)
	if err := a.processBillExport(ctx); err != nil {
		t.Fatal(err)
	}
	w = request(t, a, "GET", claudeBase+"/"+data(t, w)["id"].(string), nil, cookie, "")
	requireStatus(t, w, 200)
	if d := data(t, w); d["organization"] != nil || d["total_cny"] != "85.00" || !strings.HasPrefix(d["download_filename"].(string), "claude-bills_") {
		t.Fatal("legacy export changed", d)
	}
}

func TestAGYBillExportRawCooldownAndAccessChange(t *testing.T) {
	a, owner, _, _, _, _ := setupAGYAccountSync(t)
	super := addUser(t, a, core.InitialSuperAdminEmail, "admin")
	ctx, now := context.Background(), time.Now().UTC()
	raw := &fakeAGYBillRangeExporter{err: &supplier.Error{Code: supplier.CodeRateLimited, RetryAfterSeconds: 60, Stage: "bill_export", Deferred: true}}
	a.agyBillRangeExporter = raw
	job, err := a.store.CreateAGYBillExport(ctx, super.ID, owner.ID, "2026-01-01", "2026-01-02", now, core.AGYBillExportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = a.processAGYBillExport(ctx); err != nil {
			t.Fatal(err)
		}
	}
	saved, err := a.store.AGYBillExportData(ctx, super.ID, job.ID)
	if err != nil || saved.Status != "queued" || raw.calls != 1 || !saved.NextRunAt.After(now) || len(saved.Artifact) > 0 {
		t.Fatal("rate limit was ignored", saved.Status, err)
	}
	if err = a.store.DB.Model(&job).Update("next_run_at", now).Error; err != nil {
		t.Fatal(err)
	}
	if err = a.store.DB.Model(super).Update("is_super_admin", false).Error; err != nil {
		t.Fatal(err)
	}
	if err = a.processAGYBillExport(ctx); err != nil {
		t.Fatal(err)
	}
	if err = a.store.DB.First(&job, job.ID).Error; err != nil || job.ErrorCode != "ACCESS_CHANGED" || job.Status != "failed" || raw.calls != 1 {
		t.Fatal("raw retried after permission change", job.Status, job.ErrorCode, err)
	}
}

func TestAGYBillExportDownloadGateExcludesOnlyAGYRaw(t *testing.T) {
	a, owner, _, _, account, _ := setupAGYAccountSync(t)
	super := addUser(t, a, core.InitialSuperAdminEmail, "admin")
	ctx, now := context.Background(), time.Now().UTC()
	if err := a.store.DB.Model(&account).Update("platform_account_id", "41169").Error; err != nil {
		t.Fatal(err)
	}
	raw := &fakeAGYBillRangeExporter{raw: agyDailyTestWorkbook(t, account.Account), beforeReturn: func() {
		ttl := a.redis.TTL(ctx, agyBillExportLeaseKey).Val()
		if ttl <= 0 || ttl > core.BillExportLeaseDuration {
			t.Fatal("AGY download is missing a bounded lease", ttl)
		}
	}}
	a.agyBillRangeExporter = raw
	create := func(source string) core.AGYBillExportJob {
		job, err := a.store.CreateAGYBillExport(ctx, super.ID, owner.ID, "2026-01-01", "2026-01-02", now, core.AGYBillExportOptions{UsageSource: source})
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	rawJob, cacheJob := create("raw"), create("cache")
	const claudeLease = redisPrefix + "bill-export:lease"
	for key, holder := range map[string]string{agyBillExportLeaseKey: "daily", claudeLease: "claude"} {
		if err := a.redis.Set(ctx, key, holder, time.Minute).Err(); err != nil {
			t.Fatal(err)
		}
	}
	check := func(id uint64, status string) {
		t.Helper()
		if err := a.processAGYBillExport(ctx); err != nil {
			t.Fatal(err)
		}
		job, err := a.store.AGYBillExportData(ctx, super.ID, id)
		if err != nil || job.Status != status || job.LeaseToken != "" || (status == "completed" && len(job.Artifact) == 0) {
			t.Fatalf("job %d got %q, want %q (%v)", id, job.Status, status, err)
		}
	}
	check(rawJob.ID, "queued")
	check(cacheJob.ID, "completed")
	if raw.calls != 0 || a.redis.Get(ctx, agyBillExportLeaseKey).Val() != "daily" {
		t.Fatal("AGY daily lease not respected")
	}
	if err := a.redis.Del(ctx, agyBillExportLeaseKey).Err(); err != nil {
		t.Fatal(err)
	}
	if err := a.store.DB.Model(&rawJob).Update("next_run_at", now).Error; err != nil {
		t.Fatal(err)
	}
	check(rawJob.ID, "completed")
	if raw.calls != 1 || a.redis.Exists(ctx, agyBillExportLeaseKey).Val() != 0 || a.redis.Get(ctx, claudeLease).Val() != "claude" {
		t.Fatal("AGY export interfered with Claude or leaked its own lease")
	}
}
