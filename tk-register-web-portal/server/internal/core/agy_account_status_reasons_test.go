package core

import (
	"testing"
	"time"
)

func agyReasonFixture(t *testing.T) (*Store, AGYSyncedAccount, AccountReasonTarget, time.Time) {
	t.Helper()
	service, owner, _ := agyFixture(t)
	s := service.Store
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	sub := agyAccountFixtureSubmission(t, s, owner, "reason@example.com", "860077", "accepted", at.Add(-time.Minute))
	account := agyOnlyAccount(t, s, owner)
	status, cost := "login_failed", 12.5
	values := AccountSnapshotValues{SupplierRecordID: *sub.RemoteID, AccountStatus: &status, UpstreamStatusRaw: &status, CostTotal: &cost}
	if err := s.RecordAGYAccountSnapshotWithInterval(t.Context(), account.ID, account.IdentityKey, sub.ID, values, at, "UTC", 300); err != nil {
		t.Fatal(err)
	}
	targets, err := s.MissingAGYAccountReasons(t.Context(), 0, 20)
	if err != nil || len(targets) != 1 || targets[0].SupplierRecordID != *sub.RemoteID || targets[0].Status != status {
		t.Fatal(targets, err)
	}
	return s, account, targets[0], at
}

func TestAGYReasonBackfillAndStateTransitions(t *testing.T) {
	s, account, target, at := agyReasonFixture(t)
	ctx := t.Context()
	if err := s.RecordAGYAccountFailure(ctx, account.ID, account.IdentityKey, *account.CurrentSubmissionID, "later failure", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if saved, err := s.SaveAGYAccountReason(ctx, target, "login error password=private"); err != nil || !saved {
		t.Fatal(saved, err)
	}
	if saved, err := s.SaveAGYAccountReason(ctx, target, "duplicate"); err != nil || saved {
		t.Fatal(saved, err)
	}
	dto, err := s.AGYAccount(ctx, account.UserID, account.ID, false)
	if err != nil || dto.Snapshot == nil || dto.Snapshot.CostTotal == nil || *dto.Snapshot.CostTotal != 12.5 ||
		!dto.LastSuccessAt.Equal(at) || !dto.LastAttemptAt.Equal(at.Add(time.Minute)) || dto.LastError != "later failure" {
		t.Fatal("backfill changed the last observation or collection error", dto, err)
	}
	var count int64
	if err := s.DB.Model(&AGYAccountSnapshot{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatal("backfill created a snapshot", count, err)
	}
	reason, empty, manual := "login error password=[redacted]", "", "new reason"
	observe := func(status, raw string, supplied, want *string, waiting bool) {
		t.Helper()
		at = at.Add(5 * time.Minute)
		values := AccountSnapshotValues{AccountStatus: &status, UpstreamStatusRaw: &raw, UpstreamErrorMessage: supplied}
		if err := s.RecordAGYAccountSnapshotWithInterval(ctx, account.ID, account.IdentityKey, *account.CurrentSubmissionID, values, at, "UTC", 300); err != nil {
			t.Fatal(err)
		}
		dto, err := s.AGYAccount(ctx, account.UserID, account.ID, false)
		if err != nil || dto.Snapshot == nil {
			t.Fatal(dto, err)
		}
		got := dto.Snapshot.UpstreamErrorMessage
		if (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Fatalf("unexpected reason for %s/%s: %v", status, raw, got)
		}
		rows, err := s.MissingAGYAccountReasons(ctx, 0, 20)
		if err != nil || len(rows) > 1 || (len(rows) == 1) != waiting {
			t.Fatal(status, rows, err)
		}
	}
	observe("login_failed", "login_failed", nil, &reason, false)
	observe("login_failed", "login_failed", &manual, &manual, false)
	observe("login_failed", "login_failed", &empty, &empty, false)
	observe("login_failed", "login_failed", nil, &empty, false)
	observe("login_failed", "different_raw_state", nil, nil, true)
	observe("banned", "ban", nil, nil, true)
	observe("bound_failed", "bound_failed", nil, nil, true)
	observe("sync_failed", "sync_failed", nil, nil, true)
	observe("offline", "offline", &manual, &manual, false)
	observe("active", "using", nil, nil, false)
	observe("offline", "offline", nil, nil, true)
	if saved, err := s.SaveAGYAccountReason(ctx, target, "stale"); err != nil || saved {
		t.Fatal("backfill should discard stale responses", err)
	}
	var original AGYAccountSnapshot
	if err := s.DB.First(&original, target.SnapshotID).Error; err != nil || original.UpstreamErrorMessage == nil || *original.UpstreamErrorMessage != reason {
		t.Fatal("historical reason was modified", err)
	}
}

func TestAGYReasonEligibilityAndStaleResponses(t *testing.T) {
	s, account, target, _ := agyReasonFixture(t)
	ctx := t.Context()
	if rows, err := s.MissingAGYAccountReasons(ctx, account.ID, 10); err != nil || len(rows) != 0 {
		t.Fatal("ignored cursor", rows, err)
	}
	replaced, otherID, older, changedStatus, changedRaw := target, target, target, target, target
	replaced.IdentityKey = "replaced"
	otherID.SupplierRecordID = "111"
	older.SnapshotID++
	changedStatus.Status = "offline"
	changedRaw.UpstreamStatusRaw = "offline"
	for _, stale := range []AccountReasonTarget{replaced, otherID, older, changedStatus, changedRaw} {
		if saved, err := s.SaveAGYAccountReason(ctx, stale, "wrong account"); err != nil || saved {
			t.Fatal(saved, err)
		}
	}
	for _, change := range []struct {
		model          any
		id             uint64
		field          string
		value, restore any
	}{
		{&AGYSyncedAccount{}, account.ID, "current_submission_id", nil, *account.CurrentSubmissionID},
		{&AGYSyncedAccount{}, account.ID, "remote_id", "22", *account.RemoteID},
		{&AGYSyncedAccount{}, account.ID, "supplier_record_id", nil, target.SupplierRecordID},
		{&Vendor{}, account.VendorID, "enabled", false, true},
		{&User{}, account.UserID, "status", "disabled", "active"},
		{&AGYAccountSnapshot{}, target.SnapshotID, "upstream_error_message", "manual", nil},
		{&AGYAccountSnapshot{}, target.SnapshotID, "upstream_status_raw", nil, target.UpstreamStatusRaw},
		{&AGYAccountSnapshot{}, target.SnapshotID, "account_status", "unknown", target.Status},
	} {
		update := func(value any) {
			t.Helper()
			if err := s.DB.Model(change.model).Where("id = ?", change.id).UpdateColumn(change.field, value).Error; err != nil {
				t.Fatal(err)
			}
		}
		update(change.value)
		if rows, err := s.MissingAGYAccountReasons(ctx, 0, 10); err != nil || len(rows) != 0 {
			t.Fatal(change.field, rows, err)
		}
		if saved, err := s.SaveAGYAccountReason(ctx, target, "stale"); err != nil || saved {
			t.Fatal(change.field, saved, err)
		}
		update(change.restore)
	}
	if saved, err := s.SaveAGYAccountReason(ctx, target, ""); err != nil || !saved {
		t.Fatal("empty lookup should persist", saved, err)
	}
	if rows, err := s.MissingAGYAccountReasons(ctx, 0, 10); err != nil || len(rows) != 0 {
		t.Fatal("empty lookup should not repeat", rows, err)
	}
}
