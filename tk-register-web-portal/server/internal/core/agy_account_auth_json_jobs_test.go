package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestAGYAuthJSONSyncSourcesQueueDistinctJobsAndObserveFiveTimes(t *testing.T) {
	s, owner, target, raw, _ := agyAuthUpdateFixture(t)
	ctx := context.Background()
	for i, source := range []string{"json", "oauth", "refresh_token"} {
		audit, err := s.BeginAGYAuthJSONUpdate(ctx, target, owner.ID, "agy-auth-job-"+source, "web", nil, nil, raw, source)
		if err != nil || audit.CredentialSource != source {
			t.Fatal("web credential source was not retained", err)
		}
		at := time.Now().UTC().Add(time.Duration(i) * time.Second).Truncate(time.Millisecond)
		if current, err := s.FinishAGYAuthJSONUpdate(ctx, audit, "updated", *target.RemoteID, "", at); err != nil || !current {
			t.Fatal("success did not atomically queue sync", err)
		}
		job, err := s.AGYAccountAuthJSONSyncJob(ctx, target.ID, audit.ID)
		if err != nil || job.AuthJSONAuditID == nil || *job.AuthJSONAuditID != audit.ID || job.EditAuditID != nil || job.SubmissionTriggerID != nil || job.Source != "auth_json" || job.NextRunAt.Sub(job.CreatedAt) != 10*time.Second {
			t.Fatal("wrong auth job trigger or initial schedule", job, err)
		}
		var saved AGYAccountAuthJSONAudit
		if err := s.DB.First(&saved, audit.ID).Error; err != nil || saved.RefreshStatus != "queued" {
			t.Fatal("successful audit did not indicate queued sync", err)
		}
		again, err := enqueueAGYAuthJSONSyncTx(s.DB, saved, target, at.Add(time.Second))
		if err != nil || again.ID != job.ID {
			t.Fatal("same credential operation queued twice", err)
		}
		for round := 1; round <= 5; round++ {
			claim, err := s.ClaimAGYPostSubmissionSyncJob(ctx, job.ID, job.NextRunAt)
			if err != nil || claim == nil || claim.AttemptCount != round {
				t.Fatal("credential job could not be claimed", err)
			}
			if _, err := s.AGYPostSubmissionSyncTarget(ctx, *claim); err != nil {
				t.Fatal("valid credential update is ineligible", err)
			}
			status := "succeeded"
			if round == 2 {
				status = "failed"
			}
			if err := s.FinishAGYPostSubmissionSyncJob(ctx, *claim, status, "", job.NextRunAt, time.Time{}); err != nil {
				t.Fatal(err)
			}
			previousRun := job.NextRunAt
			job, err = s.AGYAccountAuthJSONSyncJob(ctx, target.ID, audit.ID)
			if err != nil || round < 5 && (job.Status != "pending" || job.NextRunAt.Sub(previousRun) != 10*time.Second) || round == 5 && job.Status != "succeeded" {
				t.Fatal("credential job did not observe five times at the edit interval", job, err)
			}
			if err := s.FinishAGYPostSubmissionSyncJob(ctx, *claim, "failed", "old round", job.NextRunAt, time.Time{}); err != nil {
				t.Fatal(err)
			}
		}
		final, err := s.AGYAccountAuthJSONSyncJob(ctx, target.ID, audit.ID)
		if err != nil || final.SuccessCount != 4 || final.FailureCount != 1 {
			t.Fatal("stale claim changed observation counters", final, err)
		}
	}
	var edits, jobs int64
	s.DB.Model(&AGYAccountEditAudit{}).Count(&edits)
	s.DB.Model(&AGYAccountPostSubmitSyncJob{}).Count(&jobs)
	if edits != 0 || jobs != 4 {
		t.Fatal("credential update invented edits or duplicate jobs", edits, jobs)
	}
	for _, source := range []string{"oauth", "refresh_token"} {
		id, rev := uint64(1), uint64(1)
		if _, err := s.BeginAGYAuthJSONUpdate(ctx, target, owner.ID, "api-invalid-source-"+source, "api", &id, &rev, raw, source); err == nil {
			t.Fatal("API accepted a non-JSON credential source")
		}
	}
}

