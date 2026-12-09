package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"gorm.io/gorm"
)

func agyAccountFixtureSubmission(t *testing.T, s *Store, owner User, account, remote, status string, at time.Time) AGYSubmission {
	t.Helper()
	record := AGYSubmission{UserID: owner.ID, VendorID: 1, CredentialID: 1, ContractVersion: 1, ClientRequestKey: fmt.Sprintf("agy-sync-%d-%d", owner.ID, at.UnixNano()), RequestHash: "test", Source: "web", CredentialSource: "json", Account: account, Plan: "agy/pro", Status: status, ParametersJSON: "{}", CreatedAt: at}
	if remote != "" {
		record.RemoteID = &remote
		alias := "agy-温州润晨-20261210001"
		record.RemoteAlias = &alias
	}
	if err := s.DB.Create(&record).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureAGYSyncedAccounts(context.Background()); err != nil {
		t.Fatal(err)
	}
	return record
}
func agyOnlyAccount(t *testing.T, s *Store, user User) AGYSyncedAccount {
	t.Helper()
	var row AGYSyncedAccount
	if err := s.DB.Where("user_id = ?", user.ID).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	return row
}
func TestAGYAccountSubmitLifecycleAndAtomicJob(t *testing.T) {
	service, owner, input := agyFixture(t)
	ctx := context.Background()
	service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
		row := agyOnlyAccount(t, service.Store, owner)
		if row.SubmissionStatus != "running" || row.CurrentSubmissionID != nil {
			t.Fatal("placeholder must exist before request")
		}
		var snapshots int64
		service.Store.DB.Model(&AGYAccountSnapshot{}).Count(&snapshots)
		if snapshots != 0 {
			t.Fatal("submission created usage")
		}
		return apiRemoteResponse(201, `{"id":860077,"alias":"agy-温州润晨-20261210001"}`), nil
	})
	detail, err := service.Create(ctx, owner.ID, agyInput(input, "agy-sync-lifecycle-0001"), "web", nil)
	if err != nil {
		t.Fatal(err)
	}
	row := agyOnlyAccount(t, service.Store, owner)
	if row.CurrentSubmissionID == nil || idString(*row.CurrentSubmissionID) != detail.Submission.ID || row.RemoteID == nil || *row.RemoteID != "860077" || row.PlatformAccountID != nil {
		t.Fatal("wrong submit projection", row)
	}
	var jobs []AGYAccountPostSubmitSyncJob
	if err = service.Store.DB.Find(&jobs).Error; err != nil || len(jobs) != 1 || jobs[0].AccountID != row.ID || jobs[0].Source != "submit" || jobs[0].Status != "pending" || jobs[0].NextRunAt.Sub(jobs[0].CreatedAt) != 10*time.Second {
		t.Fatal(jobs, err)
	}
	if err = service.Store.EnsureAGYSchema(ctx); err != nil {
		t.Fatal(err)
	}
	var count int64
	service.Store.DB.Model(&AGYAccountPostSubmitSyncJob{}).Count(&count)
	if count != 1 {
		t.Fatal("backfill duplicated job")
	}
	service.Store.DB.Model(&AccountSnapshot{}).Count(&count)
	if count != 0 {
		t.Fatal("Claude snapshots changed")
	}
	service.Store.DB.Model(&SyncedAccount{}).Count(&count)
	if count != 0 {
		t.Fatal("Claude accounts changed")
	}
}
func TestAGYAcceptanceRollsBackIfSyncJobCannotPersist(t *testing.T) {
	service, owner, input := agyFixture(t)
	if err := service.Store.DB.Callback().Create().Before("gorm:create").Register("agy_job_failure", func(tx *gorm.DB) {
		if tx.Statement.Table == "agy_account_post_submit_sync_jobs" {
			tx.AddError(errors.New("job write failed"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Store.DB.Callback().Create().Remove("agy_job_failure") })
	service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
		return apiRemoteResponse(200, `{"id":860077,"alias":"agy-safe"}`), nil
	})
	_, err := service.Create(context.Background(), owner.ID, agyInput(input, "agy-sync-atomic-0001"), "web", nil)
	agyRequireCode(t, err, "AGY_RESULT_SAVE_FAILED")
	account := agyOnlyAccount(t, service.Store, owner)
	if account.CurrentSubmissionID != nil || account.SubmissionStatus != "running" {
		t.Fatal("partial account acceptance committed")
	}
	var record AGYSubmission
	service.Store.DB.First(&record)
	if record.Status != "running" || record.RemoteID != nil {
		t.Fatal("partial submission acceptance committed")
	}
	var execution AGYProtocolExecution
	service.Store.DB.First(&execution)
	if execution.Status != "running" {
		t.Fatal("partial execution committed")
	}
}
func TestAGYAccountSnapshotMoneyNullableAndStaleWrites(t *testing.T) {
	service, owner, _ := agyFixture(t)
	s := service.Store
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Hour)
	sub := agyAccountFixtureSubmission(t, s, owner, "agy-usage@example.com", "860077", "accepted", base.Add(-time.Minute))
	account := agyOnlyAccount(t, s, owner)
	cost, currency, tokens, status, platform := 7.2, "CNY", int64(0), "active", "41169"
	values := AccountSnapshotValues{CostTotal: &cost, Currency: &currency, InputTokensTotal: &tokens, AccountStatus: &status, PlatformAccountID: &platform, SupplierRecordID: "860077"}
	if err := s.RecordAGYAccountSnapshotWithInterval(ctx, account.ID, account.IdentityKey, sub.ID, values, base, "Asia/Shanghai", 300); err != nil {
		t.Fatal(err)
	}
	dto, err := s.AGYAccount(ctx, owner.ID, account.ID, false)
	if err != nil || dto.Snapshot == nil || dto.Snapshot.CostTotalUSD == nil || *dto.Snapshot.CostTotalUSD != 1 || dto.Snapshot.OutputTokensTotal != nil || dto.PlatformAccountID == nil || *dto.PlatformAccountID != "41169" {
		t.Fatal(dto, err)
	}
	if err = s.RecordAGYAccountFailure(ctx, account.ID, account.IdentityKey, sub.ID, "new failure", base.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	zero := 0.0
	values.CostTotal = &zero
	if err = s.RecordAGYAccountSnapshotWithInterval(ctx, account.ID, account.IdentityKey, sub.ID, values, base.Add(5*time.Minute), "Asia/Shanghai", 300); err != nil {
		t.Fatal(err)
	}
	dto, err = s.AGYAccount(ctx, owner.ID, account.ID, false)
	if err != nil || dto.LastError != "new failure" || dto.Snapshot.CostTotalUSD == nil || *dto.Snapshot.CostTotalUSD != 0 || !dto.LastAttemptAt.Equal(base.Add(10*time.Minute)) {
		t.Fatal("older success cleared newer failure", dto, err)
	}
	if err = s.RecordAGYAccountFailure(ctx, account.ID, account.IdentityKey, sub.ID, "old failure", base); err != nil {
		t.Fatal(err)
	}
	values.CostTotal = nil
	values.Currency = nil
	if err = s.RecordAGYAccountSnapshotWithInterval(ctx, account.ID, account.IdentityKey, sub.ID, values, base.Add(15*time.Minute), "Asia/Shanghai", 300); err != nil {
		t.Fatal(err)
	}
	dto, err = s.AGYAccount(ctx, owner.ID, account.ID, false)
	if err != nil || dto.Snapshot.CostTotalUSD != nil || dto.Snapshot.CostTotal != nil || dto.LastError != "" {
		t.Fatal(dto, err)
	}
	values.SupplierRecordID = "999"
	if err = s.RecordAGYAccountSnapshotWithInterval(ctx, account.ID, account.IdentityKey, sub.ID, values, base.Add(20*time.Minute), "Asia/Shanghai", 300); !errors.Is(err, ErrAccountIdentityChanged) {
		t.Fatal("wrong supplier identity accepted", err)
	}
	var count int64
	s.DB.Model(&AGYAccountSnapshot{}).Count(&count)
	if count != 3 {
		t.Fatal("wrong observation count", count)
	}
}
func TestAGYSameIdentityResubmitPreservesHistoryRejectsOldSubmission(t *testing.T) {
	service, owner, _ := agyFixture(t)
	s := service.Store
	ctx := context.Background()
	base := time.Now().UTC().Add(-time.Hour)
	first := agyAccountFixtureSubmission(t, s, owner, "agy-stable@example.com", "860077", "accepted", base)
	account := agyOnlyAccount(t, s, owner)
	if err := s.RecordAGYAccountSnapshotWithInterval(ctx, account.ID, account.IdentityKey, first.ID, AccountSnapshotValues{}, base.Add(time.Minute), "UTC", 300); err != nil {
		t.Fatal(err)
	}
	second := agyAccountFixtureSubmission(t, s, owner, "agy-stable@example.com", "860077", "accepted", base.Add(2*time.Minute))
	current := agyOnlyAccount(t, s, owner)
	if account.ID != current.ID || account.IdentityKey != current.IdentityKey || current.CurrentSubmissionID == nil || *current.CurrentSubmissionID != second.ID {
		t.Fatal("stable identity/history lost")
	}
	if err := s.RecordAGYAccountFailure(ctx, current.ID, current.IdentityKey, first.ID, "stale failure", base.Add(3*time.Minute)); !errors.Is(err, ErrAccountIdentityChanged) {
		t.Fatal("old submission failure applied", err)
	}
	if err := s.RecordAGYAccountSnapshotWithInterval(ctx, current.ID, current.IdentityKey, first.ID, AccountSnapshotValues{}, base.Add(4*time.Minute), "UTC", 300); !errors.Is(err, ErrAccountIdentityChanged) {
		t.Fatal("old submission observation applied", err)
	}
	dto, err := s.AGYAccount(ctx, owner.ID, current.ID, false)
	if err != nil || dto.Snapshot == nil {
		t.Fatal("history disappeared", err)
	}
	var firstJob AGYAccountPostSubmitSyncJob
	s.DB.Where("submission_id = ?", first.ID).First(&firstJob)
	if _, err = s.AGYPostSubmissionSyncTarget(ctx, firstJob); !errors.Is(err, ErrPostSubmissionSyncIneligible) {
		t.Fatal("old submit job eligible", err)
	}
	// A failed later submit updates the latest history reference, never current acceptance.
	failed := agyAccountFixtureSubmission(t, s, owner, "agy-stable@example.com", "", "failed", base.Add(5*time.Minute))
	current = agyOnlyAccount(t, s, owner)
	if *current.CurrentSubmissionID != second.ID || current.LatestSubmissionID != failed.ID || current.IdentityKey != account.IdentityKey {
		t.Fatal("failed retry replaced current binding")
	}
}
func TestAGYAccountVisibilityOwnFirstAndAdminDescendants(t *testing.T) {
	service, owner, _ := agyFixture(t)
	s := service.Store
	ctx := context.Background()
	child := hierarchyChild(t, s, owner, "agy-child@example.com")
	grand := hierarchyChild(t, s, child, "agy-grand@example.com")
	other := linkRoot(t, s, "agy-stranger@example.com")
	base := time.Now().UTC().Add(-time.Hour)
	agyAccountFixtureSubmission(t, s, owner, "own@example.com", "10", "accepted", base)
	agyAccountFixtureSubmission(t, s, child, "child-account@example.com", "11", "accepted", base.Add(time.Minute))
	agyAccountFixtureSubmission(t, s, grand, "grand-account@example.com", "12", "accepted", base.Add(2*time.Minute))
	agyAccountFixtureSubmission(t, s, other, "unrelated@example.com", "13", "accepted", base.Add(3*time.Minute))
	page, err := s.ListAGYAccounts(ctx, owner.ID, false, 1, "", "", "all")
	if err != nil || page.Total != 3 || page.Items[0].Account != "own@example.com" {
		t.Fatal("own accounts not first", page, err)
	}
	for _, row := range page.Items[1:] {
		if row.AccountSource == nil || row.AccountSource.Label != child.Email || row.UserEmail != "" {
			t.Fatal("descendant owner leaked", row)
		}
	}
	page, err = s.ListAGYAccounts(ctx, owner.ID, false, 1, "", "", idString(child.ID))
	if err != nil || page.Total != 2 {
		t.Fatal("wrong selected subtree", page, err)
	}
	page, err = s.ListAGYAccounts(ctx, owner.ID, false, 1, "", "", "none")
	if err != nil || page.Total != 0 {
		t.Fatal("empty selection broadened", page, err)
	}
	page, err = s.ListAGYAccounts(ctx, owner.ID, true, 1, child.Email, "", "")
	if err != nil || page.Total != 2 || page.Items[0].UserID != idString(child.ID) {
		t.Fatal("admin search not direct-owner first", page, err)
	}
	foreign := agyOnlyAccount(t, s, other)
	if _, err = s.AGYAccount(ctx, owner.ID, foreign.ID, false); !errors.Is(err, ErrNotFound) {
		t.Fatal("foreign account visible", err)
	}
	if _, err = s.AGYAccount(ctx, child.ID, agyOnlyAccount(t, s, owner).ID, false); !errors.Is(err, ErrNotFound) {
		t.Fatal("ancestor account visible to child", err)
	}
}
func TestAGYSyncJobsClaimsRetriesAndManualDedup(t *testing.T) {
	service, owner, _ := agyFixture(t)
	s := service.Store
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	sub := agyAccountFixtureSubmission(t, s, owner, "agy-jobs@example.com", "123", "accepted", now.Add(-time.Minute))
	account := agyOnlyAccount(t, s, owner)
	var job AGYAccountPostSubmitSyncJob
	s.DB.First(&job)
	if got, err := s.ClaimAGYPostSubmissionSyncJob(ctx, job.ID, job.NextRunAt.Add(-time.Millisecond)); err != nil || got != nil {
		t.Fatal("claimed before due", err)
	}
	for i := 1; i <= 5; i++ {
		claimed, err := s.ClaimAGYPostSubmissionSyncJob(ctx, job.ID, job.NextRunAt)
		if err != nil || claimed == nil || claimed.AttemptCount != i {
			t.Fatal(claimed, err)
		}
		if again, err := s.ClaimAGYPostSubmissionSyncJob(ctx, job.ID, job.NextRunAt); err != nil || again != nil {
			t.Fatal("double claim", err)
		}
		old := *claimed
		if err = s.FinishAGYPostSubmissionSyncJob(ctx, *claimed, "succeeded", "", job.NextRunAt.Add(time.Second), time.Time{}); err != nil {
			t.Fatal(err)
		}
		s.DB.First(&job, job.ID)
		if i < 5 && job.Status != "pending" {
			t.Fatal("success prevented subsequent observations", job.Status)
		}
		if i == 5 && job.Status != "succeeded" {
			t.Fatal("fifth observation not final", job.Status)
		}
		if err = s.FinishAGYPostSubmissionSyncJob(ctx, old, "failed", "stale completion", time.Now(), time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	s.DB.First(&job, job.ID)
	if job.SuccessCount != 5 || job.FailureCount != 0 {
		t.Fatal("stale finish changed counts", job)
	}
	manual, err := s.EnqueueAGYManualSync(ctx, account.ID, account.IdentityKey, sub.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.EnqueueAGYManualSync(ctx, account.ID, account.IdentityKey, sub.ID, now)
	if err != nil || again.ID != manual.ID {
		t.Fatal("manual request not coalesced", err)
	}
	claim, err := s.ClaimAGYPostSubmissionSyncJob(ctx, manual.ID, now)
	if err != nil || claim == nil {
		t.Fatal(err)
	}
	old := *claim
	if err = s.DeferClaimedAGYPostSubmissionSyncJob(ctx, *claim, now.Add(time.Second), now, "waiting"); err != nil {
		t.Fatal(err)
	}
	newer, err := s.ClaimAGYPostSubmissionSyncJob(ctx, manual.ID, now.Add(time.Second))
	if err != nil || newer == nil || newer.AttemptCount != 1 {
		t.Fatal("claim not refunded", err)
	}
	if err = s.FinishAGYPostSubmissionSyncJob(ctx, old, "failed", "old worker", now.Add(2*time.Second), time.Time{}); err != nil {
		t.Fatal(err)
	}
	current, _ := s.AGYAccountSyncJob(ctx, account.ID, manual.ID)
	if current.Status != "running" {
		t.Fatal("old worker finished new attempt", current)
	}
	if err = s.FinishAGYPostSubmissionSyncJob(ctx, *newer, "succeeded", "", now.Add(3*time.Second), time.Time{}); err != nil {
		t.Fatal(err)
	}
	current, _ = s.AGYAccountSyncJob(ctx, account.ID, manual.ID)
	if current.Status != "succeeded" || current.AttemptCount != 1 {
		t.Fatal("manual job repeated", current)
	}
}
func TestAGYTrendIncludesMoneyAndPreservesMissingZeroAndResets(t *testing.T) {
	service, owner, _ := agyFixture(t)
	s := service.Store
	ctx := context.Background()
	base := time.Now().UTC().Add(-time.Hour)
	sub := agyAccountFixtureSubmission(t, s, owner, "agy-trend@example.com", "100", "accepted", base.Add(-time.Minute))
	account := agyOnlyAccount(t, s, owner)
	currency := "CNY"
	values := []*float64{floatPtr(0), floatPtr(7.2), nil, floatPtr(14.4), floatPtr(0), floatPtr(7.2)}
	for i, value := range values {
		snap := AccountSnapshotValues{CostTotal: value, Currency: &currency}
		if err := s.RecordAGYAccountSnapshotWithInterval(ctx, account.ID, account.IdentityKey, sub.ID, snap, base.Add(time.Duration(i)*5*time.Minute), "UTC", 300); err != nil {
			t.Fatal(err)
		}
	}
	trend, err := s.AGYAccountTrend(ctx, account.ID, 7, 300)
	if err != nil {
		t.Fatal(err)
	}
	money := trend.Trend["cost_total_usd"]
	if len(money) != 3 || len(money[0]) != 2 || money[0][0].Value != 0 || money[0][1].Value != 1 || money[1][0].Value != 2 || money[2][0].Value != 0 {
		t.Fatal("wrong cumulative money segments", money)
	}
	page, err := s.AGYAccountSnapshotPage(ctx, account.ID, 7, 1, 50)
	if err != nil || page.Total != 6 || page.Items[2].CostTotalUSD != nil {
		t.Fatal("observation data lost", page, err)
	}
}
func floatPtr(value float64) *float64 { return &value }

func TestAGYAccountAdminSourcesAndClaimOwnership(t *testing.T) {
	service, owner, _ := agyFixture(t)
	s := service.Store
	ctx := context.Background()
	other := linkRoot(t, s, "agy-other-owner@example.com")
	now := time.Now().UTC().Truncate(time.Millisecond)
	sub := agyAccountFixtureSubmission(t, s, owner, "own-filter@example.com", "800", "accepted", now.Add(-time.Minute))
	agyAccountFixtureSubmission(t, s, other, "other-filter@example.com", "801", "accepted", now.Add(-30*time.Second))
	page, err := s.ListAGYAccounts(ctx, owner.ID, true, 1, "", "", "myself")
	if err != nil || page.Total != 1 || page.Items[0].UserID != idString(owner.ID) {
		t.Fatal("admin myself source invalid", page, err)
	}
	page, err = s.ListAGYAccounts(ctx, owner.ID, true, 1, "", "", idString(other.ID))
	if err != nil || page.Total != 1 || page.Items[0].UserID != idString(other.ID) {
		t.Fatal("admin owner source invalid", page, err)
	}
	page, err = s.ListAGYAccounts(ctx, owner.ID, true, 1, "", "", "none")
	if err != nil || page.Total != 0 {
		t.Fatal("admin none broadened", page, err)
	}
	if _, err = s.ListAGYAccounts(ctx, owner.ID, true, 1, "", "", "99999999"); err == nil {
		t.Fatal("unknown admin source accepted")
	}
	account := agyOnlyAccount(t, s, owner)
	job, err := s.EnqueueAGYManualSync(ctx, account.ID, account.IdentityKey, sub.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.ClaimAGYPostSubmissionSyncJob(ctx, job.ID, now)
	if err != nil || first == nil {
		t.Fatal(err)
	}
	if _, err = s.AGYPostSubmissionSyncTarget(ctx, *first); err != nil {
		t.Fatal("valid claim rejected", err)
	}
	if err = s.DeferClaimedAGYPostSubmissionSyncJob(ctx, *first, now.Add(time.Second), now, "waiting"); err != nil {
		t.Fatal(err)
	}
	second, err := s.ClaimAGYPostSubmissionSyncJob(ctx, job.ID, now.Add(time.Second))
	if err != nil || second == nil {
		t.Fatal(err)
	}
	if _, err = s.AGYPostSubmissionSyncTarget(ctx, *first); !errors.Is(err, ErrPostSubmissionSyncIneligible) {
		t.Fatal("old claim can save against replacement", err)
	}
	if _, err = s.AGYPostSubmissionSyncTarget(ctx, *second); err != nil {
		t.Fatal("replacement claim rejected", err)
	}
}
func TestAGYAccountScheduleSharesSettingsButNotClaudeState(t *testing.T) {
	service, owner, _ := agyFixture(t)
	s := service.Store
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	if err := s.PatchSettings(ctx, map[string]string{"account_sync_enabled": "true", "account_sync_website_username": "test-supplier", "account_sync_website_password": "fake-pass", "account_sync_interval_seconds": "300"}, owner.ID); err != nil {
		t.Fatal(err)
	}
	claim, err := s.ClaimScheduledAGYAccountSync(ctx, now)
	if err != nil || claim == nil {
		t.Fatal("initial AGY schedule missing", err)
	}
	var claude AccountSyncState
	if err = s.DB.First(&claude, 1).Error; err != nil || claude.LastStartedAt != nil || claude.Status == "running" {
		t.Fatal("AGY claimed Claude schedule", claude, err)
	}
	if err = s.PatchSettings(ctx, map[string]string{"account_sync_interval_seconds": "120"}, owner.ID); err != nil {
		t.Fatal(err)
	}
	done := now.Add(10 * time.Second)
	if err = s.FinishScheduledAGYAccountSync(ctx, *claim, done, "", time.Time{}, false, false); err != nil {
		t.Fatal(err)
	}
	var state AGYAccountSyncState
	s.DB.First(&state, 1)
	if state.Status != "succeeded" || state.NextRunAt == nil || !state.NextRunAt.Equal(done.Add(120*time.Second)) {
		t.Fatal("old schedule overwrote new interval", state)
	}
	newer, err := s.ClaimScheduledAGYAccountSync(ctx, *state.NextRunAt)
	if err != nil || newer == nil {
		t.Fatal(err)
	}
	if err = s.FinishScheduledAGYAccountSync(ctx, *claim, done.Add(180*time.Second), "stale failure", time.Time{}, false, false); err != nil {
		t.Fatal(err)
	}
	s.DB.First(&state, 1)
	if state.Status != "running" || state.LastError != "" || !state.LastStartedAt.Equal(newer.StartedAt) {
		t.Fatal("stale scheduled completion applied", state)
	}
}
