package main

import (
	"context"
	"testing"
	"time"

	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

func setupAGYReasonWorker(t *testing.T) (*app, core.AGYSyncedAccount, *mockReasonReader) {
	t.Helper()
	a, owner, _, _, account, _ := setupAGYAccountSync(t)
	configureSync(t, a, owner.ID, true)
	next := time.Now().UTC().Add(5 * time.Minute)
	if err := a.store.DB.Model(&core.AGYAccountSyncState{}).Where("id = 1").Update("next_run_at", next).Error; err != nil {
		t.Fatal(err)
	}
	status, cost := "login_failed", 25.0
	values := core.AccountSnapshotValues{SupplierRecordID: *account.RemoteID, AccountStatus: &status, UpstreamStatusRaw: &status, CostTotal: &cost}
	if err := a.store.RecordAGYAccountSnapshotWithInterval(t.Context(), account.ID, account.IdentityKey, *account.CurrentSubmissionID, values, time.Now().UTC(), "UTC", 300); err != nil {
		t.Fatal(err)
	}
	reader := &mockReasonReader{run: func(ctx context.Context, id, status string) (*string, error) {
		if id != *account.RemoteID || status != "login_failed" {
			t.Fatal("wrong supplier row or status")
		}
		reason := "Login unavailable"
		return &reason, nil
	}}
	a.accountReasonReader = reader
	return a, account, reader
}

func TestAGYReasonWorkerIndependentAndIdempotent(t *testing.T) {
	a, account, reader := setupAGYReasonWorker(t)
	ctx := t.Context()
	// Even identical numeric IDs in the two organizations must stay independent.
	for _, key := range []string{accountReasonCursorKey, accountReasonLeaseKey, accountSyncLeaseKey} {
		a.redis.Set(ctx, key, "12345", time.Minute)
	}
	for range 2 {
		if err := a.backfillAGYAccountReasons(ctx); err != nil {
			t.Fatal(err)
		}
	}
	got, err := a.store.AGYAccount(ctx, account.UserID, account.ID, false)
	if err != nil || reader.calls.Load() != 1 || got.Snapshot == nil || got.Snapshot.UpstreamErrorMessage == nil || *got.Snapshot.UpstreamErrorMessage != "Login unavailable" {
		t.Fatal("expected a single lookup of the current AGY observation", err, reader.calls.Load())
	}
	if a.redis.Exists(ctx, agyReasonLeaseKey, agyAccountSyncLeaseKey).Val() != 0 {
		t.Fatal("leaked an AGY lease")
	}
	for _, key := range []string{accountReasonCursorKey, accountReasonLeaseKey, accountSyncLeaseKey} {
		if a.redis.Get(ctx, key).Val() != "12345" {
			t.Fatal("modified a Claude key", key)
		}
	}
}

func TestAGYReasonWorkerYieldsToSync(t *testing.T) {
	for _, gate := range []string{"sync", "other-worker", "due", "disabled"} {
		t.Run(gate, func(t *testing.T) {
			a, account, reader := setupAGYReasonWorker(t)
			ctx := t.Context()
			switch gate {
			case "sync":
				a.redis.Set(ctx, agyAccountSyncLeaseKey, "other", time.Minute)
			case "other-worker":
				a.redis.Set(ctx, agyReasonLeaseKey, "other", time.Minute)
			case "due":
				if err := a.store.DB.Model(&core.AGYAccountSyncState{}).Where("id = 1").Update("next_run_at", time.Now().Add(5*time.Second)).Error; err != nil {
					t.Fatal(err)
				}
			case "disabled":
				configureSync(t, a, account.UserID, false)
			}
			if err := a.backfillAGYAccountReasons(ctx); err != nil || reader.calls.Load() != 0 {
				t.Fatal("background lookup ignored sync priority", err)
			}
		})
	}
}

func TestAGYReasonWorkerRetriesUnavailableSessionWithoutPollutingAccount(t *testing.T) {
	a, account, reader := setupAGYReasonWorker(t)
	ctx := t.Context()
	reader.run = func(context.Context, string, string) (*string, error) {
		return nil, supplier.ErrReasonSessionUnavailable
	}
	for range 3 {
		if err := a.backfillAGYAccountReasons(ctx); err != nil {
			t.Fatal(err)
		}
	}
	got, err := a.store.AGYAccount(ctx, account.UserID, account.ID, false)
	if err != nil || reader.calls.Load() != 1 || got.LastError != "" || got.Snapshot == nil || got.Snapshot.UpstreamErrorMessage != nil || got.Snapshot.CostTotal == nil || *got.Snapshot.CostTotal != 25 {
		t.Fatal("unexpected retry or change to account", err)
	}
	rows, err := a.store.MissingAGYAccountReasons(ctx, 0, 20)
	if err != nil || len(rows) != 1 {
		t.Fatal("unfinished reason not eligible", err)
	}
	key := agyReasonRetryKey(rows[0])
	if ttl := a.redis.TTL(ctx, key).Val(); ttl <= 0 || ttl > time.Minute || key == reasonRetryKey(rows[0]) {
		t.Fatal("missing isolated retry window", ttl)
	}
	a.redis.Del(ctx, key)
	reader.run = func(context.Context, string, string) (*string, error) {
		empty := ""
		return &empty, nil
	}
	for range 3 {
		if err := a.backfillAGYAccountReasons(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if reader.calls.Load() != 2 || a.redis.Exists(ctx, key).Val() != 0 {
		t.Fatal("explicitly empty success was retried or left a retry key")
	}
}
