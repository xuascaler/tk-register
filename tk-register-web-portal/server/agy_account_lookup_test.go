package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"goapi-tk-register/server/internal/core"
)

func agyLookupURL(username, account string) string {
	return agyAccountLookupAPIPath + "?" + url.Values{"username": {username}, "account": {account}}.Encode()
}

func seedAGYLookupSubmission(t *testing.T, a *app, owner, vendor uint64, account, status, remote string, created time.Time) core.AGYSubmission {
	t.Helper()
	row := core.AGYSubmission{
		UserID: owner, VendorID: vendor, CredentialID: 1, ContractVersion: 1,
		ClientRequestKey: fmt.Sprintf("agy-lookup-%d", time.Now().UnixNano()), RequestHash: strings.Repeat("a", 64),
		Source: "web", CredentialSource: "json", Account: account, Plan: "agy/pro", Status: status,
		ParametersJSON: `{"auth_json":"[REDACTED]"}`, SecretParametersCiphertext: "private-agy-credentials",
		CreatedAt: created, UpdatedAt: created,
	}
	if remote != "" {
		row.RemoteID = &remote
	}
	if err := a.store.DB.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	if err := a.store.EnsureAGYSyncedAccounts(context.Background()); err != nil {
		t.Fatal(err)
	}
	return row
}

func agyLookupStoredState(t *testing.T, a *app) map[string][]map[string]any {
	t.Helper()
	state := make(map[string][]map[string]any)
	for _, table := range []string{
		"agy_submissions", "agy_protocol_executions", "agy_synced_accounts", "agy_account_snapshots", "agy_account_post_submit_sync_jobs",
		"submissions", "protocol_executions", "synced_accounts", "account_snapshots", "account_post_submit_sync_jobs",
	} {
		var rows []map[string]any
		if err := a.store.DB.Table(table).Order("id").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		state[table] = rows
	}
	return state
}

