package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"goapi-tk-register/server/internal/core"
)

// Authentication, CSRF and administrator checks are performed by agyRoutes.
// AGY account operations and daily bills are isolated from Claude.
func (a *app) agyAccountRoutes(w http.ResponseWriter, r *http.Request, user *core.User, admin bool, route string) {
	ctx, err := a.store.WithExchangeRate(r.Context())
	if err != nil {
		internal(w)
		return
	}
	r = r.WithContext(ctx)
	if route == "agy/accounts/overview" {
		a.serveAGYAccountsOverview(w, r, user, admin)
		return
	}
	if route == "agy/accounts/overview/sources" && admin {
		a.agyAdminOverviewSources(w, r, user.ID)
		return
	}
	if route == "agy/accounts" {
		if r.Method != http.MethodGet {
			fail(w, 405, "METHOD_NOT_ALLOWED", "Use GET to list AGY accounts.")
			return
		}
		page, valid := adminPage(w, r)
		if !valid {
			return
		}
		result, err := a.store.ListAGYAccounts(ctx, user.ID, admin, page, r.URL.Query().Get("search"), r.URL.Query().Get("status"), r.URL.Query().Get("sources"))
		if core.IsValidationError(err) {
			fail(w, 400, "INVALID_FILTER", err.Error())
		} else if err != nil {
			vendorFailure(w, err)
		} else {
			ok(w, result)
		}
		return
	}
	parts := strings.Split(strings.TrimPrefix(route, "agy/accounts/"), "/")
	if len(parts) < 1 || len(parts) > 5 {
		fail(w, 404, "NOT_FOUND", "This AGY endpoint does not exist.")
		return
	}
	id, err := core.ParseBusinessID(parts[0])
	if err != nil {
		vendorFailure(w, err)
		return
	}
	if len(parts) == 2 && parts[1] == "edit" {
		a.agyAccountEdit(w, r, user, id, admin)
		return
	}
	if len(parts) >= 2 && parts[1] == "auth-json" {
		if len(parts) == 2 {
			a.agyAccountAuthJSON(w, r, user, id, admin)
			return
		}
		if parts[2] == "rt" && (len(parts) == 3 || len(parts) == 4 && parts[3] == "proxy-test") {
			a.agyAccountAuthJSONRT(w, r, user, id, admin, len(parts) == 4)
			return
		}
		if len(parts) >= 4 && parts[2] == "flows" {
			a.agyAccountAuthJSONFlows(w, r, user, id, admin, strings.Join(parts[3:], "/"))
			return
		}
		fail(w, 404, "NOT_FOUND", "This AGY endpoint does not exist.")
		return
	}
	account, err := a.store.AGYAccount(ctx, user.ID, id, admin)
	if err != nil {
		vendorFailure(w, err)
		return
	}
	if len(parts) == 2 && parts[1] == "daily-usage" && r.Method == http.MethodGet {
		a.agyDailyUsageData(w, r, id, admin)
		return
	}
	if len(parts) == 3 && parts[1] == "sync" && r.Method == http.MethodGet {
		jobID, err := core.ParseBusinessID(parts[2])
		if err != nil {
			vendorFailure(w, err)
			return
		}
		job, err := a.store.AGYAccountSyncJob(ctx, id, jobID)
		if err != nil {
			vendorFailure(w, err)
		} else {
			ok(w, agySyncJobDTO(job))
		}
		return
	}
	if len(parts) == 2 && parts[1] == "sync" && r.Method == http.MethodPost {
		if account.CurrentSubmissionID == nil {
			fail(w, 409, "ACCOUNT_NOT_ACCEPTED", "Only an accepted account can be synchronized.")
			return
		}
		values, err := a.store.Settings(ctx)
		if err != nil {
			internal(w)
			return
		}
		if values.String("account_sync_website_username") == "" || values.String("account_sync_website_password") == "" {
			fail(w, 409, "SYNC_NOT_CONFIGURED", "Website login has not been configured by an administrator.")
			return
		}
		allowed, err := a.redis.SetNX(ctx, fmt.Sprintf("%sagy-account-sync:manual:%d:%d", redisPrefix, user.ID, id), "1", time.Minute).Result()
		if err != nil {
			internal(w)
			return
		}
		if !allowed {
			rateFailure(w, 60)
			return
		}
		targets, err := a.store.AGYCollectionTargets(ctx, 0, id)
		if err != nil || len(targets) != 1 || targets[0].CurrentSubmissionID == nil {
			if err != nil {
				vendorFailure(w, err)
			} else {
				fail(w, 409, "ACCOUNT_NOT_ELIGIBLE", "This account is not eligible for synchronization.")
			}
			return
		}
		target := targets[0]
		a.syncAGYAccount(w, r, user.ID, admin, target, values)
		return
	}
	if r.Method == http.MethodGet && (len(parts) == 1 || (len(parts) == 2 && parts[1] == "snapshots")) {
		a.agyAccountUsageData(w, r, account, id, len(parts) == 2)
		return
	}
	fail(w, 404, "NOT_FOUND", "This AGY endpoint does not exist.")
}

func agySyncJobDTO(job core.AGYAccountPostSubmitSyncJob) map[string]any {
	return map[string]any{"job_id": strconv.FormatUint(job.ID, 10), "account_id": strconv.FormatUint(job.AccountID, 10), "status": job.Status, "message": core.AGYDisplayText(job.LastError), "finished_at": job.FinishedAt}
}

func (a *app) agyAccountUsageData(w http.ResponseWriter, r *http.Request, account core.AccountDTO, id uint64, observationsOnly bool) {
	days, page, size := 7, 1, 50
	var err error
	if raw := r.URL.Query().Get("days"); raw != "" {
		days, err = strconv.Atoi(raw)
	}
	if err != nil || (days != 7 && days != 30 && days != 90) {
		fail(w, 400, "INVALID_RANGE", "Choose 7, 30, or 90 days.")
		return
	}
	if observationsOnly {
		if raw := r.URL.Query().Get("page"); raw != "" {
			page, err = strconv.Atoi(raw)
		}
		if err == nil {
			if raw := r.URL.Query().Get("page_size"); raw != "" {
				size, err = strconv.Atoi(raw)
			}
		}
		if err != nil || page < 1 || page > 100000 || size < 1 || size > 100 {
			fail(w, 400, "INVALID_PAGE", "Use page 1–100000 and page_size 1–100.")
			return
		}
	}
	observations, err := a.store.AGYAccountSnapshotPage(r.Context(), id, days, page, size)
	if err != nil {
		vendorFailure(w, err)
		return
	}
	if observationsOnly {
		ok(w, observations)
		return
	}
	values, err := a.store.Settings(r.Context())
	if err != nil {
		internal(w)
		return
	}
	interval := int(core.AccountSyncInterval(values) / time.Second)
	trend, err := a.store.AGYAccountTrend(r.Context(), id, days, interval)
	if err != nil {
		vendorFailure(w, err)
		return
	}
	ok(w, map[string]any{"account": account, "interval_seconds": interval, "timezone": values.String("account_sync_timezone"), "trend": trend.Trend, "trend_reduced": trend.Reduced, "snapshot_count": observations.Total, "snapshots": observations.Items, "snapshot_page": observations.Page, "snapshot_page_size": observations.PageSize})
}
