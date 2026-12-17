package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/diagnostics"
	"goapi-tk-register/server/internal/supplier"
	"gorm.io/gorm"
)

// The AGY process shares website session/cooldown safeguards, but never takes
// the Claude collection lease or writes a Claude account/job/schedule table.
const agyAccountSyncLeaseKey = redisPrefix + "agy-account-sync:lease"

type agyAccountCollector interface {
	CollectAGY(context.Context, string, string) ([]supplier.Account, error)
	CollectAGYTargets(context.Context, string, string, []supplier.Target) ([]supplier.AccountResult, error)
}

func (a *app) agyCollector() agyAccountCollector {
	if a.agyAccountCollector != nil {
		return a.agyAccountCollector
	}
	if a.supplierClient != nil {
		return a.supplierClient
	}
	return supplier.NewClient()
}

func agyCollectionMessage(err error) string {
	if seconds, _, _, _ := supplier.RetryDetails(err); seconds > 0 {
		return supplierWaitMessage(err)
	}
	var upstream *supplier.Error
	if errors.As(err, &upstream) {
		switch upstream.Code {
		case supplier.CodeContractMismatch:
			return "The supplier website returned unsupported AGY account data. Previously collected data is retained."
		case supplier.CodeAccountNotFound:
			return "This AGY account was not found on the supplier website. Previously collected data is retained."
		case supplier.CodeAccountAmbiguous:
			return "More than one supplier record matches this AGY account. An administrator must check its identity."
		case supplier.CodeCredentialsInvalid, supplier.CodeSessionExpired:
			return "The supplier website login failed. Ask an administrator to check Account sync settings."
		case supplier.CodeTimeout:
			return "The supplier website timed out. Previously collected data is retained."
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "The supplier website timed out. Previously collected data is retained."
	}
	return "The AGY account could not be synchronized. Previously collected data is retained."
}

func agySelection(target core.AGYSyncedAccount) supplier.Target {
	selection := supplier.Target{Account: target.Account}
	if target.RemoteID != nil {
		selection.RecordID = strings.TrimSpace(*target.RemoteID)
	}
	return selection
}

func validateAGYRecord(target core.AGYSyncedAccount, record *supplier.Account) error {
	selection := agySelection(target)
	if record == nil || selection.RecordID == "" || record.ID != selection.RecordID || !strings.EqualFold(strings.TrimSpace(record.Account), strings.TrimSpace(target.Account)) || !strings.HasPrefix(record.Plan, "agy/") {
		return &supplier.Error{Code: supplier.CodeContractMismatch}
	}
	if target.SupplierRecordID != nil && strings.TrimSpace(*target.SupplierRecordID) != "" && record.ID != *target.SupplierRecordID {
		return &supplier.Error{Code: supplier.CodeContractMismatch}
	}
	if target.PlatformAccountID != nil && *target.PlatformAccountID != "" && record.PlatformAccountID != "" && *target.PlatformAccountID != record.PlatformAccountID {
		return &supplier.Error{Code: supplier.CodeContractMismatch}
	}
	return nil
}

func agyObservationTime(record *supplier.Account, now time.Time) time.Time {
	if record != nil && !record.CollectedAt.IsZero() && !record.CollectedAt.After(now) {
		return record.CollectedAt.UTC()
	}
	return now.UTC()
}

func (a *app) releaseAGYLease(token string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = releaseSend.Run(ctx, a.redis, []string{agyAccountSyncLeaseKey}, token).Err()
}

func (a *app) processAGYPostSubmissionSync(parent context.Context, now time.Time) error {
	deadline := time.Now().Add(55 * time.Second)
	ctx, cancel := context.WithDeadline(parent, deadline)
	defer cancel()
	if err := a.store.RecoverAGYPostSubmissionSyncJobs(ctx, now); err != nil {
		return err
	}
	job, err := a.store.NextAGYPostSubmissionSyncJob(ctx, now)
	if err != nil || job == nil {
		return err
	}
	token, err := randomToken()
	if err != nil {
		return err
	}
	locked, err := a.redis.SetNX(ctx, agyAccountSyncLeaseKey, token, 90*time.Second).Result()
	if err != nil {
		return err
	}
	if !locked {
		return a.store.DeferAGYPostSubmissionSyncJob(ctx, job.ID, now)
	}
	defer a.releaseAGYLease(token)
	job, err = a.store.ClaimAGYPostSubmissionSyncJob(ctx, job.ID, now)
	if err != nil || job == nil {
		return err
	}
	ctx = diagnostics.WithTrace(accountSyncTrace(ctx, "agy_"+job.Source+"_sync", 0, job.AccountID), diagnostics.Trace{JobID: job.ID, Attempt: job.AttemptCount})
	finish := func(status, message string, retryAt time.Time) error {
		persist, stop := pagePersistenceContext(deadline, 5*time.Second)
		defer stop()
		return a.store.FinishAGYPostSubmissionSyncJob(persist, *job, status, message, time.Now().UTC(), retryAt)
	}
	target, err := a.store.AGYPostSubmissionSyncTarget(ctx, *job)
	if err != nil {
		if errors.Is(err, core.ErrPostSubmissionSyncIneligible) || errors.Is(err, core.ErrAccountIdentityChanged) {
			return finish("skipped", "This sync request no longer refers to the current accepted submission.", time.Time{})
		}
		return finish("failed", "Account data could not be loaded. Previously collected data is retained.", time.Time{})
	}
	values, err := a.store.Settings(ctx)
	if err != nil {
		return finish("failed", "Account sync settings could not be loaded.", time.Time{})
	}
	username, password := values.String("account_sync_website_username"), values.String("account_sync_website_password")
	if username == "" || password == "" {
		return finish("failed", "Website login has not been configured by an administrator.", time.Time{})
	}
	selection := agySelection(target)
	collection, stop := context.WithTimeout(ctx, 40*time.Second)
	results, collectionErr := a.agyCollector().CollectAGYTargets(collection, username, password, []supplier.Target{selection})
	stop()
	var record *supplier.Account
	rowErr := collectionErr
	if collectionErr == nil && len(results) == 1 && pageTargetKey(results[0].Target) == pageTargetKey(selection) {
		record, rowErr = results[0].Account, results[0].Err
		if rowErr == nil {
			rowErr = validateAGYRecord(target, record)
		}
	} else if rowErr == nil {
		rowErr = &supplier.Error{Code: supplier.CodeContractMismatch}
	}
	seconds, retryAt, _, deferred := supplier.RetryDetails(rowErr)
	if seconds > 0 && retryAt.IsZero() {
		retryAt = time.Now().UTC().Add(time.Duration(seconds) * time.Second)
	}
	if seconds > 0 && deferred {
		persist, stop := pagePersistenceContext(deadline, 5*time.Second)
		defer stop()
		return a.store.DeferClaimedAGYPostSubmissionSyncJob(persist, *job, retryAt, time.Now().UTC(), agyCollectionMessage(rowErr))
	}
	persist, stopPersist := pagePersistenceContext(deadline, 5*time.Second)
	defer stopPersist()
	at := time.Now().UTC()
	status, message := "succeeded", ""
	if rowErr != nil {
		status, message = "failed", agyCollectionMessage(rowErr)
	}
	err = a.store.DB.WithContext(persist).Transaction(func(tx *gorm.DB) error {
		store := *a.store
		store.DB = tx
		if _, e := store.AGYPostSubmissionSyncTarget(persist, *job); e != nil {
			return e
		}
		var saveErr error
		if rowErr != nil {
			saveErr = store.RecordAGYAccountFailure(persist, target.ID, target.IdentityKey, *target.CurrentSubmissionID, message, at)
		} else {
			saveErr = store.RecordAGYAccountSnapshotWithInterval(persist, target.ID, target.IdentityKey, *target.CurrentSubmissionID, supplierAccountSnapshot(record), agyObservationTime(record, at), values.String("account_sync_timezone"), int(core.AccountSyncInterval(values)/time.Second), record.Plan)
		}
		if saveErr != nil {
			return saveErr
		}
		// Claim validation, observation and job completion commit together so a
		// recovered attempt cannot finish after a newer result has been saved.
		return store.FinishAGYPostSubmissionSyncJob(persist, *job, status, message, at, retryAt)
	})
	if err == nil {
		return nil
	}
	if errors.Is(err, core.ErrPostSubmissionSyncIneligible) || errors.Is(err, core.ErrAccountIdentityChanged) {
		status, message = "skipped", "This sync request no longer refers to the current accepted submission."
	} else if err != nil {
		status, message = "failed", "Account data could not be saved. Previously collected data is retained."
		// The same identity/submission guard protects failures as successes.
		failureErr := a.store.DB.WithContext(persist).Transaction(func(tx *gorm.DB) error {
			store := *a.store
			store.DB = tx
			if _, e := store.AGYPostSubmissionSyncTarget(persist, *job); e != nil {
				return e
			}
			if e := store.RecordAGYAccountFailure(persist, target.ID, target.IdentityKey, *target.CurrentSubmissionID, message, at); e != nil {
				return e
			}
			return store.FinishAGYPostSubmissionSyncJob(persist, *job, status, message, at, retryAt)
		})
		if errors.Is(failureErr, core.ErrPostSubmissionSyncIneligible) || errors.Is(failureErr, core.ErrAccountIdentityChanged) {
			status, message = "skipped", "This sync request no longer refers to the current accepted submission."
		} else {
			return failureErr
		}
	}
	return finish(status, message, retryAt)
}

func (a *app) processScheduledAGYAccountSync(parent context.Context, now time.Time) (resultErr error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	claim, err := a.store.ClaimScheduledAGYAccountSync(ctx, now)
	if err != nil || claim == nil {
		return err
	}
	message := ""
	updated, failed := 0, 0
	defer func() {
		if message == "" && resultErr != nil {
			message = agyCollectionMessage(resultErr)
		}
		_, retryAt, _, _ := supplier.RetryDetails(resultErr)
		finish, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := a.store.FinishScheduledAGYAccountSync(finish, *claim, time.Now().UTC(), message, retryAt, errors.Is(resultErr, errSyncBusy), updated > 0 && (failed > 0 || resultErr != nil)); err != nil && resultErr == nil {
			resultErr = err
		}
	}()
	token, err := randomToken()
	if err != nil {
		return err
	}
	locked, err := a.redis.SetNX(ctx, agyAccountSyncLeaseKey, token, 7*time.Minute).Result()
	if err != nil {
		return err
	}
	if !locked {
		return errSyncBusy
	}
	defer a.releaseAGYLease(token)
	values, err := a.store.Settings(ctx)
	if err != nil {
		return err
	}
	username, password := values.String("account_sync_website_username"), values.String("account_sync_website_password")
	if username == "" || password == "" {
		return errSyncNotConfigured
	}
	targets, err := a.store.AGYCollectionTargets(ctx, 0, 0)
	if err != nil || len(targets) == 0 {
		return err
	}
	ctx = accountSyncTrace(ctx, "agy_scheduled_sync", 0, 0)
	records, collectionErr := a.agyCollector().CollectAGY(ctx, username, password)
	partial, hasPartial := supplier.CollectionDetails(collectionErr)
	partialSafe := hasPartial && partial.PartialSafe
	byID := make(map[string]*supplier.Account, len(records))
	ambiguous := make(map[string]bool)
	for i := range records {
		if _, exists := byID[records[i].ID]; exists {
			ambiguous[records[i].ID] = true
		}
		byID[records[i].ID] = &records[i]
	}
	// Bounded persistence is separate from upstream cancellation, but always
	// finishes before the seven-minute work lease expires.
	persist, stop := context.WithTimeout(context.Background(), time.Minute)
	defer stop()
	for _, target := range targets {
		if target.CurrentSubmissionID == nil {
			continue
		}
		selection := agySelection(target)
		record := byID[selection.RecordID]
		rowErr := collectionErr
		if rowErr == nil || (partialSafe && record != nil && selection.RecordID != "") {
			if ambiguous[selection.RecordID] {
				rowErr = &supplier.Error{Code: supplier.CodeAccountAmbiguous}
			} else if record == nil {
				rowErr = &supplier.Error{Code: supplier.CodeAccountNotFound}
			} else {
				rowErr = validateAGYRecord(target, record)
			}
		}
		at := time.Now().UTC()
		if rowErr != nil {
			err = a.store.RecordAGYAccountFailure(persist, target.ID, target.IdentityKey, *target.CurrentSubmissionID, agyCollectionMessage(rowErr), at)
			failed++
		} else {
			err = a.store.RecordAGYAccountSnapshotWithInterval(persist, target.ID, target.IdentityKey, *target.CurrentSubmissionID, supplierAccountSnapshot(record), agyObservationTime(record, at), values.String("account_sync_timezone"), int(core.AccountSyncInterval(values)/time.Second), record.Plan)
			if err == nil {
				updated++
			} else if core.IsValidationError(err) {
				failed++
				err = a.store.RecordAGYAccountFailure(persist, target.ID, target.IdentityKey, *target.CurrentSubmissionID, "The supplier returned invalid AGY usage data. Previously collected data is retained.", at)
			}
		}
		if err != nil && !errors.Is(err, core.ErrAccountIdentityChanged) && !errors.Is(err, core.ErrPostSubmissionSyncIneligible) {
			message = "Could not save AGY account collection results."
			return err
		}
	}
	if failed > 0 {
		message = fmt.Sprintf("%d AGY account(s) could not be updated. Their last successful data is retained.", failed)
	}
	return collectionErr
}

// This entry is invoked only by the dedicated OS process, never by web run().
func (a *app) runAGYAccountWorker(ctx context.Context) {
	var workers sync.WaitGroup
	run := func(label string, task func(context.Context, time.Time) error) {
		defer workers.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			if err := task(ctx, time.Now().UTC()); err != nil && ctx.Err() == nil {
				log.Printf("AGY %s could not complete; check the saved sync status", label)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}
	workers.Add(3)
	go func() {
		defer workers.Done()
		a.runAGYAccountReasons(ctx)
	}()
	go run("automatic account sync", a.processAGYPostSubmissionSync)
	go run("scheduled account sync", a.processScheduledAGYAccountSync)
	workers.Wait()
}