func TestAGYAccountLookupSnapshotContractAndReadOnly(t *testing.T) {
	a, owner, cookie, _, account, collector := setupAGYAccountSync(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	zero, count, active, currency, platform := 0.0, int64(123), "active", "CNY", "41169"
	values := core.AccountSnapshotValues{
		SupplierRecordID: *account.RemoteID, PlatformAccountID: &platform, AccountStatus: &active,
		Currency: &currency, CostTotal: &zero, InputTokensTotal: &count, Usage5hPercent: &zero,
	}
	if err := a.store.RecordAGYAccountSnapshotWithInterval(ctx, account.ID, account.IdentityKey, *account.CurrentSubmissionID, values, now.Add(-time.Minute), "Asia/Shanghai", 300); err != nil {
		t.Fatal(err)
	}
	if err := a.store.RecordAGYAccountFailure(ctx, account.ID, account.IdentityKey, *account.CurrentSubmissionID, "Supplier connection failed.", now); err != nil {
		t.Fatal(err)
	}
	// A failed re-submission must not discard the previously accepted account or snapshot.
	seedAGYLookupSubmission(t, a, owner.ID, account.VendorID, account.Account, "failed", "", now.Add(time.Second))
	token := lookupToken(t, a, owner.ID)
	// Tokens created before AGY submit existed can already grant accounts:read.
	if err := a.store.DB.Model(&core.UserAPIToken{}).Where("user_id = ?", owner.ID).Update("scope", core.ClaudeSubmitScope+" "+core.AccountsReadScope).Error; err != nil {
		t.Fatal(err)
	}
	before := agyLookupStoredState(t, a)
	claudeCollector := &mockAccountCollector{}
	a.accountCollector = claudeCollector
	transportCalls := 0
	a.vendorTransport = vendorRoundTrip(func(r *http.Request) (*http.Response, error) {
		transportCalls++
		t.Errorf("lookup contacted upstream: %s", r.URL.Path)
		return remoteResponse(503, `{}`), nil
	})
	path := agyLookupURL(" "+strings.ToUpper(owner.Email)+" ", " "+strings.ToUpper(account.Account)+" ")
	w := apiRequest(t, a, http.MethodGet, path, token.PlaintextToken, "", "")
	requireStatus(t, w, 200)
	out := lookupData(t, w)
	if out.ID != fmt.Sprint(account.ID) || out.Username != owner.Email || out.Account != account.Account || out.Vendor != "tk-register-0" || out.Plan != "agy/pro" || out.SubmissionStatus != "failed" || out.IntervalSeconds != 300 {
		t.Fatalf("wrong AGY account metadata: %+v", out)
	}
	if out.RemoteID == nil || *out.RemoteID != *account.RemoteID || out.PlatformAccountID == nil || *out.PlatformAccountID != platform {
		t.Fatalf("Return ID and platform account ID were mixed: %+v", out)
	}
	if out.Snapshot == nil || out.Snapshot.CostTotal == nil || *out.Snapshot.CostTotal != 0 || out.Snapshot.CostTotalUSD == nil || *out.Snapshot.CostTotalUSD != 0 || out.Snapshot.ExchangeRateCNYPerUSD != 7.2 || out.Snapshot.Usage5hPercent == nil || *out.Snapshot.Usage5hPercent != 0 || out.Snapshot.OutputTokensTotal != nil {
		t.Fatalf("lost zero, nullable or derived AGY metrics: %+v", out.Snapshot)
	}
	if out.Snapshot.AccountStatus == nil || *out.Snapshot.AccountStatus != active || out.LastError == nil || *out.LastError != "Supplier connection failed." || out.LastSuccessAt == nil || out.LastAttemptAt == nil || !out.LastSuccessAt.Equal(now.Add(-time.Minute)) || !out.LastAttemptAt.Equal(now) {
		t.Fatalf("latest failure replaced a successful AGY snapshot: %+v", out)
	}
	saved, err := a.store.AGYAccount(ctx, owner.ID, account.ID, false)
	if err != nil || !reflect.DeepEqual(out.Snapshot, saved.Snapshot) {
		t.Fatal("lookup differs from the saved AGY Accounts data", err)
	}
	if w.Header().Get("X-Request-ID") == "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("missing correlation or private-response header")
	}
	for _, private := range []string{"auth_json", "proxy_url", "private-agy-credentials", "mock-platform-access-token", token.PlaintextToken, "secret_parameters", "温州润晨"} {
		if strings.Contains(w.Body.String(), private) {
			t.Fatal("lookup exposed private data", private)
		}
	}
	// A cookie authenticating the website cannot authenticate this public API.
	requireStatus(t, request(t, a, "GET", strings.TrimPrefix(path, basePath+"/api/"), nil, cookie, ""), 401)
	if collector.targetCalls != 0 || collector.fullCalls != 0 || claudeCollector.collectCalls != 0 || claudeCollector.loginCalls != 0 || transportCalls != 0 {
		t.Fatal("lookup initiated account collection or an upstream request")
	}
	if after := agyLookupStoredState(t, a); !reflect.DeepEqual(before, after) {
		t.Fatal("lookup modified account, submission, snapshot, execution or job records")
	}
}

func TestAGYAccountLookupDoesNotExpandOwnerScope(t *testing.T) {
	a, owner, _, _, account, _ := setupAGYAccountSync(t)
	ctx := context.Background()
	parent, _, _ := vendorSession(t, a, "agy-lookup-parent@example.com", "member")
	admin, _, _ := vendorSession(t, a, "agy-lookup-admin@example.com", "admin")
	other, _, _ := vendorSession(t, a, "agy-lookup-other@example.com", "member")
	if _, err := a.store.AdminLinkUserParent(ctx, admin.ID, admin.AuthVersion, owner.ID, parent.ID, owner.MembershipVersion, parent.MembershipVersion); err != nil {
		t.Fatal(err)
	}
	// Verify these callers really do have wider visibility on the website.
	if _, err := a.store.AGYAccount(ctx, parent.ID, account.ID, false); err != nil {
		t.Fatal("parent cannot see the member fixture on the website", err)
	}
	if _, err := a.store.AGYAccount(ctx, admin.ID, account.ID, true); err != nil {
		t.Fatal("administrator cannot see the fixture on the website", err)
	}
	for _, viewer := range []*core.User{parent, admin, other} {
		token := lookupToken(t, a, viewer.ID)
		for _, username := range []string{viewer.Email, owner.Email} {
			w := apiRequest(t, a, "GET", agyLookupURL(username, account.Account), token.PlaintextToken, "", "")
			requireStatus(t, w, 404)
			if !strings.Contains(w.Body.String(), `"code":"ACCOUNT_NOT_FOUND"`) {
				t.Fatal("lookup disclosed unauthorized account existence", w.Body.String())
			}
		}
	}
	ownerToken := lookupToken(t, a, owner.ID)
	requireStatus(t, apiRequest(t, a, "GET", agyLookupURL(owner.Email, account.Account), ownerToken.PlaintextToken, "", ""), 200)
	requireStatus(t, apiRequest(t, a, "GET", agyLookupURL(other.Email, account.Account), ownerToken.PlaintextToken, "", ""), 404)
}

