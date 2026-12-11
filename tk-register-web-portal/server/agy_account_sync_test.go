package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"goapi-tk-register/server/common"
	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
	"gorm.io/gorm"
)

type fakeAGYAccountCollector struct {
	targetCalls, fullCalls int
	username, password     string
	selected               []supplier.Target
	run                    func(context.Context, []supplier.Target) ([]supplier.AccountResult, error)
	full                   func(context.Context) ([]supplier.Account, error)
}

func (c *fakeAGYAccountCollector) CollectAGY(ctx context.Context, username, password string) ([]supplier.Account, error) {
	c.fullCalls++
	c.username, c.password = username, password
	if c.full != nil {
		return c.full(ctx)
	}
	return nil, nil
}
func (c *fakeAGYAccountCollector) CollectAGYTargets(ctx context.Context, username, password string, targets []supplier.Target) ([]supplier.AccountResult, error) {
	c.targetCalls++
	c.username, c.password = username, password
	c.selected = append([]supplier.Target{}, targets...)
	if c.run != nil {
		return c.run(ctx, targets)
	}
	return nil, nil
}

func agySyncRecord(target supplier.Target) supplier.AccountResult {
	status, currency, cost := "active", "CNY", 72.0
	input, output := int64(12345), int64(2345)
	five, week := 0.0, 23.0
	return supplier.AccountResult{Target: target, Account: &supplier.Account{ID: target.RecordID, PlatformAccountID: "41169", Account: target.Account, Plan: "agy/pro", Status: &status, Currency: &currency, CostTotal: &cost, InputTokensTotal: &input, OutputTokensTotal: &output, Usage5HPercent: &five, Usage7DPercent: &week}}
}

func TestAGYManualSyncObservesChangedPlanWithoutReplacingIdentity(t *testing.T) {
	a, owner, cookie, csrf, original, collector := setupAGYAccountSync(t)
	collector.run = func(_ context.Context, targets []supplier.Target) ([]supplier.AccountResult, error) {
		result := agySyncRecord(targets[0])
		result.Account.Plan = "agy/ultra-20x"
		return []supplier.AccountResult{result}, nil
	}
	w := request(t, a, "POST", fmt.Sprintf("agy/accounts/%d/sync", original.ID), nil, cookie, csrf)
	requireStatus(t, w, 200)
	var current core.AGYSyncedAccount
	if err := a.store.DB.First(&current, original.ID).Error; err != nil {
		t.Fatal(err)
	}
	if current.Plan != "agy/ultra-20x" || current.IdentityKey != original.IdentityKey || *current.CurrentSubmissionID != *original.CurrentSubmissionID || *current.RemoteID != *original.RemoteID {
		t.Fatal("a changed subscription was rejected or replaced the account binding")
	}
	var snapshot core.AGYAccountSnapshot
	if err := a.store.DB.Where("account_id = ?", original.ID).First(&snapshot).Error; err != nil || snapshot.Plan == nil || *snapshot.Plan != "agy/ultra-20x" {
		t.Fatal("synchronization did not persist the observed plan", err)
	}
	detail, err := a.store.AGYAccount(context.Background(), owner.ID, original.ID, false)
	if err != nil || detail.Plan != "agy/ultra-20x" || detail.Snapshot == nil {
		t.Fatal("detail does not reflect the synchronized plan", err)
	}
	var submission core.AGYSubmission
	if err := a.store.DB.First(&submission, *original.CurrentSubmissionID).Error; err != nil || submission.Plan != original.Plan {
		t.Fatal("synchronization overwrote the submitted plan", err)
	}
	var claudeCount int64
	if err := a.store.DB.Model(&core.AccountSnapshot{}).Count(&claudeCount).Error; err != nil || claudeCount != 0 {
		t.Fatal("AGY plan sync changed Claude observations", err)
	}
}

func setupAGYAccountSync(t *testing.T) (*app, *core.User, *http.Cookie, string, core.AGYSyncedAccount, *fakeAGYAccountCollector) {
	t.Helper()
	a, _, _ := fixture(t)
	admin := addUser(t, a, "agy-sync-admin@example.com", "admin")
	owner, cookie, csrf := vendorSession(t, a, "agy-sync-owner@example.com", "member")
	vendor := configuredVendor(t, a, admin.ID)
	configureSync(t, a, admin.ID, false)
	a.vendorTransport = vendorRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != core.AGYSubmitPath {
			t.Fatal("unexpected upstream write")
		}
		return remoteResponse(201, `{"id":860077,"alias":"agy-温州润晨-20261210001"}`), nil
	})
	w := request(t, a, "POST", "agy/submissions", agySubmissionRequest{VendorID: vendor.ID, ClientRequestKey: "agy-sync-fixture-submit", Parameters: agyTestParameters()}, cookie, csrf)
	requireStatus(t, w, 200)
	var account core.AGYSyncedAccount
	if err := a.store.DB.Where("user_id = ?", owner.ID).First(&account).Error; err != nil {
		t.Fatal(err)
	}
	fake := &fakeAGYAccountCollector{run: func(ctx context.Context, targets []supplier.Target) ([]supplier.AccountResult, error) {
		return []supplier.AccountResult{agySyncRecord(targets[0])}, nil
	}}
	a.agyAccountCollector = fake
	return a, owner, cookie, csrf, account, fake
}

