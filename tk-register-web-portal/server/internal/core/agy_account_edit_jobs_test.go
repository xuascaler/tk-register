package core

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"gorm.io/gorm"
)

func agyEditJobAudit(t *testing.T, s *Store, account AGYSyncedAccount, at time.Time, status string) AGYAccountEditAudit {
	t.Helper()
	audit := AGYAccountEditAudit{AccountID: account.ID, SubmissionID: *account.CurrentSubmissionID, OwnerID: account.UserID, ActorID: account.UserID, VendorID: account.VendorID,
		IdentityKey: account.IdentityKey, RemoteID: *account.RemoteID, RequestID: fmt.Sprintf("edit-job-%d-%s", at.UnixNano(), status), Source: "web", Revision: "fixture", BeforeJSON: "{}", AfterJSON: "{}", AfterPlan: "agy/ultra-5x", Status: status, CreatedAt: at.Add(-time.Second), FinishedAt: &at}
	if err := s.DB.Create(&audit).Error; err != nil {
		t.Fatal(err)
	}
	return audit
}

func TestAGYEditSyncJobDeduplicatesEditAndObservesFiveTimes(t *testing.T) {
	service, owner, _ := agyFixture(t)
	s, ctx := service.Store, context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	agyAccountFixtureSubmission(t, s, owner, "edit-job@example.com", "123", "accepted", now.Add(-time.Minute))
	account := agyOnlyAccount(t, s, owner)
	audit := agyEditJobAudit(t, s, account, now, "updated")
	var job AGYAccountPostSubmitSyncJob
	if err := s.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		job, err = enqueueAGYPostEditSyncTx(tx, audit, account, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	again, err := enqueueAGYPostEditSyncTx(s.DB, audit, account, now.Add(time.Second))
	if err != nil || again.ID != job.ID || job.SubmissionTriggerID != nil || job.EditAuditID == nil || *job.EditAuditID != audit.ID || job.NextRunAt.Sub(job.CreatedAt) != 10*time.Second {
		t.Fatal("edit job was duplicated or conflated with submit trigger", job, again, err)
	}
	var count int64
	if err := s.DB.Model(&AGYAccountPostSubmitSyncJob{}).Count(&count).Error; err != nil || count != 2 {
		t.Fatal("submission and edit must each retain their own job", count, err)
	}
	for i := 1; i <= 5; i++ {
		claimed, err := s.ClaimAGYPostSubmissionSyncJob(ctx, job.ID, job.NextRunAt)
		if err != nil || claimed == nil || claimed.AttemptCount != i {
			t.Fatal("edit claim failed", claimed, err)
		}
		if _, err := s.AGYPostSubmissionSyncTarget(ctx, *claimed); err != nil {
			t.Fatal("successful edit did not resolve its accepted account", err)
		}
		if err := s.FinishAGYPostSubmissionSyncJob(ctx, *claimed, "succeeded", "", job.NextRunAt, time.Time{}); err != nil {
			t.Fatal(err)
		}
		job, err = s.AGYAccountEditSyncJob(ctx, account.ID, audit.ID)
		if err != nil || job.SuccessCount != i || (i < 5 && job.Status != "pending") || (i == 5 && job.Status != "succeeded") {
			t.Fatal("edit did not follow the submit observation schedule", job, err)
		}
		// An old completion cannot change a later queued/completed round.
		if err := s.FinishAGYPostSubmissionSyncJob(ctx, *claimed, "failed", "stale", job.NextRunAt, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	job, err = s.AGYAccountEditSyncJob(ctx, account.ID, audit.ID)
	if err != nil || job.FailureCount != 0 || job.SuccessCount != 5 {
		t.Fatal("stale result changed edit counters", job, err)
	}
}

func TestAGYEditSyncJobRequiresCurrentSuccessfulEdit(t *testing.T) {
	service, owner, _ := agyFixture(t)
	s, ctx := service.Store, context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	agyAccountFixtureSubmission(t, s, owner, "edit-current@example.com", "123", "accepted", now.Add(-time.Minute))
	account := agyOnlyAccount(t, s, owner)
	audit := agyEditJobAudit(t, s, account, now, "updated")
	job, err := enqueueAGYPostEditSyncTx(s.DB, audit, account, now)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimAGYPostSubmissionSyncJob(ctx, job.ID, job.NextRunAt)
	if err != nil || claimed == nil {
		t.Fatal(err)
	}
	for i, status := range []string{"rejected", "failed", "unknown"} {
		audit := agyEditJobAudit(t, s, account, now.Add(time.Duration(i+1)*time.Second), status)
		if _, err := enqueueAGYPostEditSyncTx(s.DB, audit, account, now); !errors.Is(err, ErrAccountIdentityChanged) {
			t.Fatal("unconfirmed edit queued an observation job", status, err)
		}
	}
	if _, err := s.AGYPostSubmissionSyncTarget(ctx, *claimed); err != nil {
		t.Fatal("unsuccessful later edits superseded confirmed edit", err)
	}
	newer := agyEditJobAudit(t, s, account, now.Add(5*time.Second), "updated")
	if _, err := s.AGYPostSubmissionSyncTarget(ctx, *claimed); !errors.Is(err, ErrPostSubmissionSyncIneligible) {
		t.Fatal("old edit remained eligible after a newer successful edit", err)
	}
	newJob, err := enqueueAGYPostEditSyncTx(s.DB, newer, account, now.Add(5*time.Second))
	if err != nil || newJob.ID == job.ID {
		t.Fatal("new successful edit did not get its own job", err)
	}
	newClaim, err := s.ClaimAGYPostSubmissionSyncJob(ctx, newJob.ID, newJob.NextRunAt)
	if err != nil || newClaim == nil {
		t.Fatal(err)
	}
	if _, err := s.AGYPostSubmissionSyncTarget(ctx, *newClaim); err != nil {
		t.Fatal("new edit was not eligible", err)
	}
	if err := s.DB.Model(&newer).Update("status", "unknown").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.AGYPostSubmissionSyncTarget(ctx, *newClaim); !errors.Is(err, ErrPostSubmissionSyncIneligible) {
		t.Fatal("job accepted edit with unconfirmed result", err)
	}
}

func TestAGYEditSyncRecoveryAndMigrationPreserveExistingJobs(t *testing.T) {
	service, owner, _ := agyFixture(t)
	s, ctx := service.Store, context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	agyAccountFixtureSubmission(t, s, owner, "edit-recover@example.com", "123", "accepted", now.Add(-time.Minute))
	account := agyOnlyAccount(t, s, owner)
	// Simulate a pre-edit-job schema with a historical submission trigger.
	if err := s.DB.Migrator().DropIndex(&AGYAccountPostSubmitSyncJob{}, "idx_agy_sync_edit_trigger"); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Migrator().DropColumn(&AGYAccountPostSubmitSyncJob{}, "EditAuditID"); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureAGYSchema(ctx); err != nil {
		t.Fatal(err)
	}
	var submit AGYAccountPostSubmitSyncJob
	if err := s.DB.Where("source = ?", "submit").First(&submit).Error; err != nil || submit.EditAuditID != nil || submit.SubmissionTriggerID == nil {
		t.Fatal("job migration modified original submit trigger", err)
	}
	audit := agyEditJobAudit(t, s, account, now, "updated")
	job, err := enqueueAGYPostEditSyncTx(s.DB, audit, account, now)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := s.ClaimAGYPostSubmissionSyncJob(ctx, job.ID, job.NextRunAt)
	if err != nil || claim == nil {
		t.Fatal(err)
	}
	recovery := job.NextRunAt.Add(3 * time.Minute)
	if err := s.RecoverAGYPostSubmissionSyncJobs(ctx, recovery); err != nil {
		t.Fatal(err)
	}
	job, err = s.AGYAccountEditSyncJob(ctx, account.ID, audit.ID)
	if err != nil || job.Status != "pending" || job.FailureCount != 1 || !job.NextRunAt.Equal(recovery.Add(10*time.Second)) {
		t.Fatal("interrupted edit job was not recovered on submit schedule", job, err)
	}
	newClaim, err := s.ClaimAGYPostSubmissionSyncJob(ctx, job.ID, job.NextRunAt)
	if err != nil || newClaim == nil || newClaim.AttemptCount != 2 {
		t.Fatal("recovered edit could not be claimed", newClaim, err)
	}
	if _, err := s.AGYPostSubmissionSyncTarget(ctx, *claim); !errors.Is(err, ErrPostSubmissionSyncIneligible) {
		t.Fatal("recovered stale claim could still write", err)
	}
	if _, err := s.AGYPostSubmissionSyncTarget(ctx, *newClaim); err != nil {
		t.Fatal("fresh recovery claim could not write", err)
	}
}
