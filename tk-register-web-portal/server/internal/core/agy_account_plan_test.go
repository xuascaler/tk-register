package core

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"
)

func TestAGYCurrentPlanUsesObservationsNotSuccessfulEdits(t *testing.T) {
	service, owner, _ := agyFixture(t)
	s, ctx := service.Store, context.Background()
	base := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Hour)
	sub := agyAccountFixtureSubmission(t, s, owner, "plan-order@example.com", "100", "accepted", base)
	target := agyOnlyAccount(t, s, owner)
	observe := func(offset int, plans ...string) {
		t.Helper()
		if err := s.RecordAGYAccountSnapshotWithInterval(ctx, target.ID, target.IdentityKey, sub.ID, AccountSnapshotValues{}, base.Add(time.Duration(offset)*time.Minute), "UTC", 300, plans...); err != nil {
			t.Fatal(err)
		}
	}
	edit := func(offset int, plan, status, identity string) {
		t.Helper()
		finished := base.Add(time.Duration(offset) * time.Minute)
		audit := AGYAccountEditAudit{AccountID: target.ID, SubmissionID: sub.ID, OwnerID: owner.ID, ActorID: owner.ID, VendorID: target.VendorID, IdentityKey: identity, RemoteID: *target.RemoteID,
			RequestID: fmt.Sprintf("plan-order-%d-%s", offset, status), Source: "web", Revision: "fixture", BeforeJSON: "{}", AfterJSON: "{}", AfterPlan: plan, Status: status, CreatedAt: finished.Add(-time.Second), FinishedAt: &finished}
		if err := s.DB.Create(&audit).Error; err != nil {
			t.Fatal(err)
		}
	}
	assertPlan := func(plan string) {
		t.Helper()
		got, err := s.CurrentAGYAccountPlan(ctx, target)
		if err != nil || got != plan {
			t.Fatalf("effective plan: want %s got %s: %v", plan, got, err)
		}
		detail, err := s.AGYAccount(ctx, owner.ID, target.ID, false)
		if err != nil || detail.Plan != plan {
			t.Fatal("detail disagrees with effective plan", detail.Plan, err)
		}
		list, err := s.ListAGYAccounts(ctx, owner.ID, false, 1, "", "", "all")
		if err != nil || len(list.Items) != 1 || list.Items[0].Plan != plan {
			t.Fatal("list disagrees with effective plan", err)
		}
		lookup, err := s.LookupAGYSyncedAccountForUser(ctx, owner.ID, "tk-register-0", target.Account)
		if err != nil || lookup.Plan != plan {
			t.Fatal("API lookup disagrees with effective plan", lookup.Plan, err)
		}
	}
	assertPlan("agy/pro")
	edit(0, "agy/ultra-5x", "updated", target.IdentityKey)
	assertPlan("agy/pro") // No observation: fall back to the accepted submission.
	observe(1, "agy/pro")
	edit(3, "agy/ultra-5x", "updated", target.IdentityKey)
	assertPlan("agy/pro")       // The successful edit has not been observed yet.
	observe(2, "agy/ultra-20x") // Late arrival before the confirmed edit.
	assertPlan("agy/ultra-20x")
	if err := s.EnsureAGYSyncedAccounts(ctx); err != nil {
		t.Fatal(err)
	}
	if current := agyOnlyAccount(t, s, owner); current.Plan != "agy/ultra-20x" || current.IdentityKey != target.IdentityKey {
		t.Fatal("startup restored the submission's old plan or changed identity")
	}
	observe(4, "agy/pro")
	assertPlan("agy/pro")
	edit(5, "agy/ultra-20x", "unknown", target.IdentityKey)
	edit(6, "agy/ultra-20x", "failed", target.IdentityKey)
	edit(7, "agy/ultra-20x", "updated", "another-identity")
	assertPlan("agy/pro")
	observe(8) // New usage without a plan cannot erase the last observed plan.
	assertPlan("agy/pro")
	observe(9, "agy/ultra") // Legacy supplier plans remain readable.
	assertPlan("agy/ultra")
	edit(9, "agy/ultra-5x", "updated", target.IdentityKey)
	assertPlan("agy/ultra") // Even an equally timed edit is not an observation.
	var original AGYSubmission
	if err := s.DB.First(&original, sub.ID).Error; err != nil || original.Plan != "agy/pro" {
		t.Fatal("effective plan changed the historical submission", err)
	}
}

