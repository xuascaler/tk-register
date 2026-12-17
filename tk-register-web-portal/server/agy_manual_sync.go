package main

import (
	"context"
	"errors"
	"net/http"
	"time"

	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

// Manual reads finish in the HTTP request, like Claude's account-list sync.
// The AGY lease also excludes its independent background workers; Claude's
// lease, tasks and collection paths are never used here.
func (a *app) acquireAGYManualSyncLease(ctx context.Context, token string) error {
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		locked, err := a.redis.SetNX(wait, agyAccountSyncLeaseKey, token, 90*time.Second).Result()
		if err != nil {
			if wait.Err() != nil {
				return errSyncBusy
			}
			return err
		}
		if locked {
			return nil
		}
		select {
		case <-wait.Done():
			return errSyncBusy
		case <-ticker.C:
		}
	}
}

func (a *app) syncAGYAccount(w http.ResponseWriter, r *http.Request, viewerID uint64, admin bool, target core.AGYSyncedAccount, values core.Values) {
	deadline := time.Now().Add(57 * time.Second)
	ctx, cancel := context.WithDeadline(accountSyncTrace(r.Context(), "agy_manual_sync", viewerID, target.ID), deadline)
	defer cancel()
	token, err := randomToken()
	if err != nil {
		internal(w)
		return
	}
	if err = a.acquireAGYManualSyncLease(ctx, token); err != nil {
		if errors.Is(err, errSyncBusy) {
			fail(w, 409, "SYNC_RUNNING", "An AGY account sync is still running. Please try again shortly.")
		} else {
			internal(w)
		}
		return
	}
	defer a.releaseAGYLease(token)
	selection := agySelection(target)
	collection, stop := context.WithTimeout(ctx, 40*time.Second)
	results, rowErr := a.agyCollector().CollectAGYTargets(supplier.WithStatusReasons(collection), values.String("account_sync_website_username"), values.String("account_sync_website_password"), []supplier.Target{selection})
	stop()
	var record *supplier.Account
	if rowErr == nil {
		if len(results) != 1 || pageTargetKey(results[0].Target) != pageTargetKey(selection) {
			rowErr = &supplier.Error{Code: supplier.CodeContractMismatch}
		} else {
			record, rowErr = results[0].Account, results[0].Err
			if rowErr == nil {
				rowErr = validateAGYRecord(target, record)
			}
		}
	}
	if seconds, _, _, deferred := supplier.RetryDetails(rowErr); seconds > 0 && deferred {
		supplierWaitFailure(w, rowErr)
		return
	}
	persist, stopPersist := pagePersistenceContext(deadline, 5*time.Second)
	defer stopPersist()
	at := time.Now().UTC()
	if rowErr != nil {
		err = a.store.RecordAGYAccountFailure(persist, target.ID, target.IdentityKey, *target.CurrentSubmissionID, agyCollectionMessage(rowErr), at)
	} else {
		err = a.store.RecordAGYAccountSnapshotWithInterval(persist, target.ID, target.IdentityKey, *target.CurrentSubmissionID, supplierAccountSnapshot(record), agyObservationTime(record, at), values.String("account_sync_timezone"), int(core.AccountSyncInterval(values)/time.Second), record.Plan)
		if err != nil && !errors.Is(err, core.ErrAccountIdentityChanged) {
			// Like the background collector, retain the last successful snapshot
			// while recording a safe error for malformed or unpersistable data.
			failureErr := a.store.RecordAGYAccountFailure(persist, target.ID, target.IdentityKey, *target.CurrentSubmissionID, "Account data could not be saved. Previously collected data is retained.", at)
			if errors.Is(failureErr, core.ErrAccountIdentityChanged) {
				err = failureErr
			}
		}
	}
	if errors.Is(err, core.ErrAccountIdentityChanged) {
		fail(w, 409, "ACCOUNT_CHANGED", "The account submission changed during synchronization. Refresh the account and try again.")
		return
	}
	if err != nil {
		internal(w)
		return
	}
	if rowErr != nil {
		if !supplierWaitFailure(w, rowErr) {
			fail(w, 502, "ACCOUNT_SYNC_FAILED", agyCollectionMessage(rowErr))
		}
		return
	}
	account, err := a.store.AGYAccount(persist, viewerID, target.ID, admin)
	if err != nil {
		vendorFailure(w, err)
		return
	}
	response := map[string]any{"account": account}
	if results[0].ReasonError != nil {
		// The account was saved successfully. This warning belongs only to the
		// initiating browser and must not be persisted as an account sync error.
		response["message"] = "Account data updated, but the supplier reason could not be retrieved."
	}
	ok(w, response)
}