func TestAGYAccountLookupSameAccountUsesOwnOrganizationAndOwner(t *testing.T) {
	a, owner, _, _, agyAccount, _ := setupAGYAccountSync(t)
	ctx := context.Background()
	vendor := configuredVendor(t, a, owner.ID)
	now := time.Now().UTC().Truncate(time.Second)
	seedAdminSubmission(t, a, owner.ID, vendor, agyAccount.Account, "accepted", now)
	claudeAccount := syncTarget(t, a, owner.ID)
	agyCost, claudeCost, currency, platform := 72.0, 144.0, "CNY", "41169"
	if err := a.store.RecordAGYAccountSnapshotWithInterval(ctx, agyAccount.ID, agyAccount.IdentityKey, *agyAccount.CurrentSubmissionID, core.AccountSnapshotValues{CostTotal: &agyCost, Currency: &currency, PlatformAccountID: &platform}, now, "Asia/Shanghai", 300); err != nil {
		t.Fatal(err)
	}
	if err := a.store.RecordAccountSnapshot(ctx, claudeAccount.ID, claudeAccount.IdentityKey, core.AccountSnapshotValues{CostTotal: &claudeCost, Currency: &currency}, now, "Asia/Shanghai"); err != nil {
		t.Fatal(err)
	}
	other, _, _ := vendorSession(t, a, "agy-same-account@example.com", "member")
	seedAGYLookupSubmission(t, a, other.ID, agyAccount.VendorID, agyAccount.Account, "accepted", "860999", now)
	ownerToken, otherToken := lookupToken(t, a, owner.ID), lookupToken(t, a, other.ID)
	for _, tc := range []struct {
		path, token, plan, remote string
		cost                      *float64
	}{
		{agyLookupURL(owner.Email, agyAccount.Account), ownerToken.PlaintextToken, "agy/pro", *agyAccount.RemoteID, &agyCost},
		{lookupURL(owner.Email, agyAccount.Account), ownerToken.PlaintextToken, "claude/cc-max-20x", *claudeAccount.RemoteID, &claudeCost},
		{agyLookupURL(other.Email, agyAccount.Account), otherToken.PlaintextToken, "agy/pro", "860999", nil},
	} {
		w := apiRequest(t, a, "GET", tc.path, tc.token, "", "")
		requireStatus(t, w, 200)
		out := lookupData(t, w)
		if out.Plan != tc.plan || out.RemoteID == nil || *out.RemoteID != tc.remote {
			t.Fatalf("lookup crossed organization or owner: %+v", out)
		}
		if tc.cost == nil {
			if out.Snapshot != nil {
				t.Fatal("other owner's account inherited a snapshot")
			}
		} else if out.Snapshot == nil || out.Snapshot.CostTotal == nil || *out.Snapshot.CostTotal != *tc.cost {
			t.Fatalf("wrong organization's snapshot: %+v", out.Snapshot)
		}
	}
}

func TestAGYAccountLookupNoSnapshotAndSharedInterval(t *testing.T) {
	a, _, _ := fixture(t)
	owner, _, _ := vendorSession(t, a, "agy-no-snapshot@example.com", "member")
	vendor := configuredVendor(t, a, owner.ID)
	vid, _ := core.ParseBusinessID(vendor.ID)
	token := lookupToken(t, a, owner.ID)
	if err := a.store.PatchSettings(context.Background(), map[string]string{"account_sync_interval_seconds": "10800"}, owner.ID); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"unknown", "failed"} {
		email := status + "@example.com"
		seedAGYLookupSubmission(t, a, owner.ID, vid, email, status, "", time.Now().UTC())
		w := apiRequest(t, a, "GET", agyLookupURL(owner.Email, email), token.PlaintextToken, "", "")
		requireStatus(t, w, 200)
		out := lookupData(t, w)
		if out.SubmissionStatus != status || out.Snapshot != nil || out.RemoteID != nil || out.PlatformAccountID != nil || out.LastError != nil || out.LastSuccessAt != nil || out.LastAttemptAt != nil || out.IntervalSeconds != 10800 {
			t.Fatalf("unknown AGY values became data: %+v", out)
		}
		for _, field := range []string{"snapshot", "remote_id", "platform_account_id", "last_error", "last_success_at", "last_attempt_at"} {
			if !strings.Contains(w.Body.String(), `"`+field+`":null`) {
				t.Fatal("missing explicit null", field)
			}
		}
	}
}

