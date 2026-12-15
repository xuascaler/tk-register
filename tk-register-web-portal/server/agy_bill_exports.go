package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"goapi-tk-register/server/internal/agybilling"
	"goapi-tk-register/server/internal/billing"
	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/diagnostics"
	"goapi-tk-register/server/internal/supplier"
)

type agyBillRangeExporter interface {
	ExportAGYBillRange(context.Context, string, string, string, string) ([]byte, error)
}

func (a *app) agyBillRangeClient() agyBillRangeExporter {
	if a.agyBillRangeExporter != nil {
		return a.agyBillRangeExporter
	}
	if a.supplierClient != nil {
		return a.supplierClient
	}
	return supplier.NewClient()
}

// AGY daily collection and Raw admin exports share only the download gate.
// The durable export claim protects filtering and publication after release.
const agyBillExportLeaseKey = redisPrefix + "agy-bill-export:lease"

func agyBillExportFilename(job core.AGYBillExportJob) string {
	users := agyBillExportSelectedUsers(job)
	if len(users) > 1 {
		return fmt.Sprintf("agy-bills_%d-users_%d_%s_to_%s.xlsx", len(users), job.ID, job.StartDate, job.EndDate)
	}
	email := strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, strings.TrimSpace(job.UserEmail))
	if email == "" {
		email = "user-" + strconv.FormatUint(job.TargetUserID, 10)
	}
	return fmt.Sprintf("agy-bills_%s_%s_to_%s.xlsx", email, job.StartDate, job.EndDate)
}

func agyBillExportSelectedUsers(job core.AGYBillExportJob) []map[string]string {
	users := make([]map[string]string, 0, len(job.Users))
	for _, user := range job.Users {
		users = append(users, map[string]string{"id": strconv.FormatUint(user.UserID, 10), "email": user.Email})
	}
	if len(users) == 0 {
		users = append(users, map[string]string{"id": strconv.FormatUint(job.TargetUserID, 10), "email": job.UserEmail})
	}
	return users
}

func agyBillJobDTO(job core.AGYBillExportJob, includeSource bool) map[string]any {
	if job.Status == "completed" && !job.ExpiresAt.After(time.Now()) {
		job.Status = "expired"
	}
	summaryCount := job.AccountCount
	if job.UsageSource == "cache" {
		summaryCount = job.MatchedAccountCount + job.ReviewAccountCount - job.IncludedReviewCount
	}
	users := agyBillExportSelectedUsers(job)
	result := map[string]any{
		"organization": "agy",
		"id":           strconv.FormatUint(job.ID, 10), "status": job.Status,
		"download_filename": agyBillExportFilename(job),
		"users":             users,
		"include_sub_users": job.IncludeSubUsers,
		"start_date":        job.StartDate, "end_date": job.EndDate, "created_at": job.CreatedAt, "finished_at": job.FinishedAt, "expires_at": job.ExpiresAt,
		"account_count": job.AccountCount, "matched_account_count": job.MatchedAccountCount, "review_account_count": job.ReviewAccountCount,
		"summary_count": summaryCount, "row_count": job.RowCount, "total_cny": job.TotalCNY, "currency": "CNY", "error": job.ErrorMessage,
	}
	if len(users) == 1 {
		result["user"] = users[0]
	}
	if includeSource {
		result["model_usage_source"] = job.UsageSource
	}
	return result
}

