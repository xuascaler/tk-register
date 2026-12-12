package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"goapi-tk-register/server/internal/core"
)

const agyOverviewSummaryLease = 35 * time.Minute

// This worker uses its own gate, never the account-sync or bill-export gate.
// A claimed batch is never reclaimed: failures wait for the next daily batch.
func (a *app) processAGYOverviewSummaries(parent context.Context) error {
	now := time.Now().UTC()
	if err := a.store.DB.WithContext(parent).Model(&core.AGYDailyUsageJob{}).
		Where("overview_state = ? AND overview_lease_until < ?", "running", now).
		Updates(map[string]any{"overview_state": "failed", "overview_error": "Summary generation was interrupted; no retry is scheduled.", "overview_finished_at": now, "overview_run_token": "", "overview_lease_until": nil}).Error; err != nil {
		return err
	}
	token, err := randomToken()
	if err != nil {
		return err
	}
	key := redisPrefix + "agy-overview-summary:lease"
	locked, err := a.redis.SetNX(parent, key, token, agyOverviewSummaryLease).Result()
	if err != nil || !locked {
		return err
	}
	defer a.releaseDeletionLease(key, token)
	// One bounded refresh per pass keeps membership changes responsive without
	// starving the daily batch. Both paths share the cross-replica publication gate.
	if err := a.processAGYMemberOverviewRefresh(parent); err != nil {
		log.Printf("tk-register agy_overview_refresh event=failed reason=%s", overviewFailureReason(err))
	}
	var job core.AGYDailyUsageJob
	err = a.store.DB.WithContext(parent).Where("status = ? AND overview_state = ?", "succeeded", "pending").Order("usage_date ASC, id ASC").First(&job).Error
	if errors.Is(err, core.ErrNotFound) {
		return a.backfillAGYOverviewDays(parent)
	}
	if err != nil {
		return err
	}
	claim := a.store.DB.WithContext(parent).Model(&core.AGYDailyUsageJob{}).Where("id = ? AND status = ? AND overview_state = ?", job.ID, "succeeded", "pending").
		Updates(map[string]any{"overview_state": "running", "overview_started_at": now, "overview_run_token": token, "overview_lease_until": now.Add(agyOverviewSummaryLease), "overview_error": ""})
	if claim.Error != nil || claim.RowsAffected != 1 {
		return claim.Error
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Minute)
	defer cancel()
	generated, failed := 0, 0
	lastFailure := ""
	finish := func(message string) error {
		status := "succeeded"
		if message != "" || failed > 0 {
			status = "failed"
		}
		save, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		result := a.store.DB.WithContext(save).Model(&core.AGYDailyUsageJob{}).Where("id = ? AND overview_state = ? AND overview_run_token = ? AND overview_lease_until > ?", job.ID, "running", token, time.Now().UTC()).
			Updates(map[string]any{"overview_state": status, "overview_error": message, "overview_finished_at": time.Now().UTC(), "overview_run_token": "", "overview_lease_until": nil, "overview_generated_views": generated, "overview_failed_views": failed})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errors.New("AGY overview summary claim was lost before completion")
		}
		return nil
	}
	log.Printf("tk-register agy_overview_summary event=started job_id=%d date=%s", job.ID, job.UsageDate)
	var users []core.User
	if err = a.store.DB.WithContext(ctx).Select("id", "role").Order("id ASC").Find(&users).Error; err != nil {
		return finish("Could not load users; saved summaries are retained. No retry is scheduled.")
	}
	batch := fmt.Sprintf("daily-%d-%s", job.ID, token)
	for _, user := range users {
		views := []bool{false}
		if user.Role == "admin" {
			views = append(views, true)
		}
		for _, admin := range views {
			if ctx.Err() != nil {
				return finish("Summary generation was interrupted; saved summaries are retained. No retry is scheduled.")
			}
			build := func(ctx context.Context, userID uint64, administrative bool, usageDate, batchID string, generatedAt time.Time) error {
				return a.store.BuildAGYOverviewSummaries(ctx, userID, administrative, usageDate, batchID, generatedAt, core.AGYOverviewSummaryClaim{JobID: job.ID, Token: token})
			}
			if a.agyOverviewSummaryBuilder != nil {
				build = a.agyOverviewSummaryBuilder
			}
			// Bound each view separately so one user's failure does not prevent all
			// subsequent users from receiving their scheduled summary.
			viewCtx, stop := context.WithTimeout(ctx, 90*time.Second)
			err = build(viewCtx, user.ID, admin, job.UsageDate, batch, time.Now().UTC())
			stop()
			if err != nil {
				failed++
				lastFailure = overviewFailureReason(err)
				log.Printf("tk-register agy_overview_summary event=failed job_id=%d user_id=%d admin=%t reason=%s error_type=%T retry=false", job.ID, user.ID, admin, overviewFailureReason(err), err)
			} else {
				generated++
			}
		}
	}
	message := ""
	if failed > 0 {
		message = fmt.Sprintf("%d view(s) failed (%s); previous summaries retained. No retry scheduled.", failed, lastFailure)
	}
	err = finish(message)
	if err == nil {
		log.Printf("tk-register agy_overview_summary event=finished job_id=%d generated=%d failed=%d duration_ms=%d", job.ID, generated, failed, time.Since(now).Milliseconds())
	}
	return err
}

