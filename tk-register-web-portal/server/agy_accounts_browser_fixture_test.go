package main

// Opt-in local fixture. Every upstream response is synthetic; no supplier,
// production database, credential helper or email service is contacted.
import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

type agyBrowserCollector struct {
	mu    sync.Mutex
	calls int
}

func (b *agyBrowserCollector) CollectAGY(ctx context.Context, _, _ string) ([]supplier.Account, error) {
	results, err := b.CollectAGYTargets(ctx, "", "", []supplier.Target{{Account: "alex.morgan@example.com", RecordID: "860077"}, {Account: "zero@example.com", RecordID: "860078"}})
	out := []supplier.Account{}
	for _, result := range results {
		if result.Account != nil {
			out = append(out, *result.Account)
		}
	}
	return out, err
}
func (b *agyBrowserCollector) CollectAGYTargets(ctx context.Context, _, _ string, targets []supplier.Target) ([]supplier.AccountResult, error) {
	b.mu.Lock()
	b.calls++
	call := b.calls
	b.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(300 * time.Millisecond):
	}
	out := make([]supplier.AccountResult, len(targets))
	for i, target := range targets {
		out[i].Target = target
		if target.Account == "waiting@example.com" {
			out[i].Err = &supplier.Error{Code: supplier.CodeAccountNotFound}
			continue
		}
		status, cny, cost, input, output, five, week := "active", "CNY", 720.0+float64(call), int64(1234567+call*100), int64(321000+call*10), 18.0, 42.0
		if target.Account == "zero@example.com" {
			cost, input, output, five, week = 0, 0, 0, 0, 0
		}
		fiveReset, weekReset := time.Now().Add(2*time.Hour).UTC(), time.Now().Add(3*24*time.Hour).UTC()
		out[i].Account = &supplier.Account{ID: target.RecordID, PlatformAccountID: "41169", Account: target.Account, Plan: "agy/pro", Status: &status, CostTotal: &cost, Currency: &cny, InputTokensTotal: &input, OutputTokensTotal: &output, Usage5HPercent: &five, Usage7DPercent: &week, Reset5HAt: &fiveReset, Reset7DAt: &weekReset, CollectedAt: time.Now().UTC()}
	}
	return out, nil
}

func TestAGYAccountsBrowserFixture(t *testing.T) {
	address := os.Getenv("TK_AGY_ACCOUNTS_BROWSER_TEST_ADDRESS")
	if address == "" {
		t.Skip("opt-in AGY account browser fixture")
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil || (host != "127.0.0.1" && host != "::1") {
		t.Fatal("fixture must listen on loopback")
	}
	a, _, _ := fixture(t)
	a.origin, a.secure, a.assets = "http://"+address, false, "../dist"
	admin := addUser(t, a, "admin@example.com", "admin")
	member := addUser(t, a, "member@example.com", "member")
	vendor := configuredVendor(t, a, admin.ID)
	vendorID, err := core.ParseBusinessID(vendor.ID)
	if err != nil {
		t.Fatal(err)
	}
	configureSync(t, a, admin.ID, false)
	a.agyAccountCollector = &agyBrowserCollector{}
	now := time.Now().UTC()
	for i, email := range []string{"alex.morgan@example.com", "zero@example.com", "waiting@example.com"} {
		remote := fmt.Sprint(860077 + i)
		record := core.AGYSubmission{UserID: member.ID, VendorID: vendorID, CredentialID: 1, ContractVersion: 1, ClientRequestKey: fmt.Sprintf("fixture-agy-account-%d", i), RequestHash: "fixture", Source: "web", CredentialSource: "json", Account: email, Plan: "agy/pro", ParametersJSON: "{}", SecretParametersCiphertext: "fixture-not-used", Status: "accepted", RemoteID: &remote, CreatedAt: now.Add(-24 * time.Hour)}
		if err = a.store.DB.Create(&record).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err = a.store.EnsureAGYSyncedAccounts(context.Background()); err != nil {
		t.Fatal(err)
	}
	accounts, err := a.store.AGYCollectionTargets(context.Background(), member.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, account := range accounts {
		if account.Account == "waiting@example.com" {
			continue
		}
		for i := 0; i < 24; i++ {
			status, cny, cost, input, output, five, week := "active", "CNY", float64(600+i*5), int64(1000000+i*10000), int64(250000+i*3000), 18.0, 42.0
			if account.Account == "zero@example.com" {
				cost, input, output, five, week = 0, 0, 0, 0, 0
			}
			id := "41169"
			fiveReset, weekReset := now.Add(time.Hour), now.Add(3*24*time.Hour)
			values := core.AccountSnapshotValues{SupplierRecordID: *account.RemoteID, PlatformAccountID: &id, AccountStatus: &status, CostTotal: &cost, Currency: &cny, InputTokensTotal: &input, OutputTokensTotal: &output, Usage5hPercent: &five, Usage7dPercent: &week, Reset5hAt: &fiveReset, Reset7dAt: &weekReset}
			if err = a.store.RecordAGYAccountSnapshotWithInterval(context.Background(), account.ID, account.IdentityKey, *account.CurrentSubmissionID, values, now.Add(time.Duration(i-24)*5*time.Minute), "Asia/Shanghai", 300); err != nil {
				t.Fatal(err)
			}
		}
	}
	workerCtx, cancelWorker := context.WithCancel(context.Background())
	defer cancelWorker()
	workerDone := make(chan struct{})
	go func() { defer close(workerDone); a.runAGYAccountWorker(workerCtx) }()
	defer func() { cancelWorker(); <-workerDone }()
	stop := make(chan struct{}, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__test/member", "/__test/admin":
			user := member
			if strings.HasSuffix(r.URL.Path, "admin") {
				user = admin
			}
			token, _, err := a.newSession(r.Context(), user.ID, user.Role, 28800, 1800)
			if err != nil {
				http.Error(w, "fixture session failed", 500)
				return
			}
			a.cookie(w, token, 28800)
			dest := "/tk-register#/accounts?organization=agy&tab=list"
			if user.Role == "admin" {
				dest = "/tk-register#/account-pool/accounts?organization=agy&tab=list"
			}
			http.Redirect(w, r, dest, http.StatusSeeOther)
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
	t.Logf("AGY account fixture ready: %s/__test/member", a.origin)
	select {
	case <-stop:
	case err = <-errs:
		if err != http.ErrServerClosed {
			t.Error(err)
		}
	case <-time.After(30 * time.Minute):
		t.Error("fixture timed out")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	server.Shutdown(ctx)
}