func readAGYSyncJob(t *testing.T, a *app, id uint64) core.AGYAccountPostSubmitSyncJob {
	t.Helper()
	var job core.AGYAccountPostSubmitSyncJob
	if err := a.store.DB.First(&job, id).Error; err != nil {
		t.Fatal(err)
	}
	return job
}

func TestAGYAccountRoutesSyncImmediatelyAndEnforceVisibility(t *testing.T) {
	a, owner, cookie, csrf, account, fake := setupAGYAccountSync(t)
	base := fmt.Sprintf("agy/accounts/%d", account.ID)
	_, other, otherCSRF := vendorSession(t, a, "agy-sync-other@example.com", "member")
	requireStatus(t, request(t, a, "GET", "agy/accounts", nil, nil, ""), 401)
	requireStatus(t, request(t, a, "GET", "admin/agy/accounts", nil, cookie, ""), 403)
	requireStatus(t, request(t, a, "GET", base, nil, other, ""), 404)
	requireStatus(t, request(t, a, "POST", base+"/sync", nil, other, otherCSRF), 404)
	requireStatus(t, request(t, a, "POST", base+"/sync", nil, cookie, ""), 403)
	for _, path := range []string{"proxy-url", "deactivate", "daily-usage"} {
		requireStatus(t, request(t, a, "POST", base+"/"+path, nil, cookie, csrf), 404)
	}
	list := request(t, a, "GET", "agy/accounts", nil, cookie, "")
	requireStatus(t, list, 200)
	assertNoAGYSupplierName(t, list.Body.String())
	requireStatus(t, request(t, a, "GET", base+"?days=31", nil, cookie, ""), 400)
	var originalJob core.AGYAccountPostSubmitSyncJob
	if err := a.store.DB.Where("account_id = ?", account.ID).First(&originalJob).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := a.redis.Set(ctx, accountSyncLeaseKey, "claude-is-busy", time.Hour).Err(); err != nil {
		t.Fatal(err)
	}
	w := request(t, a, "POST", base+"/sync", nil, cookie, csrf)
	requireStatus(t, w, 200)
	var result struct {
		Data struct {
			Account core.AccountDTO `json:"account"`
		} `json:"data"`
	}
	if err := common.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Data.Account.ID != fmt.Sprint(account.ID) || result.Data.Account.Snapshot == nil || result.Data.Account.LastSuccessAt == nil || fake.targetCalls != 1 || fake.fullCalls != 0 {
		t.Fatalf("manual response did not include the freshly collected account: %s", w.Body.String())
	}
	if fake.selected[0].RecordID != "860077" {
		t.Fatal("manual sync queried platform ID instead of return ID")
	}
	assertAGYSyncJobsUnchanged(t, a, originalJob)
	if a.redis.Get(ctx, accountSyncLeaseKey).Val() != "claude-is-busy" || a.redis.Exists(ctx, agyAccountSyncLeaseKey).Val() != 0 {
		t.Fatal("manual AGY sync touched the Claude lease or failed to release its own")
	}
	jobRoute := fmt.Sprintf("%s/sync/%d", base, originalJob.ID)
	view := request(t, a, "GET", jobRoute, nil, cookie, "")
	requireStatus(t, view, 200)
	if data(t, view)["status"] != "pending" {
		t.Fatal("manual sync changed the independent post-submit job")
	}
	requireStatus(t, request(t, a, "GET", jobRoute, nil, other, ""), 404)
	dto, err := a.store.AGYAccount(context.Background(), owner.ID, account.ID, false)
	if err != nil || dto.PlatformAccountID == nil || *dto.PlatformAccountID != "41169" || dto.RemoteID == nil || *dto.RemoteID != "860077" || dto.Snapshot == nil || *dto.Snapshot.CostTotalUSD != 10 {
		t.Fatalf("bad account snapshot or ID mapping: %+v %v", dto, err)
	}
	for _, table := range []string{"synced_accounts", "account_snapshots", "account_post_submit_sync_jobs"} {
		var count int64
		if err := a.store.DB.Table(table).Count(&count).Error; err != nil || count != 0 {
			t.Fatal("AGY wrote a Claude table", table, count, err)
		}
	}
}

func assertAGYSyncJobsUnchanged(t *testing.T, a *app, expected core.AGYAccountPostSubmitSyncJob) {
	t.Helper()
	var jobs []core.AGYAccountPostSubmitSyncJob
	if err := a.store.DB.Order("id ASC").Find(&jobs).Error; err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || !reflect.DeepEqual(jobs[0], expected) {
		t.Fatalf("manual synchronization created or changed background jobs: %+v", jobs)
	}
}