// Older installations have personal presets but no per-date cache. Only run
// when daily work is idle, under the same publication lease. Publishing writes
// the cutoff day even for an empty history, so restarting just skips that user.
func (a *app) backfillAGYOverviewDays(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 90*time.Second)
	defer cancel()
	var pending []struct {
		UserID  uint64
		EndDate string
	}
	err := a.store.DB.WithContext(ctx).Table("agy_overview_summaries AS s").
		Select("s.user_id, s.end_date").
		Joins("JOIN users AS u ON u.id = s.user_id AND u.visibility_version = s.visibility_version").
		Where("s.view_type = ? AND s.period = ?", "personal", "day").
		Where(`NOT EXISTS (SELECT 1 FROM agy_overview_daily_summaries AS d
			WHERE d.user_id = s.user_id AND d.usage_date = s.end_date AND d.visibility_version = s.visibility_version)`).
		Order("s.user_id").Find(&pending).Error
	if err != nil {
		return err
	}
	for _, view := range pending {
		if ctx.Err() != nil {
			break
		}
		batch := fmt.Sprintf("history-%d-%s", view.UserID, view.EndDate)
		if err := a.store.BuildAGYOverviewSummaries(ctx, view.UserID, false, view.EndDate, batch, time.Now().UTC()); err != nil {
			log.Printf("tk-register agy_overview_history event=failed user_id=%d reason=%s", view.UserID, overviewFailureReason(err))
		}
	}
	return parent.Err()
}

func (a *app) processAGYMemberOverviewRefresh(parent context.Context) error {
	var request core.AGYOverviewRefreshRequest
	now := time.Now().UTC()
	err := a.store.DB.WithContext(parent).Where("retry_after <= ?", now).Order("requested_at ASC, user_id ASC").First(&request).Error
	if errors.Is(err, core.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	ctx, stop := context.WithTimeout(parent, 90*time.Second)
	defer stop()
	zone := time.FixedZone("Asia/Shanghai", 8*60*60)
	date := now.In(zone).AddDate(0, 0, -1).Format("2006-01-02")
	batch := fmt.Sprintf("member-%d-%d", request.UserID, request.VisibilityVersion)
	err = a.store.BuildAGYOverviewSummaries(ctx, request.UserID, false, date, batch, now)
	if err != nil {
		// Preserve the request across restarts, but do not overwrite a newer
		// relationship change or spin on a failed rebuild.
		save, cancel := context.WithTimeout(parent, 5*time.Second)
		defer cancel()
		if updateErr := a.store.DB.WithContext(save).Model(&core.AGYOverviewRefreshRequest{}).
			Where("user_id = ? AND visibility_version = ?", request.UserID, request.VisibilityVersion).
			Update("retry_after", time.Now().UTC().Add(time.Minute)).Error; updateErr != nil {
			return updateErr
		}
		return err
	}
	log.Printf("tk-register agy_overview_refresh event=finished user_id=%d", request.UserID)
	return nil
}

func (a *app) runAGYOverviewSummaries(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		if err := a.processAGYOverviewSummaries(ctx); err != nil && ctx.Err() == nil {
			log.Print("tk-register agy_overview_summary worker could not inspect scheduled work")
		}
		timer := time.NewTimer(30 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