func TestAGYAccountLookupAuthenticationAndRequestValidation(t *testing.T) {
	a, _, _ := fixture(t)
	owner, _, _ := vendorSession(t, a, "agy-validation@example.com", "member")
	token := lookupToken(t, a, owner.ID)
	path := agyLookupURL(owner.Email, "account@example.com")
	for _, raw := range []string{"", "invalid"} {
		requireStatus(t, apiRequest(t, a, "GET", path, raw, "", ""), 401)
	}
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE", "HEAD"} {
		w := apiRequest(t, a, method, path, token.PlaintextToken, "", "")
		requireStatus(t, w, 405)
		if w.Header().Get("Allow") != "GET" {
			t.Fatal("wrong lookup Allow header")
		}
	}
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Add("Authorization", "Bearer "+token.PlaintextToken)
	r.Header.Add("Authorization", "Bearer "+token.PlaintextToken)
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	requireStatus(t, w, 401)
	for _, query := range []string{
		"", "username=" + owner.Email, "account=a", "username=&account=a", "username=invalid&account=a",
		"username=" + owner.Email + "&account=", "username=" + owner.Email + "&account=a&account=b",
		"username=" + owner.Email + "&username=other@example.com&account=a",
		"username=" + owner.Email + "&account=a&token=x", "username=" + owner.Email + "&account=%ZZ",
		"username=" + owner.Email + "&account=%FF", "username=" + owner.Email + "&account=a+b",
		"username=" + owner.Email + "&account=a%00b", "username=" + owner.Email + "&account=" + strings.Repeat("a", 255),
		"username=" + owner.Email + "&account=" + url.QueryEscape(strings.Repeat("Ⱥ", 100)),
		"username=" + owner.Email + "&account=a&" + strings.Repeat("x", 4096),
	} {
		t.Run(query, func(t *testing.T) {
			w := apiRequest(t, a, "GET", agyAccountLookupAPIPath+"?"+query, token.PlaintextToken, "", "")
			requireStatus(t, w, 400)
			if !strings.Contains(w.Body.String(), `"code":"INVALID_REQUEST"`) {
				t.Fatal(w.Body.String())
			}
		})
	}
	requireStatus(t, apiRequest(t, a, "GET", path, token.PlaintextToken, "application/json", `{}`), 400)
	r = httptest.NewRequest("GET", path, strings.NewReader(`{}`))
	r.Header.Set("Authorization", "Bearer "+token.PlaintextToken)
	r.ContentLength, r.TransferEncoding = -1, []string{"chunked"}
	w = httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	requireStatus(t, w, 400)
	for _, scope := range []string{core.ClaudeSubmitScope, core.AGYSubmitScope} {
		if err := a.store.DB.Model(&core.UserAPIToken{}).Where("user_id = ?", owner.ID).Update("scope", scope).Error; err != nil {
			t.Fatal(err)
		}
		w = apiRequest(t, a, "GET", path, token.PlaintextToken, "", "")
		requireStatus(t, w, 403)
		if !strings.Contains(w.Body.String(), `"code":"INSUFFICIENT_SCOPE"`) {
			t.Fatal(w.Body.String())
		}
	}
	if err := a.store.DB.Model(&core.UserAPIToken{}).Where("user_id = ?", owner.ID).Update("scope", core.AccountsReadScope).Error; err != nil {
		t.Fatal(err)
	}
	requireStatus(t, apiRequest(t, a, "GET", path, token.PlaintextToken, "", ""), 404)
	if err := a.store.DB.Model(&core.User{}).Where("id = ?", owner.ID).Update("status", "disabled").Error; err != nil {
		t.Fatal(err)
	}
	requireStatus(t, apiRequest(t, a, "GET", path, token.PlaintextToken, "", ""), 401)
}