func TestAGYManualSyncFailureKeepsSnapshotAndDoesNotQueue(t *testing.T) {
	a, owner, cookie, csrf, account, fake := setupAGYAccountSync(t)
	ctx := context.Background()
	var job core.AGYAccountPostSubmitSyncJob
	if err := a.store.DB.Where("account_id = ?", account.ID).First(&job).Error; err != nil {
		t.Fatal(err)
	}
	if err := a.processAGYPostSubmissionSync(ctx, job.NextRunAt); err != nil {
		t.Fatal(err)
	}
	job = readAGYSyncJob(t, a, job.ID)
	before, err := a.store.AGYAccount(ctx, owner.ID, account.ID, false)
	if err != nil || before.Snapshot == nil || before.LastSuccessAt == nil {
		t.Fatal("missing successful observation", err)
	}
	fake.run = func(context.Context, []supplier.Target) ([]supplier.AccountResult, error) {
		return nil, errors.New("secret-upstream-token-must-not-be-exposed")
	}
	w := request(t, a, "POST", fmt.Sprintf("agy/accounts/%d/sync", account.ID), nil, cookie, csrf)
	requireStatus(t, w, 502)
	if dataErrorCode(t, w) != "ACCOUNT_SYNC_FAILED" || strings.Contains(w.Body.String(), "secret-upstream") {
		t.Fatal("manual failure was not reported safely", w.Body.String())
	}
	after, err := a.store.AGYAccount(ctx, owner.ID, account.ID, false)
	if err != nil || after.Snapshot == nil || after.Snapshot.ID != before.Snapshot.ID || after.LastError == "" || strings.Contains(after.LastError, "secret-upstream") || after.LastSuccessAt == nil || !after.LastSuccessAt.Equal(*before.LastSuccessAt) {
		t.Fatal("manual failure corrupted the last successful observation or exposed upstream diagnostics", err)
	}
	assertAGYSyncJobsUnchanged(t, a, job)
	if a.redis.Exists(ctx, agyAccountSyncLeaseKey).Val() != 0 {
		t.Fatal("manual failure retained the AGY lease")
	}
}

func TestAGYManualSyncInvalidSnapshotKeepsLastSuccess(t *testing.T) {
	a, owner, cookie, csrf, account, fake := setupAGYAccountSync(t)
	ctx := context.Background()
	var job core.AGYAccountPostSubmitSyncJob
	if err := a.store.DB.Where("account_id = ?", account.ID).First(&job).Error; err != nil {
		t.Fatal(err)
	}
	if err := a.processAGYPostSubmissionSync(ctx, job.NextRunAt); err != nil {
		t.Fatal(err)
	}
	job = readAGYSyncJob(t, a, job.ID)
	before, err := a.store.AGYAccount(ctx, owner.ID, account.ID, false)
	if err != nil || before.Snapshot == nil || before.LastSuccessAt == nil {
		t.Fatal("missing successful observation", err)
	}
	fake.run = func(_ context.Context, targets []supplier.Target) ([]supplier.AccountResult, error) {
		result := agySyncRecord(targets[0])
		invalidUsage := 120.0
		result.Account.Usage5HPercent = &invalidUsage
		return []supplier.AccountResult{result}, nil
	}
	w := request(t, a, "POST", fmt.Sprintf("agy/accounts/%d/sync", account.ID), nil, cookie, csrf)
	requireStatus(t, w, http.StatusServiceUnavailable)
	after, err := a.store.AGYAccount(ctx, owner.ID, account.ID, false)
	if err != nil || after.Snapshot == nil || after.Snapshot.ID != before.Snapshot.ID || after.LastSuccessAt == nil || !after.LastSuccessAt.Equal(*before.LastSuccessAt) {
		t.Fatal("invalid manual observation replaced the last successful snapshot", err)
	}
	if after.LastError != "Account data could not be saved. Previously collected data is retained." {
		t.Fatalf("invalid snapshot was not recorded as a safe collection error: %q", after.LastError)
	}
	if strings.Contains(w.Body.String(), "120") || strings.Contains(w.Body.String(), "window usage") {
		t.Fatal("HTTP error exposed raw snapshot validation details", w.Body.String())
	}
	var observations int64
	if err := a.store.DB.Model(&core.AGYAccountSnapshot{}).Count(&observations).Error; err != nil || observations != 1 {
		t.Fatal("invalid observation was stored", observations, err)
	}
	assertAGYSyncJobsUnchanged(t, a, job)
	if a.redis.Exists(ctx, agyAccountSyncLeaseKey).Val() != 0 {
		t.Fatal("invalid snapshot retained the AGY lease")
	}
}