func TestAGYObservedPlanPreservesIdentityHistoryAndCredentialUpdates(t *testing.T) {
	s, owner, target, raw, originalAuth := agyAuthUpdateFixture(t)
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Millisecond)
	var original AGYSubmission
	if err := s.DB.First(&original, *target.CurrentSubmissionID).Error; err != nil {
		t.Fatal(err)
	}
	platform, status := "41169", "active"
	values := AccountSnapshotValues{SupplierRecordID: *target.RemoteID, PlatformAccountID: &platform, AccountStatus: &status}
	if err := s.RecordAGYAccountSnapshotWithInterval(ctx, target.ID, target.IdentityKey, original.ID, values, at, "UTC", 300, "agy/ultra-5x"); err != nil {
		t.Fatal(err)
	}
	// A late observation can add its historic value, but cannot roll back the
	// newer effective plan. A later legacy observation has no invented plan.
	if err := s.RecordAGYAccountSnapshotWithInterval(ctx, target.ID, target.IdentityKey, original.ID, values, at.Add(-time.Second), "UTC", 300, "agy/pro"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordAGYAccountSnapshotWithInterval(ctx, target.ID, target.IdentityKey, original.ID, values, at.Add(time.Second), "UTC", 300); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureAGYSchema(ctx); err != nil {
		t.Fatal(err)
	}
	current := agyOnlyAccount(t, s, owner)
	if current.Plan != "agy/ultra-5x" || current.IdentityKey != target.IdentityKey || current.PlatformAccountID == nil || *current.PlatformAccountID != platform || current.LastSuccessAt == nil {
		t.Fatal("plan change or startup reconciliation replaced account identity/status", current)
	}
	page, err := s.AGYAccountSnapshotPage(ctx, current.ID, 7, 1, 50)
	if err != nil || page.Total != 3 {
		t.Fatal("plan change lost usage history", page.Total, err)
	}
	var observed []AGYAccountSnapshot
	if err = s.DB.Order("collected_at").Find(&observed).Error; err != nil || len(observed) != 3 || observed[0].Plan == nil || *observed[0].Plan != "agy/pro" || observed[1].Plan == nil || *observed[1].Plan != "agy/ultra-5x" || observed[2].Plan != nil {
		t.Fatal("snapshot plan did not preserve observed versus missing values", err)
	}
	for _, read := range []func() (AccountDTO, error){
		func() (AccountDTO, error) { return s.AGYAccount(ctx, owner.ID, current.ID, false) },
		func() (AccountDTO, error) {
			return s.LookupAGYSyncedAccountForUser(ctx, owner.ID, "tk-register-0", current.Account)
		},
	} {
		got, err := read()
		if err != nil || got.Plan != current.Plan {
			t.Fatal("account reads disagree on current plan", got.Plan, err)
		}
	}
	editable, err := s.AGYWebAuthJSONTarget(ctx, owner.ID, current.ID, false)
	if err != nil || editable.Plan != current.Plan {
		t.Fatal("current plan was rejected because the submission retained its original plan", err)
	}
	audit, err := s.BeginAGYAuthJSONUpdate(ctx, editable, owner.ID, "agy-plan-change-auth", "web", nil, nil, raw)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CheckAGYAuthJSONUpdate(ctx, editable, audit.ID, *editable.RemoteID); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.FinishAGYAuthJSONUpdate(ctx, audit, "updated", *editable.RemoteID, "", at.Add(2*time.Second)); err != nil || !ok {
		t.Fatal("credential update after changed plan failed", ok, err)
	}
	var originalAfter AGYSubmission
	var authAfter AGYAccountAuthJSONAudit
	if err := s.DB.First(&originalAfter, original.ID).Error; err != nil || !reflect.DeepEqual(original, originalAfter) {
		t.Fatal("plan sync modified historical submit", err)
	}
	if err := s.DB.First(&authAfter, originalAuth.ID).Error; err != nil || !reflect.DeepEqual(originalAuth, authAfter) {
		t.Fatal("plan sync modified historical credentials", err)
	}
	// A failed newer submission must not supply the current plan or identity.
	failed := agyAccountFixtureSubmission(t, s, owner, target.Account, "", "failed", at.Add(3*time.Second))
	if err := s.DB.Model(&failed).Update("plan", "agy/ultra-20x").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureAGYSyncedAccounts(ctx); err != nil {
		t.Fatal(err)
	}
	current = agyOnlyAccount(t, s, owner)
	if current.Plan != "agy/ultra-5x" || current.IdentityKey != target.IdentityKey || *current.CurrentSubmissionID != original.ID || current.LatestSubmissionID != failed.ID {
		t.Fatal("failed submit changed effective plan or current binding")
	}
}