func TestAGYAuthJSONSyncOnlyQueuesCurrentConfirmedOperation(t *testing.T) {
	for _, mode := range []string{"failed", "unknown", "rejected", "newer-pending", "changed-binding", "job-failure"} {
		t.Run(mode, func(t *testing.T) {
			s, owner, target, raw, _ := agyAuthUpdateFixture(t)
			ctx := context.Background()
			audit, err := s.BeginAGYAuthJSONUpdate(ctx, target, owner.ID, "auth-job-outcome", "web", nil, nil, raw)
			if err != nil {
				t.Fatal(err)
			}
			status := mode
			switch mode {
			case "newer-pending":
				_, err = s.BeginAGYAuthJSONUpdate(ctx, target, owner.ID, "auth-job-newer-pending", "web", nil, nil, raw)
				status = "updated"
			case "changed-binding":
				err = s.DB.Model(&target).Update("identity_key", "changed").Error
				status = "updated"
			case "job-failure":
				err = s.DB.Callback().Create().Before("gorm:create").Register("fail_auth_sync_job", func(tx *gorm.DB) {
					if tx.Statement.Table == "agy_account_post_submit_sync_jobs" {
						tx.AddError(errors.New("injected job storage failure"))
					}
				})
				t.Cleanup(func() { s.DB.Callback().Create().Remove("fail_auth_sync_job") })
				status = "updated"
			}
			if err != nil {
				t.Fatal(err)
			}
			before := agyOnlyAccount(t, s, owner)
			_, err = s.FinishAGYAuthJSONUpdate(ctx, audit, status, *target.RemoteID, "", time.Now().UTC())
			if mode == "job-failure" && err == nil || mode != "job-failure" && err != nil {
				t.Fatal("wrong finish outcome", err)
			}
			if _, err := s.AGYAccountAuthJSONSyncJob(ctx, target.ID, audit.ID); !errors.Is(err, ErrNotFound) {
				t.Fatal("unsuccessful, stale or rolled-back operation queued work", err)
			}
			var saved AGYAccountAuthJSONAudit
			if err := s.DB.First(&saved, audit.ID).Error; err != nil {
				t.Fatal(err)
			}
			if saved.RefreshStatus != "" || mode == "job-failure" && (saved.Status != "pending" || saved.FinishedAt != nil) {
				t.Fatal("failed job transaction partially updated audit")
			}
			if !reflect.DeepEqual(before, agyOnlyAccount(t, s, owner)) {
				t.Fatal("unsuccessful or stale completion changed account projection")
			}
		})
	}
}

