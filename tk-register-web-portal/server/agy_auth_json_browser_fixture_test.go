package main

// Opt-in loopback fixture for the AGY credential editor. The website and Google
// clients are synthetic; no production service or real credentials are used.
import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"goapi-tk-register/server/internal/agy"
	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

type agyAuthBrowserEditor struct {
	mu       sync.Mutex
	writes   int
	accounts []string
}

func (e *agyAuthBrowserEditor) CheckAGYAuthJSON(_ context.Context, _, _ string, target supplier.Target) (supplier.EditInfo, error) {
	info := supplier.EditInfo{RecordID: target.RecordID, Account: target.Account, Plan: "agy/pro", Editable: target.Account != "locked@example.com"}
	if !info.Editable {
		info.Reason = "The supplier has locked this account. Auth JSON cannot be updated."
	}
	return info, nil
}

func (e *agyAuthBrowserEditor) UpdateAGYAuthJSON(ctx context.Context, u, p string, target supplier.Target, raw json.RawMessage) (supplier.EditInfo, error) {
	info, err := e.CheckAGYAuthJSON(ctx, u, p, target)
	if err != nil {
		return info, err
	}
	if !info.Editable {
		return info, &supplier.Error{Code: supplier.CodeNotEditable}
	}
	if target.BeforeUpdate == nil {
		return info, fmt.Errorf("missing AGY write guard")
	}
	if err := target.BeforeUpdate(ctx, info); err != nil {
		return info, err
	}
	select {
	case <-ctx.Done():
		return info, ctx.Err()
	case <-time.After(300 * time.Millisecond):
	}
	e.mu.Lock()
	e.writes++
	e.accounts = append(e.accounts, target.Account)
	e.mu.Unlock()
	if target.Account == "unknown@example.com" {
		return info, &supplier.Error{Code: supplier.CodeUpdateUnconfirmed}
	}
	return info, nil
}

type agyAuthBrowserOAuth struct{ exchanges, checks atomic.Int32 }

func (o *agyAuthBrowserOAuth) Exchange(_ context.Context, code, _ string) (agy.Credentials, error) {
	o.exchanges.Add(1)
	email := code
	if !strings.Contains(email, "@") {
		email = "wrong-email@example.com"
	}
	auth := agyTestAuth()
	auth["id_token_email"] = email
	return agy.Credentials{Email: email, AuthJSON: auth}, nil
}

func (o *agyAuthBrowserOAuth) TestProxy(context.Context) (agy.ProxyCheck, error) {
	o.checks.Add(1)
	return agy.ProxyCheck{OK: true, IP: "8.8.8.8", ElapsedMS: 10, CheckedAt: time.Now().UTC()}, nil
}

type agyAuthBrowserRTLog struct {
	mu       sync.Mutex
	requests []map[string]any
}
type agyAuthBrowserRT struct {
	log   *agyAuthBrowserRTLog
	proxy string
	oauth *agyAuthBrowserOAuth
}

func (c *agyAuthBrowserRT) RefreshAuthJSON(_ context.Context, token string) (agy.Credentials, error) {
	email := strings.TrimPrefix(token, "rt:")
	if !strings.HasPrefix(token, "rt:") || !strings.Contains(email, "@") {
		email = "wrong-email@example.com"
	}
	host := ""
	if proxy, err := url.Parse(c.proxy); err == nil {
		host = proxy.Host
	}
	c.log.mu.Lock()
	c.log.requests = append(c.log.requests, map[string]any{"account": email, "has_proxy": c.proxy != "", "proxy_host": host})
	c.log.mu.Unlock()
	if token == "invalid-rt" {
		return agy.Credentials{}, &agy.Error{Stage: "refresh", Code: "UPSTREAM_REJECTED"}
	}
	auth := agyTestAuth()
	auth["id_token_email"] = email
	return agy.Credentials{Email: email, AuthJSON: auth}, nil
}
func (c *agyAuthBrowserRT) TestProxy(ctx context.Context) (agy.ProxyCheck, error) {
	return c.oauth.TestProxy(ctx)
}