func TestAGYPlanChangeKeepsExistingIdentityOnSameBindingResubmit(t *testing.T) {
	service, owner, _ := agyFixture(t)
	s, ctx := service.Store, context.Background()
	base := time.Now().UTC().Add(-time.Hour)
	first := agyAccountFixtureSubmission(t, s, owner, "plan-stable@example.com", "100", "accepted", base)
	before := agyOnlyAccount(t, s, owner)
	if err := s.RecordAGYAccountSnapshotWithInterval(ctx, before.ID, before.IdentityKey, first.ID, AccountSnapshotValues{}, base.Add(time.Minute), "UTC", 300, "agy/ultra-20x"); err != nil {
		t.Fatal(err)
	}
	second := agyAccountFixtureSubmission(t, s, owner, before.Account, "100", "accepted", base.Add(2*time.Minute))
	if err := s.DB.Model(&second).Update("plan", "agy/ultra-5x").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureAGYSyncedAccounts(ctx); err != nil {
		t.Fatal(err)
	}
	after := agyOnlyAccount(t, s, owner)
	if after.ID != before.ID || after.IdentityKey != before.IdentityKey || after.Plan != "agy/ultra-20x" || *after.CurrentSubmissionID != second.ID {
		t.Fatal("same bound account changed identity when its submit plan differed", after)
	}
	got, err := s.AGYAccount(ctx, owner.ID, after.ID, false)
	if err != nil || got.Snapshot == nil {
		t.Fatal("prior usage history became inaccessible", err)
	}
	other := agyAccountFixtureSubmission(t, s, owner, "new-plan-account@example.com", "101", "accepted", base.Add(3*time.Minute))
	var newAccount AGYSyncedAccount
	if err := s.DB.Where("current_submission_id = ?", other.ID).First(&newAccount).Error; err != nil || newAccount.IdentityKey == before.IdentityKey {
		t.Fatal("a different account reused an old identity", err)
	}
}

func TestAGYSnapshotPlanMigrationDoesNotInventHistoricalPlan(t *testing.T) {
	service, owner, _ := agyFixture(t)
	s, ctx := service.Store, context.Background()
	base := time.Now().UTC().Add(-time.Hour)
	sub := agyAccountFixtureSubmission(t, s, owner, "legacy-plan@example.com", "100", "accepted", base)
	account := agyOnlyAccount(t, s, owner)
	if err := s.RecordAGYAccountSnapshotWithInterval(ctx, account.ID, account.IdentityKey, sub.ID, AccountSnapshotValues{}, base.Add(time.Minute), "UTC", 300); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Migrator().DropColumn(&AGYAccountSnapshot{}, "Plan"); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureAGYSchema(ctx); err != nil {
		t.Fatal(err)
	}
	var rows []AGYAccountSnapshot
	if err := s.DB.Find(&rows).Error; err != nil || len(rows) != 1 || rows[0].Plan != nil || rows[0].IdentityKey != account.IdentityKey {
		t.Fatal("migration lost historical observations or invented their plan", err)
	}
	current := agyOnlyAccount(t, s, owner)
	if current.Plan != sub.Plan || current.IdentityKey != account.IdentityKey {
		t.Fatal("legacy plan fallback or identity changed during migration")
	}
}