func TestAGYAuthJSONSyncRejectsSupersededAuditAndRecoveredClaim(t *testing.T) {
	s, owner, target, raw, _ := agyAuthUpdateFixture(t)
	ctx, at := context.Background(), time.Now().UTC().Truncate(time.Millisecond)
	audit, err := s.BeginAGYAuthJSONUpdate(ctx, target, owner.ID, "auth-claim-original", "web", nil, nil, raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishAGYAuthJSONUpdate(ctx, audit, "updated", *target.RemoteID, "", at); err != nil {
		t.Fatal(err)
	}
	job, _ := s.AGYAccountAuthJSONSyncJob(ctx, target.ID, audit.ID)
	claim, err := s.ClaimAGYPostSubmissionSyncJob(ctx, job.ID, job.NextRunAt)
	if err != nil || claim == nil {
		t.Fatal(err)
	}
	if err := s.RecoverAGYPostSubmissionSyncJobs(ctx, job.NextRunAt.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AGYPostSubmissionSyncTarget(ctx, *claim); !errors.Is(err, ErrPostSubmissionSyncIneligible) {
		t.Fatal("recovered old attempt can still save", err)
	}
	job, _ = s.AGYAccountAuthJSONSyncJob(ctx, target.ID, audit.ID)
	claim, err = s.ClaimAGYPostSubmissionSyncJob(ctx, job.ID, job.NextRunAt)
	if err != nil || claim == nil {
		t.Fatal(err)
	}
	for i, status := range []string{"failed", "updated"} {
		newer, err := s.BeginAGYAuthJSONUpdate(ctx, target, owner.ID, fmt.Sprintf("auth-claim-newer-%d", i), "web", nil, nil, raw)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.FinishAGYAuthJSONUpdate(ctx, newer, status, *target.RemoteID, "", at.Add(time.Duration(i+1)*time.Second)); err != nil {
			t.Fatal(err)
		}
		_, err = s.AGYPostSubmissionSyncTarget(ctx, *claim)
		if status == "failed" && err != nil || status == "updated" && !errors.Is(err, ErrPostSubmissionSyncIneligible) {
			t.Fatal("newer audit eligibility does not follow confirmed credentials", status, err)
		}
	}
}

func TestAGYEditWithCredentialsKeepsOneEditSyncTrigger(t *testing.T) {
	s, owner, target, raw, _ := agyAuthUpdateFixture(t)
	ctx, at := context.Background(), time.Now().UTC().Truncate(time.Millisecond)
	auth, err := s.BeginAGYAuthJSONUpdate(ctx, target, owner.ID, "auth-before-account-edit", "web", nil, nil, raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishAGYAuthJSONUpdate(ctx, auth, "updated", *target.RemoteID, "", at); err != nil {
		t.Fatal(err)
	}
	job, err := s.AGYAccountAuthJSONSyncJob(ctx, target.ID, auth.ID)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := s.ClaimAGYPostSubmissionSyncJob(ctx, job.ID, job.NextRunAt)
	if err != nil || claim == nil {
		t.Fatal(err)
	}
	form := agyEditForm(t, s, target)
	input := agyEditInput(form)
	input.AuthJSON = raw
	op, err := s.BeginAGYAccountEdit(ctx, target, owner.ID, "edit-replaces-auth", input)
	if err != nil {
		t.Fatal(err)
	}
	if current, err := s.FinishAGYAccountEdit(ctx, op, "updated", *target.RemoteID, "", at.Add(time.Second)); err != nil || !current {
		t.Fatal("edit with credentials did not finish", err)
	}
	if op.Audit.AuthJSONAuditID == nil {
		t.Fatal("edit lost its credential audit")
	}
	if _, err := s.AGYAccountAuthJSONSyncJob(ctx, target.ID, *op.Audit.AuthJSONAuditID); !errors.Is(err, ErrNotFound) {
		t.Fatal("one edit also created a duplicate auth sync task", err)
	}
	if editJob, err := s.AGYAccountEditSyncJob(ctx, target.ID, op.Audit.ID); err != nil || editJob.AuthJSONAuditID != nil {
		t.Fatal("edit did not keep its independent edit trigger", err)
	}
	if _, err := s.AGYPostSubmissionSyncTarget(ctx, *claim); !errors.Is(err, ErrPostSubmissionSyncIneligible) {
		t.Fatal("old auth observation stayed eligible after edit replaced credentials", err)
	}
}

func TestAGYAuthJSONSyncMigrationPreservesSubmitAndEditJobs(t *testing.T) {
	s, _, target, _, _ := agyAuthUpdateFixture(t)
	ctx, now := context.Background(), time.Now().UTC()
	audit := agyEditJobAudit(t, s, target, now, "updated")
	if _, err := enqueueAGYPostEditSyncTx(s.DB, audit, target, now); err != nil {
		t.Fatal(err)
	}
	var before []AGYAccountPostSubmitSyncJob
	if err := s.DB.Order("id").Find(&before).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Migrator().DropIndex(&AGYAccountPostSubmitSyncJob{}, "idx_agy_sync_auth_trigger"); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Migrator().DropColumn(&AGYAccountPostSubmitSyncJob{}, "AuthJSONAuditID"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.EnsureAGYSchema(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var after []AGYAccountPostSubmitSyncJob
	if err := s.DB.Order("id").Find(&after).Error; err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("auth trigger migration changed historical jobs", err)
	}
	if !s.DB.Migrator().HasIndex(&AGYAccountPostSubmitSyncJob{}, "idx_agy_sync_auth_trigger") {
		t.Fatal("credential trigger uniqueness missing")
	}
	conn, err := s.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	db, err := gorm.Open(mysql.New(mysql.Config{Conn: conn, SkipInitializeWithVersion: true}), &gorm.Config{DryRun: true, DisableAutomaticPing: true, SkipDefaultTransaction: true, Logger: logger.New(log.New(&output, "", 0), logger.Config{LogLevel: logger.Info})})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().AddColumn(&AGYAccountPostSubmitSyncJob{}, "AuthJSONAuditID"); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().CreateIndex(&AGYAccountPostSubmitSyncJob{}, "idx_agy_sync_auth_trigger"); err != nil {
		t.Fatal(err)
	}
	ddl := output.String()
	if !strings.Contains(ddl, "ADD `auth_json_audit_id` bigint unsigned") || !strings.Contains(ddl, "CREATE UNIQUE INDEX `idx_agy_sync_auth_trigger`") || strings.Contains(ddl, "NOT NULL") {
		t.Fatal("MySQL auth trigger migration is not nullable and unique", ddl)
	}
}
