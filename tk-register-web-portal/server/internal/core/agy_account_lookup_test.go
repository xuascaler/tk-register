package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func TestAGYAccountLookupOwnerVendorProviderIsolation(t *testing.T) {
	service, owner, _ := agyFixture(t)
	s, ctx := service.Store, context.Background()
	at := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Hour)
	child := hierarchyChild(t, s, owner, "agy-lookup-child@example.com")
	own := agyAccountFixtureSubmission(t, s, owner, "shared@example.com", "860077", "accepted", at)
	agyAccountFixtureSubmission(t, s, child, "shared@example.com", "860078", "accepted", at.Add(time.Minute))
	agyAccountFixtureSubmission(t, s, child, "child-only@example.com", "860079", "accepted", at.Add(2*time.Minute))
	var vendor Vendor
	var version ProtocolVersion
	if err := s.DB.First(&vendor, own.VendorID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.First(&version).Error; err != nil {
		t.Fatal(err)
	}
	syncSubmission(t, s, owner.ID, vendor.ID, version.ID, "shared@example.com", "claude/cc-pro", "accepted", "701", at)
	syncSubmission(t, s, owner.ID, vendor.ID, version.ID, "claude-only@example.com", "claude/cc-pro", "accepted", "702", at.Add(time.Minute))
	otherVendor := Vendor{Code: "agy-lookup-other", Name: "Other vendor", BaseURL: "https://example.invalid", Enabled: true, Timezone: "UTC"}
	if err := s.DB.Create(&otherVendor).Error; err != nil {
		t.Fatal(err)
	}
	otherRemote := "860199"
	otherRow := AGYSyncedAccount{AccountKey: accountDigest(idString(owner.ID), idString(otherVendor.ID), "shared@example.com"), UserID: owner.ID, VendorID: otherVendor.ID, Account: "shared@example.com", Plan: "agy/pro", LatestSubmissionID: 9001, LatestSubmittedAt: at, SubmissionStatus: "accepted", RemoteID: &otherRemote, IdentityKey: "other-vendor-identity"}
	wrongProvider := AGYSyncedAccount{AccountKey: accountDigest(idString(owner.ID), idString(vendor.ID), "wrong-provider@example.com"), UserID: owner.ID, VendorID: vendor.ID, Account: "wrong-provider@example.com", Plan: "claude/cc-pro", LatestSubmissionID: 9002, LatestSubmittedAt: at, SubmissionStatus: "accepted", IdentityKey: "wrong-provider-identity"}
	for _, row := range []*AGYSyncedAccount{&otherRow, &wrongProvider} {
		if err := s.DB.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, query := range []struct {
		owner  uint64
		vendor string
		remote string
	}{{owner.ID, vendor.Code, "860077"}, {child.ID, vendor.Code, "860078"}, {owner.ID, otherVendor.Code, "860199"}} {
		got, err := s.LookupAGYSyncedAccountForUser(ctx, query.owner, query.vendor, " SHARED@EXAMPLE.COM ")
		if err != nil || got.RemoteID == nil || *got.RemoteID != query.remote || got.Plan != "agy/pro" || got.Snapshot != nil {
			t.Fatalf("lookup crossed owner/vendor/provider or invented a snapshot: %+v, %v", got, err)
		}
	}
	claude, err := s.LookupSyncedAccountForUser(ctx, owner.ID, vendor.Code, "shared@example.com")
	if err != nil || claude.RemoteID == nil || *claude.RemoteID != "701" || !strings.HasPrefix(claude.Plan, "claude/") {
		t.Fatal("AGY lookup affected the Claude account", claude, err)
	}
	// The owner is an administrator and this child is visible on the website.
	// Neither privilege expands the public lookup's exact ownership boundary.
	for _, name := range []string{"child-only@example.com", "claude-only@example.com", "wrong-provider@example.com", "shared", "%", "860077", "agy-xxxx-20261210001", "missing@example.com"} {
		if _, err := s.LookupAGYSyncedAccountForUser(ctx, owner.ID, vendor.Code, name); !errors.Is(err, ErrNotFound) {
			t.Fatalf("unexpected lookup match for %q: %v", name, err)
		}
	}
	if _, err := s.LookupAGYSyncedAccountForUser(ctx, 0, vendor.Code, "shared@example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatal("anonymous owner was accepted", err)
	}
	if _, err := s.LookupAGYSyncedAccountForUser(ctx, owner.ID, "missing-vendor", "shared@example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatal("missing vendor fell back to another vendor", err)
	}
	for _, name := range []string{"", " \t ", "has space@example.com", "has\u00a0space@example.com", "has\u2003space@example.com", "bad\x00@example.com", "bad\x7f@example.com", "bad\u0085@example.com", string([]byte{'x', 0xff, '@', 'y'}), strings.Repeat("a", 255), strings.Repeat("界", 85)} {
		if _, err := s.LookupAGYSyncedAccountForUser(ctx, owner.ID, vendor.Code, name); !IsValidationError(err) {
			t.Fatalf("invalid lookup identifier accepted: %q: %v", name, err)
		}
	}
}

func TestAGYAccountLookupRetainsSavedUsageAndCurrentIdentity(t *testing.T) {
	service, owner, _ := agyFixture(t)
	s, ctx := service.Store, context.Background()
	base := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Hour)
	accepted := agyAccountFixtureSubmission(t, s, owner, "usage@example.com", "860077", "accepted", base)
	row := agyOnlyAccount(t, s, owner)
	cost, currency, tokens, status, platform := 7.2, "CNY", int64(0), "active", "41169"
	errorMessage := "温州润晨 account warning; Authorization: Bearer snapshot-secret"
	values := AccountSnapshotValues{CostTotal: &cost, Currency: &currency, InputTokensTotal: &tokens, AccountStatus: &status, PlatformAccountID: &platform, SupplierRecordID: "860077", UpstreamErrorMessage: &errorMessage}
	collected := base.Add(10 * time.Minute)
	if err := s.RecordAGYAccountSnapshotWithInterval(ctx, row.ID, row.IdentityKey, accepted.ID, values, collected, "Asia/Shanghai", 300); err != nil {
		t.Fatal(err)
	}
	latest := agyAccountFixtureSubmission(t, s, owner, "Usage@Example.com", "", "failed", base.Add(time.Minute))
	if err := s.RecordAGYAccountFailure(ctx, row.ID, row.IdentityKey, accepted.ID, "温州润晨 collection failed; password=lookup-secret", collected.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err := s.LookupAGYSyncedAccountForUser(ctx, owner.ID, "tk-register-0", "usage@example.com")
	if err != nil || got.CurrentSubmissionID == nil || *got.CurrentSubmissionID != idString(accepted.ID) || got.LatestSubmissionID != idString(latest.ID) || got.SubmissionStatus != "failed" {
		t.Fatal("lost current/latest submission distinction", got, err)
	}
	if got.Snapshot == nil || got.Snapshot.CostTotalUSD == nil || *got.Snapshot.CostTotalUSD != 1 || got.Snapshot.CostTotal == nil || *got.Snapshot.CostTotal != 7.2 || got.Snapshot.InputTokensTotal == nil || *got.Snapshot.InputTokensTotal != 0 || got.Snapshot.OutputTokensTotal != nil || got.Snapshot.Usage5hPercent != nil {
		t.Fatal("lost currency, zero, or nullable values", got)
	}
	if got.LastSuccessAt == nil || !got.LastSuccessAt.Equal(collected) || got.LastAttemptAt == nil || !got.LastAttemptAt.Equal(collected.Add(time.Minute)) || !strings.Contains(got.LastError, "collection failed") || got.PlatformAccountID == nil || *got.PlatformAccountID != "41169" || got.RemoteID == nil || *got.RemoteID != "860077" {
		t.Fatal("lost last successful data, safe errors, or ID distinction", got)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"温州润晨", "shared-agy-vendor-secret", "secret_parameters", "snapshot-secret", "lookup-secret", "access_token", "refresh_token"} {
		if strings.Contains(string(encoded), private) {
			t.Fatal("account lookup exposed private submission content", private)
		}
	}
	if got.Snapshot.UpstreamErrorMessage == nil || !strings.Contains(*got.Snapshot.UpstreamErrorMessage, "account warning") {
		t.Fatal("AGY snapshot branding was not masked", got.Snapshot)
	}

	// A changed binding starts a new identity. Even a later timestamp from the
	// old identity must not become the new binding's current observation.
	changed := agyAccountFixtureSubmission(t, s, owner, "usage@example.com", "860088", "accepted", base.Add(2*time.Minute))
	current := agyOnlyAccount(t, s, owner)
	got, err = s.LookupAGYSyncedAccountForUser(ctx, owner.ID, "tk-register-0", "usage@example.com")
	if err != nil || got.ID != idString(row.ID) || got.Snapshot != nil || got.LastSuccessAt != nil || got.LastError != "" || got.PlatformAccountID != nil {
		t.Fatal("previous identity leaked into the new binding", got, err)
	}
	zero := 0.0
	newPlatform := "41200"
	values = AccountSnapshotValues{CostTotal: &zero, Currency: &currency, InputTokensTotal: &tokens, PlatformAccountID: &newPlatform, SupplierRecordID: "860088"}
	if err := s.RecordAGYAccountSnapshotWithInterval(ctx, current.ID, current.IdentityKey, changed.ID, values, base.Add(3*time.Minute), "Asia/Shanghai", 300); err != nil {
		t.Fatal(err)
	}
	got, err = s.LookupAGYSyncedAccountForUser(ctx, owner.ID, "tk-register-0", "usage@example.com")
	if err != nil || got.Snapshot == nil || got.Snapshot.CostTotal == nil || *got.Snapshot.CostTotal != 0 || got.Snapshot.CostTotalUSD == nil || *got.Snapshot.CostTotalUSD != 0 || !got.Snapshot.CollectedAt.Equal(base.Add(3*time.Minute)) {
		t.Fatal("current zero observation was replaced by old history", got, err)
	}
	values.CostTotal, values.Currency = nil, nil
	if err := s.RecordAGYAccountSnapshotWithInterval(ctx, current.ID, current.IdentityKey, changed.ID, values, base.Add(4*time.Minute), "Asia/Shanghai", 300); err != nil {
		t.Fatal(err)
	}
	got, err = s.LookupAGYSyncedAccountForUser(ctx, owner.ID, "tk-register-0", "usage@example.com")
	if err != nil || got.Snapshot == nil || got.Snapshot.CostTotal != nil || got.Snapshot.CostTotalUSD != nil || got.Snapshot.Currency != nil {
		t.Fatal("missing amount was invented as zero", got, err)
	}
}

func TestAGYAccountLookupReadsWithWritesDisabledAndDoesNotBackfill(t *testing.T) {
	service, owner, _ := agyFixture(t)
	s, ctx := service.Store, context.Background()
	at := time.Now().UTC().Add(-time.Hour)
	for i, status := range []string{"accepted", "running", "unknown", "failed"} {
		remote := ""
		if status == "accepted" {
			remote = "860077"
		}
		agyAccountFixtureSubmission(t, s, owner, status+"@example.com", remote, status, at.Add(time.Duration(i)*time.Minute))
	}
	observed := agyAccountFixtureSubmission(t, s, owner, "observed@example.com", "860088", "accepted", at.Add(4*time.Minute))
	var observedAccount AGYSyncedAccount
	if err := s.DB.Where("user_id = ? AND account = ?", owner.ID, observed.Account).First(&observedAccount).Error; err != nil {
		t.Fatal(err)
	}
	cost, currency := 7.2, "CNY"
	if err := s.RecordAGYAccountSnapshotWithInterval(ctx, observedAccount.ID, observedAccount.IdentityKey, observed.ID, AccountSnapshotValues{CostTotal: &cost, Currency: &currency}, at.Add(5*time.Minute), "UTC", 300); err != nil {
		t.Fatal(err)
	}
	// A submission without its projection simulates an incomplete historical
	// backfill. Lookup must not repair it or enqueue work while serving a read.
	orphan := AGYSubmission{UserID: owner.ID, VendorID: 1, CredentialID: 1, ContractVersion: 1, ClientRequestKey: "lookup-no-read-time-backfill", RequestHash: "fixture", Source: "api", CredentialSource: "json", Account: "unprojected@example.com", Plan: "agy/pro", Status: "accepted", ParametersJSON: "{}", CreatedAt: at}
	remote := "860099"
	orphan.RemoteID = &remote
	if err := s.DB.Create(&orphan).Error; err != nil {
		t.Fatal(err)
	}
	// Pin one SQLite connection so query_only covers every read in this check.
	err := s.DB.Connection(func(db *gorm.DB) error {
		if err := db.Exec("PRAGMA query_only = ON").Error; err != nil {
			return err
		}
		defer db.Exec("PRAGMA query_only = OFF")
		reader := &Store{DB: db}
		for _, status := range []string{"accepted", "running", "unknown", "failed"} {
			got, err := reader.LookupAGYSyncedAccountForUser(ctx, owner.ID, "tk-register-0", status+"@example.com")
			if err != nil {
				return err
			}
			if got.SubmissionStatus != status || got.Snapshot != nil || got.LastSuccessAt != nil || got.LastAttemptAt != nil || got.LastError != "" || got.PlatformAccountID != nil {
				t.Fatalf("unsynchronized account acquired invented data: %+v", got)
			}
			if status != "accepted" && (got.CurrentSubmissionID != nil || got.RemoteID != nil) {
				t.Fatalf("unaccepted account acquired an upstream identity: %+v", got)
			}
		}
		got, err := reader.LookupAGYSyncedAccountForUser(ctx, owner.ID, "tk-register-0", observed.Account)
		if err != nil {
			return err
		}
		if got.Snapshot == nil || got.Snapshot.CostTotalUSD == nil || *got.Snapshot.CostTotalUSD != 1 {
			t.Fatal("read-only lookup did not return the saved snapshot and exchange rate", got)
		}
		_, err = reader.LookupAGYSyncedAccountForUser(ctx, owner.ID, "tk-register-0", orphan.Account)
		if !errors.Is(err, ErrNotFound) {
			t.Fatal("lookup tried to materialize an account or job", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal("lookup attempted a database write", err)
	}
}
