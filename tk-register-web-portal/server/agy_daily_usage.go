package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"goapi-tk-register/server/internal/agybilling"
	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/diagnostics"
	"goapi-tk-register/server/internal/supplier"
)

type agyBillExporter interface {
	ExportAGYBills(context.Context, string, string, string, string) ([]byte, error)
}

func (a *app) agyBillExportClient() agyBillExporter {
	if a.agyBillExporter != nil {
		return a.agyBillExporter
	}
	if a.supplierClient != nil {
		return a.supplierClient
	}
	return supplier.NewClient()
}

// agyAccountRoutes has already checked current account visibility and attached
// the current exchange rate. All AGY viewers receive the same unadjusted bill.
func (a *app) agyDailyUsageData(w http.ResponseWriter, r *http.Request, id uint64, admin bool) {
	enabled, err := a.store.AGYUserModelCostsEnabled(r.Context())
	if err != nil {
		internal(w)
		return
	}
	now := time.Now().In(time.FixedZone("Asia/Shanghai", 8*60*60))
	start, end := r.URL.Query().Get("start_date"), r.URL.Query().Get("end_date")
	if start == "" && end == "" {
		start = now.AddDate(0, 0, -7).Format("2006-01-02")
		end = now.AddDate(0, 0, -1).Format("2006-01-02")
	}
	if err := core.ValidateAGYDailyUsageRange(start, end, now); err != nil {
		fail(w, 400, "INVALID_DATE_RANGE", err.Error())
		return
	}
	data, err := a.store.AGYAccountDailyUsage(r.Context(), id, start, end)
	if err != nil {
		vendorFailure(w, err)
		return
	}
	visible, err := agyPersonalDailyUsage(data, admin || enabled)
	if err != nil {
		internal(w)
		return
	}
	ok(w, visible)
}

var errAGYDailyExportBusy = errors.New("AGY daily usage export lease is busy")

// This loop is started exclusively by the separate AGY process. Only login,
// cooldown state and the supplier export gate are shared with other workers.
func (a *app) processAGYDailyUsage(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 3*time.Minute)
	defer cancel()
	settings, err := a.store.Settings(ctx)
	if err != nil {
		return err
	}
	username, password := settings.String("account_sync_website_username"), settings.String("account_sync_website_password")
	if !settings.Bool("account_sync_enabled") || username == "" || password == "" {
		return nil
	}
	now := time.Now().UTC()
	if err = a.store.EnsureAGYDailyUsageJobs(ctx, now); err != nil {
		return err
	}
	token, err := randomToken()
	if err != nil {
		return err
	}
	job, err := a.store.ClaimAGYDailyUsageJob(ctx, now, token)
	if err != nil || job == nil {
		return err
	}
	ctx = diagnostics.WithTrace(ctx, diagnostics.Trace{Source: "agy_daily_usage", Vendor: "tk-register-0", JobID: job.ID})
	log.Printf("tk-register agy_daily_usage event=claimed date=%s attempt=%d", job.UsageDate, job.Attempts)
	deferJob := func(message string, upstream error) error {
		next := time.Now().UTC().Add(time.Duration(min(60, 5*job.Attempts)) * time.Minute)
		seconds, at, _, _ := supplier.RetryDetails(upstream)
		cooldown := seconds > 0
		if cooldown {
			if at.IsZero() {
				at = time.Now().UTC().Add(time.Duration(seconds) * time.Second)
			}
			next = at
			message = "Waiting for the supplier rate limit to reset."
		}
		save, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		log.Printf("tk-register agy_daily_usage event=deferred date=%s cooldown=%t next_run_at=%s reason=%s", job.UsageDate, cooldown, next.Format(time.RFC3339), message)
		return a.store.DeferAGYDailyUsage(save, *job, next, message, cooldown)
	}
	accounts, err := a.store.AGYDailyUsageTargets(ctx, job.VendorID)
	if err != nil {
		return deferJob("AGY account selection could not be loaded. Saved daily data is retained.", err)
	}
	if len(accounts) == 0 {
		return a.store.CompleteAGYDailyUsage(ctx, *job, 0, 0, time.Now().UTC())
	}
	// No work means no export lock. A busy gate returns this job to the queue
	// without consuming an attempt; the durable job lease fences later writes.
	const key = redisPrefix + "bill-export:lease"
	locked, err := a.redis.SetNX(ctx, key, token, core.BillExportLeaseDuration).Result()
	if err != nil {
		return deferJob("The supplier export coordination is temporarily unavailable.", err)
	}
	if !locked {
		save, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if err = a.store.DeferAGYDailyUsage(save, *job, time.Now().UTC().Add(time.Second), "Waiting for the supplier bill export to become available.", true); err != nil {
			return err
		}
		return errAGYDailyExportBusy
	}
	var raw []byte
	func() {
		defer a.releaseDeletionLease(key, token)
		raw, err = a.agyBillExportClient().ExportAGYBills(ctx, username, password, job.UsageDate, job.UsageDate)
	}()
	if err != nil {
		return deferJob("The supplier AGY daily bill export failed. Saved daily data is retained.", err)
	}
	results, err := agybilling.Daily(raw, accounts)
	raw = nil
	if err != nil {
		return deferJob("The supplier AGY daily bill format is unsupported. Saved daily data is retained.", err)
	}
	review := 0
	for _, result := range results {
		if result.Error != "" {
			review++
		}
		err = a.store.SaveAGYDailyUsageAccount(ctx, *job, result, time.Now().UTC())
		if errors.Is(err, core.ErrNotFound) {
			// A changed mapping must be retried against fresh targets. If the job
			// instead lost its lease, the same fence rejects this deferral too.
			return deferJob("AGY account mapping changed during bill collection. The job will retry current accounts.", err)
		}
		if err != nil {
			return deferJob("AGY daily bill storage was interrupted. Saved daily data is retained.", err)
		}
	}
	err = a.store.CompleteAGYDailyUsage(ctx, *job, len(results), review, time.Now().UTC())
	if err == nil {
		log.Printf("tk-register agy_daily_usage date=%s accounts=%d review=%d duration_ms=%d", job.UsageDate, len(results), review, time.Since(now).Milliseconds())
	}
	return err
}

func agyDailyUsageDelay(err error) time.Duration {
	if errors.Is(err, errAGYDailyExportBusy) {
		return time.Second
	}
	return 30 * time.Second
}

func (a *app) runAGYDailyUsage(ctx context.Context) {
	log.Print("tk-register agy_daily_usage worker_started")
	for {
		if ctx.Err() != nil {
			return
		}
		err := a.processAGYDailyUsage(ctx)
		if err != nil && !errors.Is(err, errAGYDailyExportBusy) && ctx.Err() == nil {
			log.Print("tk-register AGY daily usage collection could not complete; durable work is retained")
		}
		timer := time.NewTimer(agyDailyUsageDelay(err))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