func TestAGYManualSyncRequestCancellationDoesNotHang(t *testing.T) {
	a, _, cookie, csrf, account, fake := setupAGYAccountSync(t)
	var originalJob core.AGYAccountPostSubmitSyncJob
	if err := a.store.DB.Where("account_id = ?", account.ID).First(&originalJob).Error; err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	collectorCancelled := false
	fake.run = func(collection context.Context, _ []supplier.Target) ([]supplier.AccountResult, error) {
		cancel()
		select {
		case <-collection.Done():
			collectorCancelled = true
			return nil, collection.Err()
		case <-time.After(500 * time.Millisecond):
			return nil, errors.New("collector did not receive request cancellation")
		}
	}
	r := httptest.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/agy/accounts/%d/sync", basePath, account.ID), nil).WithContext(ctx)
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("Origin", a.origin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-CSRF-Token", csrf)
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	started := time.Now()
	a.Handler().ServeHTTP(w, r)
	if elapsed := time.Since(started); elapsed > time.Second || !collectorCancelled {
		t.Fatalf("manual sync failed to propagate request cancellation promptly: cancelled=%t, elapsed=%v", collectorCancelled, elapsed)
	}
	if w.Code >= 200 && w.Code < 300 {
		t.Fatal("cancelled collection reported success", w.Body.String())
	}
	if fake.targetCalls != 1 || a.redis.Exists(context.Background(), agyAccountSyncLeaseKey).Val() != 0 {
		t.Fatal("cancelled manual sync retried collection or retained its lease")
	}
	assertAGYSyncJobsUnchanged(t, a, originalJob)
}

func TestAGYManualSyncRejectsStaleSuccessAndFailure(t *testing.T) {
	for _, changed := range []string{"identity", "submission"} {
		for _, failed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/failure=%t", changed, failed), func(t *testing.T) {
				a, _, cookie, csrf, account, fake := setupAGYAccountSync(t)
				var originalJob core.AGYAccountPostSubmitSyncJob
				if err := a.store.DB.Where("account_id = ?", account.ID).First(&originalJob).Error; err != nil {
					t.Fatal(err)
				}
				var changedAccount core.AGYSyncedAccount
				fake.run = func(_ context.Context, targets []supplier.Target) ([]supplier.AccountResult, error) {
					updates := map[string]any{"last_error": "newer-account-state"}
					if changed == "identity" {
						updates["identity_key"] = strings.Repeat("f", 64)
					} else {
						var replacement core.AGYSubmission
						if err := a.store.DB.First(&replacement, *account.CurrentSubmissionID).Error; err != nil {
							t.Fatal(err)
						}
						replacement.ID = 0
						replacement.ClientRequestKey = "agy-manual-new-submission"
						replacement.ActiveAccountKey = nil
						if err := a.store.DB.Create(&replacement).Error; err != nil {
							t.Fatal(err)
						}
						updates["current_submission_id"] = replacement.ID
					}
					if err := a.store.DB.Model(&core.AGYSyncedAccount{}).Where("id = ?", account.ID).Updates(updates).Error; err != nil {
						t.Fatal(err)
					}
					if err := a.store.DB.First(&changedAccount, account.ID).Error; err != nil {
						t.Fatal(err)
					}
					if failed {
						return nil, errors.New("stale-upstream-failure")
					}
					return []supplier.AccountResult{agySyncRecord(targets[0])}, nil
				}
				w := request(t, a, "POST", fmt.Sprintf("agy/accounts/%d/sync", account.ID), nil, cookie, csrf)
				requireStatus(t, w, 409)
				if dataErrorCode(t, w) != "ACCOUNT_CHANGED" {
					t.Fatal("stale response was not identified as an account change", w.Body.String())
				}
				var after core.AGYSyncedAccount
				if err := a.store.DB.First(&after, account.ID).Error; err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(after, changedAccount) {
					t.Fatalf("stale result changed the current account: %+v", after)
				}
				var observations int64
				if err := a.store.DB.Model(&core.AGYAccountSnapshot{}).Count(&observations).Error; err != nil || observations != 0 {
					t.Fatal("stale result wrote an observation", observations, err)
				}
				assertAGYSyncJobsUnchanged(t, a, originalJob)
			})
		}
	}
}

func TestAGYManualSyncWaitsBrieflyForIndependentLease(t *testing.T) {
	for _, release := range []bool{false, true} {
		t.Run(fmt.Sprintf("release=%t", release), func(t *testing.T) {
			a, _, cookie, csrf, account, fake := setupAGYAccountSync(t)
			ctx := context.Background()
			var originalJob core.AGYAccountPostSubmitSyncJob
			if err := a.store.DB.Where("account_id = ?", account.ID).First(&originalJob).Error; err != nil {
				t.Fatal(err)
			}
			if err := a.redis.Set(ctx, agyAccountSyncLeaseKey, "existing-worker", time.Minute).Err(); err != nil {
				t.Fatal(err)
			}
			if release {
				timer := time.AfterFunc(150*time.Millisecond, func() { a.releaseAGYLease("existing-worker") })
				defer timer.Stop()
			}
			started := time.Now()
			w := request(t, a, "POST", fmt.Sprintf("agy/accounts/%d/sync", account.ID), nil, cookie, csrf)
			if elapsed := time.Since(started); elapsed > 6*time.Second {
				t.Fatalf("manual sync exceeded the five-second lease wait: %v", elapsed)
			}
			if release {
				requireStatus(t, w, 200)
				if fake.targetCalls != 1 || a.redis.Exists(ctx, agyAccountSyncLeaseKey).Val() != 0 {
					t.Fatal("manual sync did not continue after the prior lease was released")
				}
			} else {
				requireStatus(t, w, 409)
				if dataErrorCode(t, w) != "SYNC_RUNNING" || fake.targetCalls != 0 || a.redis.Get(ctx, agyAccountSyncLeaseKey).Val() != "existing-worker" {
					t.Fatal("busy manual sync contacted the supplier or removed another worker's lease")
				}
			}
			assertAGYSyncJobsUnchanged(t, a, originalJob)
		})
	}
}

