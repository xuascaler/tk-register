package core

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestAGYBillExportScopesAndFreezesDistinctAccounts(t *testing.T) {
	s, owner, admin, vendor, version, now := billExportFixture(t)
	ctx := context.Background()
	child := hierarchyChild(t, s, owner, "agy-export-child@example.com")
	grandchild := hierarchyChild(t, s, child, "agy-export-grandchild@example.com")
	for i, user := range []User{child, grandchild, admin} {
		agyAccountFixtureSubmission(t, s, user, "agy-"+idString(user.ID)+"@example.com", idString(user.ID+100), "accepted", now.Add(time.Duration(i)*time.Second))
	}
	first := agyOnlyAccount(t, s, child)
	second := agyOnlyAccount(t, s, grandchild)
	// The same owner and email in Claude belong to another account namespace.
	syncSubmission(t, s, child.ID, vendor.ID, version.ID, first.Account, "claude/cc-pro", "accepted", "300", now)
	latest := now.Add(time.Hour)
	agyAccountFixtureSubmission(t, s, child, first.Account, "", "failed", latest)
	for i, item := range []struct {
		account  AGYSyncedAccount
		identity string
		id, plan string
	}{
		{first, first.IdentityKey, "1001", "agy/ultra-20x"},
		{first, first.IdentityKey, "", ""},
		{first, "other-binding", "1002", "agy/pro"},
		{second, second.IdentityKey, "1003", "unrecognized"},
	} {
		snap := AGYAccountSnapshot{AccountID: item.account.ID, IdentityKey: item.identity, SnapshotDate: "2026-11-12", CollectedAt: now.Add(time.Duration(i) * time.Minute), Plan: &item.plan,
			DataSource: "website", AccountSnapshotValues: AccountSnapshotValues{PlatformAccountID: &item.id}}
		if err := s.DB.Create(&snap).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DB.Model(&second).Updates(map[string]any{"platform_account_id": "1004", "plan": "agy/ultra"}).Error; err != nil {
		t.Fatal(err)
	}
	opts := AGYBillExportOptions{UsageSource: "raw"}
	if _, err := s.CreateAGYBillExport(ctx, admin.ID, owner.ID, "2026-11-10", "2026-11-11", now, opts); !IsValidationError(err) {
		t.Fatal("empty direct selection accepted", err)
	}
	opts.IncludeSubUsers = true
	job, err := s.CreateAGYBillExportForUsers(ctx, admin.ID, []uint64{owner.ID, child.ID, owner.ID}, "2026-11-10", "2026-11-11", now, opts)
	if err != nil || job.UsageSource != "cache" || job.AccountCount != 2 {
		t.Fatalf("selection or ordinary-admin source mismatch: %+v %v", job, err)
	}
	if len(job.Users) != 2 || job.Users[0].UserID != owner.ID || job.Users[0].Email != owner.Email || job.Users[1].UserID != child.ID || job.Users[1].Email != child.Email {
		t.Fatalf("incorrect user selection: %+v", job.Users)
	}
	if err := s.DB.Model(&AGYSyncedAccount{}).Where("id = ?", first.ID).Updates(map[string]any{"user_id": admin.ID, "account": "changed@example.com", "identity_key": "new-binding", "plan": "agy/pro", "platform_account_id": "1005"}).Error; err != nil {
		t.Fatal(err)
	}
	selected, err := s.AGYBillExportAccounts(ctx, job.ID)
	if err != nil || len(selected) != 2 {
		t.Fatal("expected exactly two distinct accounts", len(selected), err)
	}
	a, b := selected[0], selected[1]
	if a.Username != child.Email || a.AccountEmail != first.Account || a.IdentityKey != first.IdentityKey || a.Plan != "agy/ultra-20x" || a.PlatformAccountID == nil || *a.PlatformAccountID != "1001" || a.LatestSubmittedAt == nil || !a.LatestSubmittedAt.Equal(latest) {
		t.Fatalf("wrong frozen identity or snapshot fallback: %+v", a)
	}
	if b.Username != grandchild.Email || b.Plan != "agy/pro" || b.PlatformAccountID == nil || *b.PlatformAccountID != "1004" {
		t.Fatalf("wrong accepted plan fallback or current platform ID: %+v", b)
	}
	if other, err := s.BillExportAccounts(ctx, job.ID); err != nil || len(other) != 0 {
		t.Fatal("AGY accounts in Claude selection", err)
	}
}

func TestAGYBillExportOriginalDailyRowsAndSourceIsolation(t *testing.T) {
	s, owner, admin, vendor, version, now := billExportFixture(t)
	ctx := context.Background()
	agyAccountFixtureSubmission(t, s, owner, "rows@example.com", "8001", "accepted", now)
	account := agyOnlyAccount(t, s, owner)
	syncSubmission(t, s, owner.ID, vendor.ID, version.ID, account.Account, "claude/cc-pro", "accepted", "8002", now)
	if err := s.DB.Model(&admin).Update("is_super_admin", true).Error; err != nil {
		t.Fatal(err)
	}
	create := func(source string) AGYBillExportJob {
		t.Helper()
		j, err := s.CreateAGYBillExport(ctx, admin.ID, owner.ID, "2026-11-10", "2026-11-11", now, AGYBillExportOptions{UsageSource: source})
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	for _, opts := range []AGYBillExportOptions{{UsageSource: "modified"}, {UsageSource: "unexpected"}} {
		if _, err := s.CreateAGYBillExport(ctx, admin.ID, owner.ID, "2026-11-10", "2026-11-11", now, opts); !IsValidationError(err) {
			t.Fatal("invalid options accepted", opts, err)
		}
	}
	cache, raw := create("cache"), create("")
	claude, err := s.CreateBillExport(ctx, admin.ID, owner.ID, "2026-11-10", "2026-11-11", now, BillExportOptions{UsageSource: "cache"})
	if err != nil || cache.ID != claude.ID {
		t.Fatal("expected independent IDs for Claude and AGY", err)
	}
	if cache.UsageSource != "cache" || raw.UsageSource != "raw" || claude.UsageSource != "modified" {
		t.Fatal("incorrect data sources", cache.UsageSource, raw.UsageSource, claude.UsageSource)
	}
	for _, day := range []AGYAccountUsageDay{
		{AccountID: account.ID, IdentityKey: account.IdentityKey, UsageDate: "2026-11-10", LastSuccessAt: &now, LastError: "later failed attempt"},
		{AccountID: account.ID, IdentityKey: "previous-binding", UsageDate: "2026-11-10", LastSuccessAt: &now},
		{AccountID: account.ID, IdentityKey: account.IdentityKey, UsageDate: "2026-11-09", LastSuccessAt: &now},
		{AccountID: account.ID, IdentityKey: account.IdentityKey, UsageDate: "2026-11-11"},
	} {
		if err := s.DB.Create(&day).Error; err != nil {
			t.Fatal(err)
		}
		row := AGYAccountDailyUsage{DayID: day.ID, Model: "gemini", InputTokens: "18446744073709551616", OutputTokens: "2", CacheReadTokens: "3", CacheWriteTokens: "4", CostCNY: "7.125"}
		if err := s.DB.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DB.Model(&account).Update("identity_key", "new-binding").Error; err != nil {
		t.Fatal(err)
	}
	rows, err := s.AGYBillExportRows(ctx, cache.ID)
	if err != nil || len(rows) != 1 || rows[0].Model != "gemini" || rows[0].CostCNY != "7.125" || rows[0].UsageDate != "2026-11-10" || rows[0].InputTokens != "18446744073709551616" || rows[0].CacheWriteTokens != "4" {
		t.Fatal("wrong AGY usage or precision", rows, err)
	}
	if rows, err := s.AGYBillExportRows(ctx, raw.ID); err != nil || len(rows) != 0 {
		t.Fatal("read cached AGY lines for Raw", err)
	}
	if rows, err := s.ModifiedBillExportRows(ctx, claude.ID); err != nil || len(rows) != 0 {
		t.Fatal("read cached AGY lines for Claude", err)
	}
	if accounts, err := s.BillExportAccounts(ctx, claude.ID); err != nil || len(accounts) != 1 || accounts[0].Plan != "claude/cc-pro" {
		t.Fatal("incorrect Claude snapshot", err)
	}
	if err := s.DB.Model(&admin).Update("is_super_admin", false).Error; err != nil {
		t.Fatal(err)
	}
	for _, read := range []func(context.Context, uint64, uint64) (AGYBillExportJob, error){s.AGYBillExport, s.AGYBillExportData} {
		if _, err := read(ctx, admin.ID, raw.ID); !errors.Is(err, ErrNotFound) {
			t.Fatal("raw revealed after demotion", err)
		}
		if _, err := read(ctx, admin.ID, cache.ID); err != nil {
			t.Fatal("cache inaccessible after demotion", err)
		}
		if _, err := read(ctx, owner.ID, cache.ID); !errors.Is(err, ErrNotFound) {
			t.Fatal("member accessed admin cache", err)
		}
	}
	if recent, err := s.RecentAGYBillExports(ctx, admin.ID); err != nil || len(recent) != 1 || recent[0].ID != cache.ID {
		t.Fatal("list visibility mismatch", err)
	}
}

func TestAGYBillExportUpgradePreservesClaudeArtifacts(t *testing.T) {
	s, owner, admin, vendor, version, now := billExportFixture(t)
	ctx := context.Background()
	syncSubmission(t, s, owner.ID, vendor.ID, version.ID, "legacy-claude@example.com", "claude/cc-pro", "accepted", "701", now)
	job, err := s.CreateBillExport(ctx, admin.ID, owner.ID, "2026-11-10", "2026-11-11", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Model(&job).Updates(map[string]any{"status": "completed", "artifact": []byte("PK-legacy"), "report_json": "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, model := range []any{&AGYBillExportAccount{}, &AGYBillExportUser{}, &AGYBillExportJob{}} {
		if err := s.DB.Migrator().DropTable(model); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := s.EnsureAGYSchema(ctx); err != nil {
			t.Fatal(err)
		}
	}
	old, err := s.BillExportData(ctx, admin.ID, job.ID)
	if err != nil || s.DB.Migrator().HasColumn(&BillExportJob{}, "organization") || old.UsageSource != "modified" || old.ReportJSON != "{}" || string(old.Artifact) != "PK-legacy" {
		t.Fatalf("legacy job changed on upgrade: %+v %v", old, err)
	}
	if !s.DB.Migrator().HasConstraint(&AGYBillExportAccount{}, "LocalAccount") || !s.DB.Migrator().HasConstraint(&AGYBillExportAccount{}, "Job") {
		t.Fatal("missing AGY-specific snapshot foreign keys")
	}
}

func TestAGYBillExportLeaseRecoveryAndExpirationAreIndependent(t *testing.T) {
	s, owner, admin, vendor, version, now := billExportFixture(t)
	ctx := context.Background()
	agyAccountFixtureSubmission(t, s, owner, "agy@example.com", "8001", "accepted", now)
	syncSubmission(t, s, owner.ID, vendor.ID, version.ID, "claude@example.com", "claude/cc-pro", "accepted", "8002", now)
	create := func() AGYBillExportJob {
		t.Helper()
		j, err := s.CreateAGYBillExport(ctx, admin.ID, owner.ID, "2026-11-10", "2026-11-11", now)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	job := create()
	claude, err := s.CreateBillExport(ctx, admin.ID, owner.ID, "2026-11-10", "2026-11-11", now)
	if err != nil || claude.ID != job.ID {
		t.Fatal("expected same IDs in independent queues", err)
	}
	const first = "agy-first-worker-token"
	const second = "agy-second-worker-token"
	const third = "agy-third-worker-token"
	claim := func(at time.Time, token string, attempt int) {
		t.Helper()
		c, err := s.ClaimAGYBillExport(ctx, at, at.Add(BillExportLeaseDuration), token)
		if err != nil {
			t.Fatal(err)
		}
		if attempt == 0 {
			if c != nil {
				t.Fatalf("claimed unavailable job %d", c.ID)
			}
			return
		}
		if c == nil || c.ID != job.ID || c.LeaseToken != token || c.Status != "fetching" || c.AttemptCount != attempt || len(c.Users) != 1 || c.Users[0].UserID != owner.ID {
			t.Fatalf("incorrect job claim: %+v", c)
		}
	}
	claim(now, first, 1)
	if err := s.SetAGYBillExportStage(ctx, job.ID, first, "filtering"); err != nil {
		t.Fatal(err)
	}
	deadline := now.Add(BillExportLeaseDuration)
	claim(deadline.Add(-time.Second), second, 0)
	result := BillExportResult{MatchedAccountCount: 1, RowCount: 1, TotalCNY: "1.25", ReportJSON: "{}", Artifact: []byte("PK-test")}
	if err := s.CompleteAGYBillExport(ctx, job.ID, first, result, deadline); !errors.Is(err, ErrBillExportClaimLost) {
		t.Fatal("expired lease could publish", err)
	}
	claim(deadline, second, 2)
	for _, err := range []error{
		s.SetAGYBillExportStage(ctx, job.ID, first, "filtering"),
		s.FailAGYBillExport(ctx, job.ID, first, "FAILED", "stale", deadline),
		s.DeferAGYBillExport(ctx, job.ID, first, deadline, "stale"),
		s.CompleteAGYBillExport(ctx, job.ID, first, result, deadline),
	} {
		if !errors.Is(err, ErrBillExportClaimLost) {
			t.Fatal("stale worker changed reclaimed job", err)
		}
	}
	next := deadline.Add(time.Minute)
	if err := s.DeferAGYBillExport(ctx, job.ID, second, next, "busy"); err != nil {
		t.Fatal(err)
	}
	claim(next.Add(-time.Second), third, 0)
	claim(next, third, 3)
	if err := s.CompleteAGYBillExport(ctx, job.ID, third, BillExportResult{}, next); !IsValidationError(err) {
		t.Fatal("accepted invalid result", err)
	}
	if err := s.CompleteAGYBillExport(ctx, job.ID, third, result, next); err != nil {
		t.Fatal(err)
	}
	meta, err := s.AGYBillExport(ctx, admin.ID, job.ID)
	if err != nil || meta.Status != "completed" || meta.TotalCNY != "1.25" || meta.ReportJSON != "" || meta.Artifact != nil || meta.LeaseToken != "" || meta.LeaseUntil != nil {
		t.Fatalf("wrong metadata: %+v %v", meta, err)
	}
	full, err := s.AGYBillExportData(ctx, admin.ID, job.ID)
	if err != nil || full.ReportJSON != "{}" || string(full.Artifact) != "PK-test" || !full.ExpiresAt.Equal(next.Add(BillExportRetention)) {
		t.Fatal("missing saved artifact or invalid expiry", err)
	}
	waiting := create()
	if err := s.ExpireAGYBillExports(ctx, full.ExpiresAt); err != nil {
		t.Fatal(err)
	}
	full, err = s.AGYBillExportData(ctx, admin.ID, job.ID)
	if err != nil || full.ReportJSON != "" || full.Artifact != nil || full.Status != "completed" || full.TotalCNY != "1.25" || len(full.Users) != 1 {
		t.Fatal("expired artifact or audit metadata retention incorrect", err)
	}
	expired, err := s.AGYBillExport(ctx, admin.ID, waiting.ID)
	if err != nil || expired.Status != "failed" || expired.ErrorCode != "EXPIRED" {
		t.Fatal("unclaimed export not expired", err)
	}
	if other, err := s.BillExportData(ctx, admin.ID, claude.ID); err != nil || other.Status != "queued" || other.AttemptCount != 0 {
		t.Fatal("AGY worker changed Claude job", err)
	}
}

func TestAGYBillExportWorkerRequiresWebMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agy-worker.sqlite")
	web, err := Open("sqlite", path, testKey)
	if err != nil {
		t.Fatal(err)
	}
	defer web.Close()
	worker, err := OpenAGYWorker("sqlite", path, testKey)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := web.encrypt("export_test", "test-value")
	if err != nil {
		t.Fatal(err)
	}
	if err := web.DB.Create(&Setting{Key: "export_test", Value: secret, IsSecret: true, Category: "test", Type: "string"}).Error; err != nil {
		t.Fatal(err)
	}
	settings, err := worker.Settings(context.Background())
	worker.Close()
	if err != nil || settings.String(exchangeRateSettingKey) != defaultExchangeRate || settings.String("export_test") != "test-value" {
		t.Fatal("AGY worker cannot read shared settings", err)
	}
	for _, model := range []any{&AGYBillExportAccount{}, &AGYBillExportUser{}, &AGYBillExportJob{}} {
		if err := web.DB.Migrator().DropTable(model); err != nil {
			t.Fatal(err)
		}
		if worker, err := OpenAGYWorker("sqlite", path, testKey); err == nil {
			worker.Close()
			t.Fatalf("worker opened incomplete schema missing %T", model)
		}
		if web.DB.Migrator().HasTable(model) {
			t.Fatalf("worker migrated %T", model)
		}
		if err := web.EnsureAGYSchema(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAGYBillExportAdmissionAndFailure(t *testing.T) {
	s, owner, admin, vendor, version, now := billExportFixture(t)
	ctx := context.Background()
	agyAccountFixtureSubmission(t, s, owner, "agy@example.com", "8001", "accepted", now)
	syncSubmission(t, s, owner.ID, vendor.ID, version.ID, "claude@example.com", "claude/cc-pro", "accepted", "8002", now)
	create := func(actor uint64) error {
		_, err := s.CreateAGYBillExport(ctx, actor, owner.ID, "2026-11-10", "2026-11-11", now)
		return err
	}
	if err := create(owner.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("ordinary user created admin job", err)
	}
	for i := 0; i < 5; i++ {
		if err := create(admin.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := create(admin.ID); !IsValidationError(err) {
		t.Fatal("queue limit not enforced", err)
	}
	if _, err := s.CreateBillExport(ctx, admin.ID, owner.ID, "2026-11-10", "2026-11-11", now); err != nil {
		t.Fatal("full AGY queue impacted Claude", err)
	}
	claimed, err := s.ClaimAGYBillExport(ctx, now, now.Add(BillExportLeaseDuration), "agy-worker-failed-token")
	if err != nil || claimed == nil {
		t.Fatal("no job claimed", err)
	}
	if err := s.FailAGYBillExport(ctx, claimed.ID, claimed.LeaseToken, "BILL_UNAVAILABLE", "unavailable", now); err != nil {
		t.Fatal(err)
	}
	failed, err := s.AGYBillExportData(ctx, admin.ID, claimed.ID)
	if err != nil || failed.Status != "failed" || failed.ErrorCode != "BILL_UNAVAILABLE" || failed.LeaseToken != "" || failed.LeaseUntil != nil || failed.Artifact != nil || failed.ReportJSON != "" {
		t.Fatalf("wrong failed job data: %+v %v", failed, err)
	}
	if err := create(admin.ID); err != nil {
		t.Fatal("failed job kept queue slot", err)
	}
}
