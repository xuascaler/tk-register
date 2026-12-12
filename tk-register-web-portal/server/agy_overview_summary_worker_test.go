package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"goapi-tk-register/server/internal/core"
)

func TestAGYOverviewWorkerRunsEachViewOnceWithoutOtherSyncLocks(t *testing.T) {
	a, mr, _ := fixture(t)
	admin := addUser(t, a, "summary-admin@example.com", "admin")
	member := addUser(t, a, "summary-member@example.com", "member")
	now := time.Now().UTC()
	date := core.AGYDailyUsageDueDate(now).Format("2006-01-02")
	job := core.AGYDailyUsageJob{VendorID: 1, UsageDate: date, Status: "succeeded", OverviewState: "pending"}
	if err := a.store.DB.Create(&job).Error; err != nil {
		t.Fatal(err)
	}
	// Unrelated collection gates must not block local summary generation.
	mr.Set(redisPrefix+"account-sync:lease", "other")
	mr.Set(redisPrefix+"overview-summary:lease", "claude")
	mr.Set(redisPrefix+"bill-export:lease", "other")
	calls := map[uint64]int{}
	a.agyOverviewSummaryBuilder = func(ctx context.Context, userID uint64, administrative bool, usageDate, batch string, generatedAt time.Time) error {
		if usageDate != date || batch == "" || generatedAt.IsZero() {
			t.Fatal("missing job metadata")
		}
		if administrative && userID != admin.ID {
			t.Fatal("member received administrative view")
		}
		calls[userID]++
		return nil
	}
	for i := 0; i < 2; i++ {
		if err := a.processAGYOverviewSummaries(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if calls[admin.ID] != 2 || calls[member.ID] != 1 {
		t.Fatalf("unexpected builds: %v", calls)
	}
	if err := a.store.DB.First(&job, job.ID).Error; err != nil {
		t.Fatal(err)
	}
	if job.OverviewState != "succeeded" || job.OverviewGeneratedViews != 3 || job.OverviewRunToken != "" {
		t.Fatalf("job: %+v", job)
	}
}

func TestAGYOverviewWorkerDoesNotRetryFailuresOrExpiredRuns(t *testing.T) {
	a, _, _ := fixture(t)
	addUser(t, a, "failed-summary@example.com", "member")
	now := time.Now().UTC()
	expired := now.Add(-time.Minute)
	jobs := []core.AGYDailyUsageJob{
		{VendorID: 1, UsageDate: "2026-10-20", Status: "succeeded", OverviewState: "pending"},
		{VendorID: 1, UsageDate: "2026-10-21", Status: "succeeded", OverviewState: "running", OverviewRunToken: "abandoned", OverviewLeaseUntil: &expired},
		{VendorID: 1, UsageDate: "2026-10-22", Status: "succeeded"},
	}
	if err := a.store.DB.Create(&jobs).Error; err != nil {
		t.Fatal(err)
	}
	calls := 0
	a.agyOverviewSummaryBuilder = func(context.Context, uint64, bool, string, string, time.Time) error {
		calls++
		return errors.New("synthetic failure")
	}
	for i := 0; i < 3; i++ {
		if err := a.processAGYOverviewSummaries(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("failure retried or old job rebuilt: %d", calls)
	}
	var saved []core.AGYDailyUsageJob
	if err := a.store.DB.Order("id").Find(&saved).Error; err != nil {
		t.Fatal(err)
	}
	if saved[0].OverviewState != "failed" || saved[0].OverviewFailedViews != 1 || saved[0].OverviewError == "" || saved[1].OverviewState != "failed" || saved[2].OverviewState != "" {
		t.Fatalf("states: %+v", saved)
	}
}

func TestAGYDailyCompletionQueuesOnlyCurrentDateAndOnlyOnce(t *testing.T) {
	a, _, _ := fixture(t)
	now := time.Now().UTC()
	due := core.AGYDailyUsageDueDate(now)
	leaseUntil := now.Add(20 * time.Minute)
	jobs := []core.AGYDailyUsageJob{
		{VendorID: 1, UsageDate: due.Format("2006-01-02"), Status: "running", LeaseToken: "current", LeaseUntil: &leaseUntil},
		{VendorID: 1, UsageDate: due.AddDate(0, 0, -1).Format("2006-01-02"), Status: "running", LeaseToken: "historic", LeaseUntil: &leaseUntil},
	}
	if err := a.store.DB.Create(&jobs).Error; err != nil {
		t.Fatal(err)
	}
	for _, job := range jobs {
		if err := a.store.CompleteAGYDailyUsage(context.Background(), job, 0, 0, now); err != nil {
			t.Fatal(err)
		}
	}
	var current, historical core.AGYDailyUsageJob
	a.store.DB.First(&current, jobs[0].ID)
	a.store.DB.First(&historical, jobs[1].ID)
	if current.OverviewState != "pending" || historical.OverviewState != "" {
		t.Fatalf("unexpected queue: %s %s", current.OverviewState, historical.OverviewState)
	}
	a.store.DB.Model(&current).Update("overview_state", "failed")
	// A stale billing worker cannot enqueue a second overview batch.
	_ = a.store.CompleteAGYDailyUsage(context.Background(), jobs[0], 0, 0, now)
	a.store.DB.First(&current, current.ID)
	if current.OverviewState != "failed" {
		t.Fatal("completed summary was queued again")
	}
}

func TestAGYMembershipRefreshKeepsClaudeQueueAndDefersFailures(t *testing.T) {
	a, _, _ := fixture(t)
	user := addUser(t, a, "agy-member-refresh@example.com", "member")
	ctx := context.Background()
	now := time.Now().UTC()
	request := core.AGYOverviewRefreshRequest{UserID: user.ID, VisibilityVersion: user.VisibilityVersion, RequestedAt: now, RetryAfter: now}
	claude := core.OverviewRefreshRequest{UserID: user.ID, VisibilityVersion: user.VisibilityVersion, RequestedAt: now, RetryAfter: now}
	if err := a.store.DB.Create(&request).Error; err != nil {
		t.Fatal(err)
	}
	if err := a.store.DB.Omit("User").Create(&claude).Error; err != nil {
		t.Fatal(err)
	}
	if err := a.processAGYMemberOverviewRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	var summaries, agyRequests, claudeRequests int64
	a.store.DB.Model(&core.AGYOverviewSummary{}).Where("user_id = ?", user.ID).Count(&summaries)
	a.store.DB.Model(&core.AGYOverviewRefreshRequest{}).Count(&agyRequests)
	a.store.DB.Model(&core.OverviewRefreshRequest{}).Count(&claudeRequests)
	if summaries != 4 || agyRequests != 0 || claudeRequests != 1 {
		t.Fatal("AGY refresh interfered with Claude queue", summaries, agyRequests, claudeRequests)
	}
	failed := core.AGYOverviewRefreshRequest{UserID: user.ID + 1000, VisibilityVersion: 1, RequestedAt: now, RetryAfter: now}
	if err := a.store.DB.Create(&failed).Error; err != nil {
		t.Fatal(err)
	}
	before := time.Now().UTC()
	if err := a.processAGYMemberOverviewRefresh(ctx); err == nil {
		t.Fatal("nonexistent viewer refresh unexpectedly succeeded")
	}
	a.store.DB.First(&failed, failed.UserID)
	if failed.RetryAfter.Before(before.Add(time.Minute)) {
		t.Fatal("failed refresh was not deferred for a minute", failed.RetryAfter)
	}
}