func TestAGYAccountLookupRateLimitIsIndependentAndSurvivesRotation(t *testing.T) {
	a, m, _ := fixture(t)
	ctx := context.Background()
	owner, _, _ := vendorSession(t, a, "agy-rate-owner@example.com", "member")
	other, _, _ := vendorSession(t, a, "agy-rate-other@example.com", "member")
	token := lookupToken(t, a, owner.ID)
	path := agyLookupURL(owner.Email, "missing@example.com")
	for i := 0; i < 600; i++ {
		requireStatus(t, apiRequest(t, a, "GET", path, token.PlaintextToken, "", ""), 404)
	}
	w := apiRequest(t, a, "GET", path, token.PlaintextToken, "", "")
	requireStatus(t, w, 429)
	if w.Header().Get("Retry-After") != "60" {
		t.Fatal("AGY lookup minute window changed")
	}
	for _, prefix := range []string{"account-lookup:", "vendor-action:push:", "vendor-action:agy-push:"} {
		if a.redis.Exists(ctx, redisPrefix+prefix+fmt.Sprint(owner.ID)).Val() != 0 {
			t.Fatal("AGY lookup consumed another API allowance", prefix)
		}
	}
	// Exhausting lookup leaves both submission APIs and the Claude lookup available.
	requireStatus(t, apiRequest(t, a, "GET", lookupURL(owner.Email, "missing@example.com"), token.PlaintextToken, "", ""), 404)
	for _, submitPath := range []string{claudeAccountsAPIPath, agyAccountsAPIPath} {
		requireStatus(t, apiRequest(t, a, "POST", submitPath, token.PlaintextToken, "application/json", `[]`), 400)
	}
	id, _ := core.ParseBusinessID(token.Token.ID)
	rotated, err := a.store.RotateAPIToken(ctx, owner.ID, id, token.Token.Revision)
	if err != nil {
		t.Fatal(err)
	}
	requireStatus(t, apiRequest(t, a, "GET", path, token.PlaintextToken, "", ""), 401)
	requireStatus(t, apiRequest(t, a, "GET", path, rotated.PlaintextToken, "", ""), 429)
	otherToken := lookupToken(t, a, other.ID)
	requireStatus(t, apiRequest(t, a, "GET", agyLookupURL(other.Email, "missing@example.com"), otherToken.PlaintextToken, "", ""), 404)
	m.FastForward(59 * time.Second)
	w = apiRequest(t, a, "GET", path, rotated.PlaintextToken, "", "")
	requireStatus(t, w, 429)
	if w.Header().Get("Retry-After") != "1" {
		t.Fatal("rotation reset the AGY lookup rate window")
	}
	m.FastForward(time.Second)
	requireStatus(t, apiRequest(t, a, "GET", path, rotated.PlaintextToken, "", ""), 404)
	for _, key := range a.redis.Keys(ctx, "*").Val() {
		if !strings.HasPrefix(key, redisPrefix) || strings.Contains(key, token.PlaintextToken) || strings.Contains(key, rotated.PlaintextToken) {
			t.Fatal("unsafe Redis key", key)
		}
	}
	m.Close()
	w = apiRequest(t, a, "GET", path, rotated.PlaintextToken, "", "")
	requireStatus(t, w, 503)
	if !strings.Contains(w.Body.String(), `"code":"UNAVAILABLE"`) || strings.Contains(w.Body.String(), "dial") || strings.Contains(w.Body.String(), "127.0.0.1") {
		t.Fatal("raw Redis failure exposed", w.Body.String())
	}
}

func TestAGYAccountLookupDatabaseFailureIsSanitized(t *testing.T) {
	a, owner, _, _, account, _ := setupAGYAccountSync(t)
	token := lookupToken(t, a, owner.ID)
	if err := a.store.DB.Migrator().DropTable(&core.AGYSyncedAccount{}); err != nil {
		t.Fatal(err)
	}
	w := apiRequest(t, a, "GET", agyLookupURL(owner.Email, account.Account), token.PlaintextToken, "", "")
	requireStatus(t, w, 503)
	if !strings.Contains(w.Body.String(), `"code":"UNAVAILABLE"`) {
		t.Fatal(w.Body.String())
	}
	for _, internal := range []string{"no such table", "agy_synced_accounts", "SELECT", "sqlite", token.PlaintextToken} {
		if strings.Contains(w.Body.String(), internal) {
			t.Fatal("database failure exposed internals", internal)
		}
	}
}