func TestAGYAuthJSONBrowserFixture(t *testing.T) {
	address := os.Getenv("AGY_AUTH_BROWSER_ADDR")
	if address == "" {
		t.Skip("opt-in AGY auth JSON browser fixture")
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil || (host != "127.0.0.1" && host != "::1") {
		t.Fatal("fixture must listen on loopback")
	}
	a, _, _ := fixture(t)
	a.origin, a.secure, a.assets = "http://"+address, false, "../dist"
	admin := addUser(t, a, "admin@example.com", "admin")
	owner := addUser(t, a, "owner@example.com", "member")
	reader := addUser(t, a, "reader@example.com", "member")
	if _, err := a.store.LinkExistingMember(context.Background(), reader.ID, reader.AuthVersion, owner.ID, owner.AuthVersion, owner.MembershipVersion); err != nil {
		t.Fatal(err)
	}
	vendor := configuredVendor(t, a, admin.ID)
	vendorID, err := core.ParseBusinessID(vendor.ID)
	if err != nil {
		t.Fatal(err)
	}
	configureSync(t, a, admin.ID, false)
	editor := &agyAuthBrowserEditor{}
	oauth := &agyAuthBrowserOAuth{}
	a.agyAccountAuthEditor = editor
	a.agyOAuthClient = func(string) (agyOAuthClient, error) { return oauth, nil }
	rtLog := &agyAuthBrowserRTLog{}
	a.agyAuthJSONRTClient = func(proxy string) (agyAuthJSONRTClient, error) {
		return &agyAuthBrowserRT{log: rtLog, proxy: proxy, oauth: oauth}, nil
	}
	collector := &fakeAGYAccountCollector{}
	a.agyAccountCollector = collector
	now := time.Now().UTC()
	for i, email := range []string{"upload@example.com", "authorize@example.com", "locked@example.com", "unknown@example.com", "admin-target@example.com", "mismatch@example.com", "pending@example.com", "rt@example.com", "rt-proxy@example.com"} {
		remote := fmt.Sprint(860100 + i)
		if email == "pending@example.com" {
			submission := core.AGYSubmission{UserID: owner.ID, VendorID: vendorID, CredentialID: 1, ContractVersion: 1, ClientRequestKey: fmt.Sprintf("agy-auth-browser-%d", i), RequestHash: "fixture", Source: "web", CredentialSource: "json", Account: email, Plan: "agy/pro", ParametersJSON: "{}", SecretParametersCiphertext: "fixture-not-used", Status: "failed", RemoteID: &remote, CreatedAt: now.Add(-24 * time.Hour)}
			if err := a.store.DB.Create(&submission).Error; err != nil {
				t.Fatal(err)
			}
			continue
		}
		parameters := agyTestParameters()
		parameters["account"] = email
		parameters["auth_json"].(map[string]any)["id_token_email"] = email
		if email == "rt-proxy@example.com" {
			parameters["proxy_url"] = "http://proxy-user:proxy-password@8.8.8.8:8080"
		}
		a.vendorTransport = vendorRoundTrip(func(*http.Request) (*http.Response, error) {
			return remoteResponse(201, `{"id":`+remote+`,"alias":"agy-xxxx-fixture"}`), nil
		})
		if _, err := a.agyService().Create(context.Background(), owner.ID, core.AGYCreateSubmissionInput{VendorID: vendor.ID, ClientRequestKey: fmt.Sprintf("agy-auth-browser-%d", i), Parameters: parameters}, "web", nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.store.EnsureAGYSyncedAccounts(context.Background()); err != nil {
		t.Fatal(err)
	}
	var accounts []core.AGYSyncedAccount
	if err := a.store.DB.Order("id").Find(&accounts).Error; err != nil {
		t.Fatal(err)
	}
	for _, account := range accounts {
		if account.CurrentSubmissionID == nil {
			continue
		}
		status, currency, cost, platform := "login_failed", "CNY", 72.0, fmt.Sprint(41200+account.ID)
		input, output := int64(120000), int64(15000)
		values := core.AccountSnapshotValues{SupplierRecordID: *account.RemoteID, PlatformAccountID: &platform, AccountStatus: &status, CostTotal: &cost, Currency: &currency, InputTokensTotal: &input, OutputTokensTotal: &output}
		if err := a.store.RecordAGYAccountSnapshotWithInterval(context.Background(), account.ID, account.IdentityKey, *account.CurrentSubmissionID, values, now.Add(-time.Hour), "Asia/Shanghai", 300); err != nil {
			t.Fatal(err)
		}
	}
	stop := make(chan struct{}, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__test/owner", "/__test/admin", "/__test/member":
			user := owner
			if strings.HasSuffix(r.URL.Path, "admin") {
				user = admin
			}
			if strings.HasSuffix(r.URL.Path, "member") {
				user = reader
			}
			token, _, err := a.newSession(r.Context(), user.ID, user.Role, 28800, 1800)
			if err != nil {
				http.Error(w, "fixture session failed", 500)
				return
			}
			a.cookie(w, token, 28800)
			dest := "/tk-register/#/accounts?organization=agy&tab=list"
			if user.Role == "admin" {
				dest = "/tk-register/#/account-pool/accounts?organization=agy&tab=list"
			}
			http.Redirect(w, r, dest, http.StatusSeeOther)
		case "/__test/auth-json":
			auth := agyTestAuth()
			email := r.URL.Query().Get("account")
			if email == "" {
				email = "upload@example.com"
			}
			auth["id_token_email"] = email
			auth["extension_number"] = json.Number("9007199254740993")
			ok(w, auth)
		case "/__test/state":
			items := make([]map[string]any, 0, len(accounts))
			for _, account := range accounts {
				items = append(items, map[string]any{"id": fmt.Sprint(account.ID), "account": account.Account})
			}
			var audits []core.AGYAccountAuthJSONAudit
			if err := a.store.DB.Where("operation = ?", "update").Order("id").Find(&audits).Error; err != nil {
				http.Error(w, "fixture audit query failed", 500)
				return
			}
			updates := make([]map[string]any, 0, len(audits))
			for _, audit := range audits {
				updates = append(updates, map[string]any{"id": fmt.Sprint(audit.ID), "account_id": fmt.Sprint(audit.AccountID), "owner_id": fmt.Sprint(audit.OwnerID), "actor_id": fmt.Sprint(audit.ActorID), "source": audit.Source, "credential_source": audit.CredentialSource, "operation": audit.Operation, "status": audit.Status, "encrypted": strings.HasPrefix(audit.AuthJSONCiphertext, "enc:v1:")})
			}
			counts := map[string]int64{}
			for key, table := range map[string]string{"submissions": "agy_submissions", "snapshots": "agy_account_snapshots", "proxy_audits": "agy_account_proxy_url_audits", "sync_jobs": "agy_account_post_submit_sync_jobs"} {
				var count int64
				if err := a.store.DB.Table(table).Count(&count).Error; err != nil {
					http.Error(w, "fixture count failed", 500)
					return
				}
				counts[key] = count
			}
			editor.mu.Lock()
			writes := editor.writes
			written := append([]string{}, editor.accounts...)
			editor.mu.Unlock()
			rtLog.mu.Lock()
			rtRequests := append([]map[string]any{}, rtLog.requests...)
			rtLog.mu.Unlock()
			ok(w, map[string]any{"accounts": items, "writes": writes, "written_accounts": written, "updates": updates, "submissions": counts["submissions"], "snapshots": counts["snapshots"], "proxy_audits": counts["proxy_audits"], "sync_jobs": counts["sync_jobs"], "collections": collector.targetCalls + collector.fullCalls, "flow_exchanges": oauth.exchanges.Load(), "proxy_checks": oauth.checks.Load(), "rt_requests": rtRequests})
		case "/__test/stop":
			ok(w, map[string]bool{"stopped": true})
			select {
			case stop <- struct{}{}:
			default:
			}
		default:
			a.Handler().ServeHTTP(w, r)
		}
	})
	listener, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	errs := make(chan error, 1)
	go func() { errs <- server.Serve(listener) }()
	t.Logf("AGY auth JSON fixture ready: %s/__test/owner", a.origin)
	select {
	case <-stop:
	case err := <-errs:
		if err != http.ErrServerClosed {
			t.Error(err)
		}
	case <-time.After(30 * time.Minute):
		t.Error("fixture timed out")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = server.Shutdown(ctx)
}