func TestAGYPostSubmitFiveRoundsUsesIndependentLease(t *testing.T) {
	a, _, _, _, account, fake := setupAGYAccountSync(t)
	var job core.AGYAccountPostSubmitSyncJob
	if err := a.store.DB.Where("account_id = ? AND source = ?", account.ID, "submit").First(&job).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := a.redis.Set(ctx, accountSyncLeaseKey, "claude-is-busy", time.Hour).Err(); err != nil {
		t.Fatal(err)
	}
	if err := a.redis.Set(ctx, agyAccountSyncLeaseKey, "other-agy-worker", time.Hour).Err(); err != nil {
		t.Fatal(err)
	}
	if err := a.processAGYPostSubmissionSync(ctx, job.NextRunAt); err != nil {
		t.Fatal(err)
	}
	job = readAGYSyncJob(t, a, job.ID)
	if job.AttemptCount != 0 || fake.targetCalls != 0 || job.Status != "pending" {
		t.Fatal("busy lease consumed AGY attempt")
	}
	a.redis.Del(ctx, agyAccountSyncLeaseKey)
	for attempt := 1; attempt <= 5; attempt++ {
		if err := a.processAGYPostSubmissionSync(ctx, job.NextRunAt); err != nil {
			t.Fatal(err)
		}
		job = readAGYSyncJob(t, a, job.ID)
		want := "pending"
		if attempt == 5 {
			want = "succeeded"
		}
		if job.Status != want || job.AttemptCount != attempt || job.SuccessCount != attempt || fake.targetCalls != attempt {
			t.Fatalf("round %d: %+v", attempt, job)
		}
	}
	if a.redis.Get(ctx, accountSyncLeaseKey).Val() != "claude-is-busy" || fake.fullCalls != 0 {
		t.Fatal("AGY interfered with Claude or used a full inventory after submit")
	}
}