// agyRoutes has validated the session, administrator role and CSRF token.
func (a *app) agyBillExportRoutes(w http.ResponseWriter, r *http.Request, actor *core.User, route string) {
	const base = "agy/bill-exports"
	if route == base {
		switch r.Method {
		case "GET":
			jobs, err := a.store.RecentAGYBillExports(r.Context(), actor.ID)
			if err != nil {
				internal(w)
				return
			}
			items := make([]map[string]any, 0, len(jobs))
			for _, job := range jobs {
				items = append(items, agyBillJobDTO(job, actor.IsSuperAdmin))
			}
			ok(w, map[string]any{"items": items})
		case "POST":
			var input struct {
				UserID          string   `json:"user_id"`
				UserIDs         []string `json:"user_ids"`
				IncludeSubUsers bool     `json:"include_sub_users"`
				UsageSource     string   `json:"model_usage_source"`
				StartDate       string   `json:"start_date"`
				EndDate         string   `json:"end_date"`
			}
			if !decode(w, r, &input) {
				return
			}
			if input.UserIDs != nil && input.UserID != "" {
				fail(w, 400, "INVALID_REQUEST", "Use user_ids or user_id, not both.")
				return
			}
			ids := input.UserIDs
			if ids == nil && input.UserID != "" {
				ids = []string{input.UserID}
			}
			userIDs := make([]uint64, 0, len(ids))
			for _, value := range ids {
				id, err := core.ParseBusinessID(value)
				if err != nil {
					fail(w, 400, "INVALID_REQUEST", "Choose valid users.")
					return
				}
				userIDs = append(userIDs, id)
			}
			if len(userIDs) == 0 {
				fail(w, 400, "INVALID_REQUEST", "Select at least one user.")
				return
			}
			retry, err := loginAttempt.Run(r.Context(), a.redis, []string{redisPrefix + "agy-bill-export:create:" + strconv.FormatUint(actor.ID, 10)}, 5, 60).Int()
			if err != nil {
				internal(w)
				return
			}
			if retry > 0 {
				rateFailure(w, retry)
				return
			}
			job, err := a.store.CreateAGYBillExportForUsers(r.Context(), actor.ID, userIDs, input.StartDate, input.EndDate, time.Now().UTC(), core.AGYBillExportOptions{IncludeSubUsers: input.IncludeSubUsers, UsageSource: input.UsageSource})
			if core.IsValidationError(err) {
				fail(w, 400, "INVALID_REQUEST", err.Error())
			} else if err != nil {
				vendorFailure(w, err)
			} else {
				ok(w, agyBillJobDTO(job, actor.IsSuperAdmin))
			}
		default:
			fail(w, 405, "METHOD_NOT_ALLOWED", "This method is not supported.")
		}
		return
	}
	parts := strings.Split(strings.TrimPrefix(route, base+"/"), "/")
	if len(parts) > 2 || r.Method != "GET" {
		fail(w, 405, "METHOD_NOT_ALLOWED", "This method is not supported.")
		return
	}
	id, err := core.ParseBusinessID(parts[0])
	if err != nil {
		fail(w, 404, "NOT_FOUND", "This export does not exist.")
		return
	}
	job, err := a.store.AGYBillExport(r.Context(), actor.ID, id)
	if errors.Is(err, core.ErrNotFound) {
		fail(w, 404, "NOT_FOUND", "This export does not exist.")
		return
	}
	if err != nil {
		internal(w)
		return
	}
	if len(parts) == 1 {
		ok(w, agyBillJobDTO(job, actor.IsSuperAdmin))
		return
	}
	if parts[1] != "results" && parts[1] != "download" {
		fail(w, 404, "NOT_FOUND", "This endpoint does not exist.")
		return
	}
	if !job.ExpiresAt.After(time.Now()) {
		fail(w, 410, "EXPORT_EXPIRED", "This export has expired. Generate a new export.")
		return
	}
	if job.Status != "completed" {
		fail(w, 409, "EXPORT_NOT_READY", "The export is not ready to download.")
		return
	}
	job, err = a.store.AGYBillExportData(r.Context(), actor.ID, id)
	if errors.Is(err, core.ErrNotFound) {
		fail(w, 404, "NOT_FOUND", "This export does not exist.")
		return
	}
	if err != nil {
		internal(w)
		return
	}
	if parts[1] == "download" {
		if len(job.Artifact) == 0 {
			internal(w)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": agyBillExportFilename(job)}))
		w.Header().Set("Content-Length", strconv.Itoa(len(job.Artifact)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(job.Artifact)
		return
	}
	page, good := adminPage(w, r)
	if !good {
		return
	}
	var report billing.Report
	if json.Unmarshal([]byte(job.ReportJSON), &report) != nil {
		internal(w)
		return
	}
	result := map[string]any{"page": page, "page_size": agyBillPageSize}
	switch r.URL.Query().Get("view") {
	case "", "summary":
		result["items"], result["total"] = agyBillPage(report.Summary, page)
	case "details":
		result["columns"] = report.Columns
		result["items"], result["total"] = agyBillPage(report.Details, page)
	case "review":
		result["items"], result["total"] = agyBillPage(report.Review, page)
	default:
		fail(w, 400, "INVALID_FILTER", "Choose a valid result view.")
		return
	}
	ok(w, result)
}

const agyBillPageSize = 50

func agyBillPage[T any](rows []T, page int) ([]T, int) {
	start := min((page-1)*agyBillPageSize, len(rows))
	return rows[start:min(start+agyBillPageSize, len(rows))], len(rows)
}

func (a *app) processAGYBillExport(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 3*time.Minute)
	defer cancel()
	token, err := randomToken()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	job, err := a.store.ClaimAGYBillExport(ctx, now, now.Add(core.BillExportLeaseDuration), token)
	if err != nil || job == nil {
		return err
	}
	ctx = diagnostics.WithTrace(ctx, diagnostics.Trace{Source: "agy_bill_export", Vendor: "tk-register-0", ActorID: job.RequestedBy, JobID: job.ID})
	finishFailure := func(code, message string) error {
		save, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		return a.store.FailAGYBillExport(save, job.ID, token, code, message, time.Now().UTC())
	}
	// Deferral is bounded by total job age; an unavailable supplier cannot leave
	// an administrator's export pending forever.
	if now.Sub(job.CreatedAt) > 30*time.Minute {
		return finishFailure("EXPORT_EXPIRED", "The export did not finish in time. Generate a new export.")
	}
	// Recheck the requester on every attempt, including after a rate-limit delay.
	if _, err = a.store.AGYBillExport(ctx, job.RequestedBy, job.ID); errors.Is(err, core.ErrNotFound) {
		return finishFailure("ACCESS_CHANGED", "Access to this export has changed.")
	} else if err != nil {
		return err
	}
	deferJob := func(next time.Time, message string) error {
		save, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		return a.store.DeferAGYBillExport(save, job.ID, token, next, message)
	}
	var raw []byte
	switch job.UsageSource {
	case "raw":
		settings, err := a.store.Settings(ctx)
		if err != nil {
			return finishFailure("CONFIGURATION", "Export configuration could not be read.")
		}
		username, password := settings.String("account_sync_website_username"), settings.String("account_sync_website_password")
		if username == "" || password == "" {
			return finishFailure("NOT_CONFIGURED", "Configure the vendor website login in Account sync before exporting.")
		}
		locked, lockErr := a.redis.SetNX(ctx, agyBillExportLeaseKey, token, core.BillExportLeaseDuration).Result()
		if lockErr != nil || !locked {
			return deferJob(time.Now().UTC().Add(5*time.Second), "Waiting for the AGY bill download to become available.")
		}
		func() {
			defer a.releaseDeletionLease(agyBillExportLeaseKey, token)
			raw, err = a.agyBillRangeClient().ExportAGYBillRange(ctx, username, password, job.StartDate, job.EndDate)
		}()
		if err != nil {
			seconds, at, _, _ := supplier.RetryDetails(err)
			if seconds > 0 {
				if at.IsZero() {
					at = time.Now().UTC().Add(time.Duration(seconds) * time.Second)
				}
				return deferJob(at, "Waiting for the supplier rate limit to reset.")
			}
			return finishFailure("UPSTREAM_EXPORT_FAILED", "The supplier bill export failed. Please try again later.")
		}
	case "cache":
		// The report is built from the local ledger after loading its account selection.
	default:
		return finishFailure("INVALID_SOURCE", "The export could not be generated.")
	}
	if err = a.store.SetAGYBillExportStage(ctx, job.ID, token, "filtering"); err != nil {
		return err
	}
	selection, err := a.store.AGYBillExportAccounts(ctx, job.ID)
	if err != nil {
		return finishFailure("SELECTION_UNAVAILABLE", "The saved account selection could not be read.")
	}
	accounts := make([]billing.Account, 0, len(selection))
	for _, row := range selection {
		accounts = append(accounts, billing.Account{LocalAccountID: strconv.FormatUint(row.LocalAccountID, 10), Username: row.Username, Account: row.AccountEmail, Plan: row.Plan, PlatformAccountID: billString(row.PlatformAccountID), SupplierRecordID: billString(row.SupplierRecordID), RemoteID: billString(row.RemoteID), IdentityKey: row.IdentityKey, LatestSubmittedAt: row.LatestSubmittedAt})
	}
	var report billing.Report
	if job.UsageSource == "cache" {
		rows, e := a.store.AGYBillExportRows(ctx, job.ID)
		if e != nil {
			if core.IsValidationError(e) {
				return finishFailure("REPORT_TOO_LARGE", "This export is too large. Select a shorter date range.")
			}
			return finishFailure("BILL_READ_FAILED", "The saved bills could not be read.")
		}
		report, err = agybilling.StoredUsageReport(accounts, rows)
	} else {
		report, err = agybilling.Filter(raw, accounts)
		raw = nil
	}
	if err != nil {
		return finishFailure("INVALID_BILL_FORMAT", "The bill format could not be verified. No incomplete report was generated.")
	}
	report.UserEmail, report.StartDate, report.EndDate = job.UserEmail, job.StartDate, job.EndDate
	for _, user := range agyBillExportSelectedUsers(*job) {
		report.UserEmails = append(report.UserEmails, user["email"])
	}
	if len(report.UserEmails) > 1 {
		report.UserEmail = ""
	}
	report.IncludeSubUsers = job.IncludeSubUsers
	artifact, err := billing.AGYWorkbook(report)
	if err != nil {
		return finishFailure("REPORT_FAILED", "The filtered Excel report could not be generated.")
	}
	reportJSON, err := json.Marshal(report)
	if err != nil {
		return finishFailure("REPORT_FAILED", "The filtered report could not be saved.")
	}
	save, stop := context.WithTimeout(context.Background(), 15*time.Second)
	defer stop()
	err = a.store.CompleteAGYBillExport(save, job.ID, token, billExportResult(report, reportJSON, artifact), time.Now().UTC())
	if err != nil {
		return finishFailure("REPORT_SAVE_FAILED", "The report could not be saved. It may exceed the supported size; select a shorter date range.")
	}
	return nil
}

func (a *app) runAGYBillExports(ctx context.Context) {
	nextCleanup := time.Time{}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !time.Now().Before(nextCleanup) {
				cleanup, stop := context.WithTimeout(ctx, 10*time.Second)
				err := a.store.ExpireAGYBillExports(cleanup, time.Now().UTC())
				stop()
				if err != nil {
					log.Print("AGY bill export retention cleanup deferred")
				}
				nextCleanup = time.Now().Add(time.Hour)
			}
			if err := a.processAGYBillExport(ctx); err != nil && ctx.Err() == nil {
				log.Print("AGY bill export worker could not complete; saved job will be recovered")
			}
		}
	}
}