func TestAGYWebEditQueuesFiveObservationsAndDisplaysOnlyObservedPlan(t *testing.T) {
	a, owner, cookie, csrf, account, collector := setupAGYAccountSync(t)
	ctx := context.Background()
	// Keep the original submit job intact while making this test's edit job next.
	if err := a.store.DB.Model(&core.AGYAccountPostSubmitSyncJob{}).Where("account_id = ?", account.ID).Update("next_run_at", time.Now().UTC().Add(time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	a.agyAccountEditor = &fakeAGYEditor{}
	path := fmt.Sprintf("agy/accounts/%d/edit", account.ID)
	form := agyEditForm(t, a, cookie, path)
	body := agyEditBody(form)
	body["plan"] = "agy/ultra-5x"
	w := request(t, a, "POST", path, body, cookie, csrf)
	requireStatus(t, w, 200)
	var job core.AGYAccountPostSubmitSyncJob
	if err := a.store.DB.Where("account_id = ? AND source = ?", account.ID, "edit").First(&job).Error; err != nil {
		t.Fatal("successful browser edit did not enqueue synchronization", err)
	}
	var before core.AGYSyncedAccount
	if err := a.store.DB.First(&before, account.ID).Error; err != nil || !reflect.DeepEqual(before, account) {
		t.Fatal("edit changed the account projection before observing upstream", err)
	}
	if fresh := agyEditForm(t, a, cookie, path); fresh.Plan != account.Plan {
		t.Fatal("editor showed unobserved edit plan", fresh.Plan)
	}
	collector.run = func(_ context.Context, targets []supplier.Target) ([]supplier.AccountResult, error) {
		result := agySyncRecord(targets[0])
		result.Account.Plan = "agy/ultra-5x"
		return []supplier.AccountResult{result}, nil
	}
	if err := a.redis.Set(ctx, accountSyncLeaseKey, "claude-is-busy", time.Hour).Err(); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		if err := a.processAGYPostSubmissionSync(ctx, job.NextRunAt); err != nil {
			t.Fatal(err)
		}
		job = readAGYSyncJob(t, a, job.ID)
		if job.SuccessCount != i || job.AttemptCount != i || (i < 5 && job.Status != "pending") || (i == 5 && job.Status != "succeeded") {
			t.Fatal("post-edit observation schedule differs from Submit", job)
		}
	}
	detail, err := a.store.AGYAccount(ctx, owner.ID, account.ID, false)
	if err != nil || detail.Plan != "agy/ultra-5x" || detail.Snapshot == nil {
		t.Fatal("edit worker did not publish the observed plan", err)
	}
	if fresh := agyEditForm(t, a, cookie, path); fresh.Plan != detail.Plan {
		t.Fatal("editor does not agree with observed account plan", fresh.Plan)
	}
	var snapshots int64
	if err := a.store.DB.Model(&core.AGYAccountSnapshot{}).Where("account_id = ?", account.ID).Count(&snapshots).Error; err != nil || snapshots != 5 {
		t.Fatal("edit job did not retain its real observations", snapshots, err)
	}
	if collector.targetCalls != 5 || collector.fullCalls != 0 || a.redis.Get(ctx, accountSyncLeaseKey).Val() != "claude-is-busy" {
		t.Fatal("edit job changed Claude synchronization or used full inventory")
	}
}

func TestAGYPostEditWorkerRejectsSupersededResult(t *testing.T) {
	for _, responseError := range []bool{false, true} {
		t.Run(fmt.Sprintf("failure=%t", responseError), func(t *testing.T) {
			a, _, cookie, csrf, account, collector := setupAGYAccountSync(t)
			ctx := context.Background()
			if err := a.store.DB.Model(&core.AGYAccountPostSubmitSyncJob{}).Where("account_id = ?", account.ID).Update("next_run_at", time.Now().UTC().Add(time.Hour)).Error; err != nil {
				t.Fatal(err)
			}
			a.agyAccountEditor = &fakeAGYEditor{}
			path := fmt.Sprintf("agy/accounts/%d/edit", account.ID)
			requireStatus(t, request(t, a, "POST", path, agyEditBody(agyEditForm(t, a, cookie, path)), cookie, csrf), 200)
			var job core.AGYAccountPostSubmitSyncJob
			if err := a.store.DB.Where("account_id = ? AND source = ?", account.ID, "edit").First(&job).Error; err != nil {
				t.Fatal(err)
			}
			collector.run = func(_ context.Context, targets []supplier.Target) ([]supplier.AccountResult, error) {
				var newer core.AGYAccountEditAudit
				if err := a.store.DB.First(&newer, *job.EditAuditID).Error; err != nil {
					t.Fatal(err)
				}
				newer.ID, newer.RequestID = 0, "newer-edit-during-observation"
				if err := a.store.DB.Create(&newer).Error; err != nil {
					t.Fatal(err)
				}
				if responseError {
					return nil, errors.New("old response failed")
				}
				return []supplier.AccountResult{agySyncRecord(targets[0])}, nil
			}
			if err := a.processAGYPostSubmissionSync(ctx, job.NextRunAt); err != nil {
				t.Fatal(err)
			}
			job = readAGYSyncJob(t, a, job.ID)
			if job.Status != "skipped" || job.SuccessCount != 0 || job.FailureCount != 0 {
				t.Fatal("superseded edit job saved its result", job)
			}
			var after core.AGYSyncedAccount
			if err := a.store.DB.First(&after, account.ID).Error; err != nil || !reflect.DeepEqual(after, account) {
				t.Fatal("superseded observation modified the account", err)
			}
		})
	}
}

func TestAGYPostEditWorkerCommitsObservationAndCompletionTogether(t *testing.T) {
	a, _, cookie, csrf, account, _ := setupAGYAccountSync(t)
	if err := a.store.DB.Model(&core.AGYAccountPostSubmitSyncJob{}).Where("account_id = ?", account.ID).Update("next_run_at", time.Now().UTC().Add(time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	a.agyAccountEditor = &fakeAGYEditor{}
	path := fmt.Sprintf("agy/accounts/%d/edit", account.ID)
	requireStatus(t, request(t, a, "POST", path, agyEditBody(agyEditForm(t, a, cookie, path)), cookie, csrf), 200)
	var job core.AGYAccountPostSubmitSyncJob
	if err := a.store.DB.Where("account_id = ? AND source = ?", account.ID, "edit").First(&job).Error; err != nil {
		t.Fatal(err)
	}
	injected := errors.New("job completion storage unavailable")
	if err := a.store.DB.Callback().Update().Before("gorm:update").Register("agy_completion_failure", func(tx *gorm.DB) {
		if tx.Statement.Table != "agy_account_post_submit_sync_jobs" {
			return
		}
		if values, ok := tx.Statement.Dest.(map[string]any); ok {
			if _, finishing := values["success_count"]; finishing {
				tx.AddError(injected)
			}
			if _, finishing := values["failure_count"]; finishing {
				tx.AddError(injected)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer a.store.DB.Callback().Update().Remove("agy_completion_failure")
	if err := a.processAGYPostSubmissionSync(context.Background(), job.NextRunAt); !errors.Is(err, injected) {
		t.Fatal("completion persistence failure was hidden", err)
	}
	var after core.AGYSyncedAccount
	if err := a.store.DB.First(&after, account.ID).Error; err != nil || !reflect.DeepEqual(after, account) {
		t.Fatal("account observation committed without its job completion", err)
	}
	var snapshots int64
	if err := a.store.DB.Model(&core.AGYAccountSnapshot{}).Where("account_id = ?", account.ID).Count(&snapshots).Error; err != nil || snapshots != 0 {
		t.Fatal("usage snapshot committed without its job completion", snapshots, err)
	}
	job = readAGYSyncJob(t, a, job.ID)
	if job.Status != "running" || job.SuccessCount != 0 || job.FailureCount != 0 {
		t.Fatal("failed transaction advanced the job", job)
	}
}

func TestAGYSyncFailureKeepsSnapshotAndStaleSubmitCannotWrite(t *testing.T) {
	a, owner, _, _, account, fake := setupAGYAccountSync(t)
	ctx := context.Background()
	var job core.AGYAccountPostSubmitSyncJob
	a.store.DB.Where("account_id = ?", account.ID).First(&job)
	if err := a.processAGYPostSubmissionSync(ctx, job.NextRunAt); err != nil {
		t.Fatal(err)
	}
	before, err := a.store.AGYAccount(ctx, owner.ID, account.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	fake.run = func(context.Context, []supplier.Target) ([]supplier.AccountResult, error) {
		return nil, errors.New("secret-upstream-token-must-not-be-exposed")
	}
	job = readAGYSyncJob(t, a, job.ID)
	if err := a.processAGYPostSubmissionSync(ctx, job.NextRunAt); err != nil {
		t.Fatal(err)
	}
	after, err := a.store.AGYAccount(ctx, owner.ID, account.ID, false)
	if err != nil || after.Snapshot == nil || after.Snapshot.ID != before.Snapshot.ID || after.LastError == "" || strings.Contains(after.LastError, "secret-upstream") {
		t.Fatal("failed read corrupted last good snapshot or exposed raw error")
	}
	var previous core.AGYSubmission
	a.store.DB.First(&previous, *account.CurrentSubmissionID)
	fake.run = func(_ context.Context, targets []supplier.Target) ([]supplier.AccountResult, error) {
		replacement := previous
		replacement.ID = 0
		replacement.ClientRequestKey = "agy-sync-new-submission"
		replacement.CreatedAt = time.Now().UTC().Add(time.Second)
		replacement.ActiveAccountKey = nil
		if err := a.store.DB.Create(&replacement).Error; err != nil {
			t.Fatal(err)
		}
		if err := a.store.EnsureAGYSyncedAccounts(ctx); err != nil {
			t.Fatal(err)
		}
		return []supplier.AccountResult{agySyncRecord(targets[0])}, nil
	}
	job = readAGYSyncJob(t, a, job.ID)
	if err := a.processAGYPostSubmissionSync(ctx, job.NextRunAt); err != nil {
		t.Fatal(err)
	}
	if got := readAGYSyncJob(t, a, job.ID); got.Status != "skipped" {
		t.Fatal("old submission job was not skipped", got.Status)
	}
	last, err := a.store.AGYAccount(ctx, owner.ID, account.ID, false)
	if err != nil || last.Snapshot.ID != before.Snapshot.ID {
		t.Fatal("stale task overwrote latest account")
	}
}

func TestAGYScheduleUsesAGYInventoryAndLeavesClaudeScheduleAlone(t *testing.T) {
	a, owner, _, _, account, fake := setupAGYAccountSync(t)
	configureSync(t, a, owner.ID, true)
	ctx := context.Background()
	var claudeBefore core.AccountSyncState
	a.store.DB.First(&claudeBefore, 1)
	fake.full = func(context.Context) ([]supplier.Account, error) {
		return []supplier.Account{*agySyncRecord(agySelection(account)).Account}, nil
	}
	if err := a.processScheduledAGYAccountSync(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	var agyState core.AGYAccountSyncState
	var claudeAfter core.AccountSyncState
	a.store.DB.First(&agyState, 1)
	a.store.DB.First(&claudeAfter, 1)
	if fake.fullCalls != 1 || fake.targetCalls != 0 || agyState.Status != "succeeded" || claudeAfter.Status != claudeBefore.Status || claudeAfter.LastStartedAt != nil {
		t.Fatalf("scheduler isolation failed: %+v, %+v, calls %d", agyState, claudeAfter, fake.fullCalls)
	}
	if agyState.NextRunAt == nil || time.Until(*agyState.NextRunAt) < 290*time.Second {
		t.Fatal("AGY scheduler ignored the shared 300-second interval")
	}
}

func TestAGYWorkerRoleStartsBeforeWebConfigurationAndDoesNotMigrate(t *testing.T) {
	t.Setenv("TK_REGISTER_PROCESS_ROLE", "invalid")
	if err := run(); err == nil || err.Error() != "unsupported TK_REGISTER_PROCESS_ROLE" {
		t.Fatal("unknown worker mode was accepted")
	}
	t.Setenv("TK_REGISTER_PROCESS_ROLE", "agy-account-sync")
	t.Setenv("TK_REGISTER_SQL_DRIVER", "sqlite")
	t.Setenv("TK_REGISTER_SQL_DSN", filepath.Join(t.TempDir(), "empty.sqlite"))
	t.Setenv("TK_REGISTER_ENCRYPTION_KEY", strings.Repeat("k", 32))
	t.Setenv("TK_REGISTER_PUBLIC_ORIGIN", "not-a-valid-origin")
	t.Setenv("TK_REGISTER_ADMIN_EMAIL", "not-an-email")
	if err := run(); err == nil || !strings.Contains(err.Error(), "AGY account schema is not ready") {
		t.Fatal("worker ran web setup or migrated a fresh DB", err)
	}
}

func TestAGYWorkerUsesSeparateRotatingLogFile(t *testing.T) {
	for _, test := range []struct{ web, configured, want string }{
		{"/var/log/tk/server.log", "", "/var/log/tk/server.agy.log"},
		{"/var/log/tk/server", "", "/var/log/tk/server.agy"},
		{"/var/log/tk/server.log", "/var/log/tk/worker.log", "/var/log/tk/worker.log"},
		{"", "", ""},
	} {
		got, err := agyLogFilename(test.web, test.configured)
		if err != nil || got != test.want {
			t.Fatalf("log filename got %q %v, want %q", got, err, test.want)
		}
	}
	if _, err := agyLogFilename("/var/log/tk/server.log", "/var/log/tk/./server.log"); err == nil {
		t.Fatal("two processes allowed to rotate the same log")
	}
}

func TestAGYScheduledPartialRequiresExplicitSafePages(t *testing.T) {
	a, owner, _, _, account, fake := setupAGYAccountSync(t)
	configureSync(t, a, owner.ID, true)
	ctx := context.Background()
	partial := &supplier.CollectionError{Cause: errors.New("later page unavailable"), CompletedPages: 1, FailedPage: 2, PartialSafe: true}
	fake.full = func(context.Context) ([]supplier.Account, error) {
		return []supplier.Account{*agySyncRecord(agySelection(account)).Account}, partial
	}
	if err := a.processScheduledAGYAccountSync(ctx, time.Now().UTC()); err == nil {
		t.Fatal("partial inventory reported full success")
	}
	dto, err := a.store.AGYAccount(ctx, owner.ID, account.ID, false)
	if err != nil || dto.Snapshot == nil {
		t.Fatal("validated partial page not saved", err)
	}
	snapshotID := dto.Snapshot.ID
	var state core.AGYAccountSyncState
	a.store.DB.First(&state, 1)
	if state.Status != "partial" {
		t.Fatal("partial round did not retain partial status", state.Status)
	}
	partial.PartialSafe = false
	if err := a.store.DB.Model(&core.AGYAccountSyncState{}).Where("id = ?", 1).Update("next_run_at", time.Now().UTC().Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	if err := a.processScheduledAGYAccountSync(ctx, time.Now().UTC()); err == nil {
		t.Fatal("unsafe partial did not report error")
	}
	dto, err = a.store.AGYAccount(ctx, owner.ID, account.ID, false)
	if err != nil || dto.Snapshot == nil || dto.Snapshot.ID != snapshotID || dto.LastError == "" {
		t.Fatal("unsafe partial overwrote last observation", err)
	}
}

func TestAGYTargetBatchErrorCannotBecomeSuccess(t *testing.T) {
	a, owner, _, _, account, fake := setupAGYAccountSync(t)
	var job core.AGYAccountPostSubmitSyncJob
	a.store.DB.Where("account_id = ?", account.ID).First(&job)
	fake.run = func(_ context.Context, targets []supplier.Target) ([]supplier.AccountResult, error) {
		return []supplier.AccountResult{agySyncRecord(targets[0])}, errors.New("unsafe partial response")
	}
	if err := a.processAGYPostSubmissionSync(context.Background(), job.NextRunAt); err != nil {
		t.Fatal(err)
	}
	dto, err := a.store.AGYAccount(context.Background(), owner.ID, account.ID, false)
	if err != nil || dto.Snapshot != nil || dto.LastError == "" {
		t.Fatal("batch error accepted as successful data", err)
	}
}

func TestAGYSupervisorRestartsWorkerAndForwardsShutdown(t *testing.T) {
	if testing.Short() {
		t.Skip("process supervision smoke test")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is unavailable")
	}
	source, err := os.ReadFile("../../start.sh")
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(string(source), "supervise_agy_worker() {")
	end := strings.Index(string(source), "\nsupervise_agy_worker &")
	if start < 0 || end <= start {
		t.Fatal("AGY supervisor missing from deployment entrypoint")
	}
	dir := t.TempDir()
	events := filepath.Join(dir, "events")
	worker := filepath.Join(dir, "worker.sh")
	mock := `#!/usr/bin/env bash
set -eu
printf 'start:%s\n' "$TK_REGISTER_PROCESS_ROLE" >> "$AGY_TEST_EVENTS"
if [[ ! -f "$AGY_TEST_EVENTS.ready" ]]; then
  touch "$AGY_TEST_EVENTS.ready"
  exit 1
fi
trap 'printf "stop\n" >> "$AGY_TEST_EVENTS"; exit 0' TERM INT
while true; do sleep 0.1; done
`
	if err := os.WriteFile(worker, []byte(mock), 0700); err != nil {
		t.Fatal(err)
	}
	function := strings.ReplaceAll(string(source)[start:end], "/usr/local/bin/tk-register-server", fmt.Sprintf("%q", worker))
	cmd := exec.Command(bash, "-c", "set -Eeuo pipefail\ncurl() { return 0; }\n"+function+"\nsupervise_agy_worker\n")
	cmd.Env = append(os.Environ(), "AGY_TEST_EVENTS="+events)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
		}
	}()
	deadline := time.Now().Add(8 * time.Second)
	for {
		content, _ := os.ReadFile(events)
		if strings.Count(string(content), "start:agy-account-sync") >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker did not restart independently", string(content))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal("supervisor did not shut down cleanly", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("supervisor ignored termination")
	}
	content, _ := os.ReadFile(events)
	if !strings.Contains(string(content), "stop\n") {
		t.Fatal("supervisor failed to forward termination to the worker")
	}
}
