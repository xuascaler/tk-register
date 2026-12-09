package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"goapi-tk-register/server/common"
	"goapi-tk-register/server/internal/agy"
	"goapi-tk-register/server/internal/core"
)

// Update flows are tied to an accepted account and to the management surface.
// A submission flow cannot become an update flow, even for the same email.
type agyAuthJSONFlowTarget struct {
	AccountID, OwnerID, VendorID, SubmissionID uint64
	IdentityKey, ReturnID, Account, Plan       string
	Admin                                      bool
}

func agyAuthJSONTarget(target core.AGYSyncedAccount, admin bool) agyAuthJSONFlowTarget {
	result := agyAuthJSONFlowTarget{AccountID: target.ID, OwnerID: target.UserID, VendorID: target.VendorID,
		IdentityKey: target.IdentityKey, Account: core.NormalizeEmail(target.Account), Plan: target.Plan, Admin: admin}
	if target.CurrentSubmissionID != nil {
		result.SubmissionID = *target.CurrentSubmissionID
	}
	if target.RemoteID != nil {
		result.ReturnID = *target.RemoteID
	}
	return result
}

func agyAuthJSONFlowMatches(f agyFlow, target core.AGYSyncedAccount, admin bool) bool {
	return f.Purpose == "update" && f.UpdateTarget != nil && *f.UpdateTarget == agyAuthJSONTarget(target, admin)
}

func (a *app) agyAccountAuthJSONFlows(w http.ResponseWriter, r *http.Request, user *core.User, id uint64, admin bool, action string) {
	target, err := a.agyWebAuthJSONTarget(r.Context(), user, id, admin)
	if err != nil {
		agyAuthJSONLocalFailure(w, err)
		return
	}
	if r.URL.RawQuery != "" {
		fail(w, 400, "INVALID_REQUEST", "Send AGY authorization fields in the request body.")
		return
	}
	if action == "start" && r.Method == http.MethodPost {
		a.startAGYAuthJSONFlow(w, r, user, target, admin)
		return
	}
	if action == "proxy-test" && r.Method == http.MethodPost {
		// This tests only the authorization proxy. It never changes the account's
		// saved proxy or adds an account proxy audit.
		a.agyCredentialRoutes(w, r, user, "agy/proxy-test")
		return
	}
	parts := strings.Split(action, "/")
	if len(parts) == 1 && r.Method == http.MethodGet {
		f, _, err := a.loadAGYFlow(r.Context(), user, parts[0])
		if err == nil && !agyAuthJSONFlowMatches(f, target, admin) {
			err = agyFlowMissing()
		}
		if err != nil {
			vendorFailure(w, err)
		} else {
			ok(w, agyFlowView(f))
		}
		return
	}
	if len(parts) == 2 && parts[1] == "exchange" && r.Method == http.MethodPost {
		a.exchangeAGYAuthJSONFlow(w, r, user, target, admin, parts[0])
		return
	}
	fail(w, 404, "NOT_FOUND", "This AGY authorization endpoint does not exist.")
}

func (a *app) startAGYAuthJSONFlow(w http.ResponseWriter, r *http.Request, user *core.User, target core.AGYSyncedAccount, admin bool) {
	if !a.limitVendorAction(w, r, user.ID, "agy-auth-update-authorize", 20) {
		return
	}
	var input struct {
		ProxyURL string `json:"proxy_url"`
	}
	if !decodeAGY(w, r, &input) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	values, err := a.store.Settings(ctx)
	if err != nil {
		internal(w)
		return
	}
	username, password := values.String("account_sync_website_username"), values.String("account_sync_website_password")
	if username == "" || password == "" {
		fail(w, 503, "SYNC_NOT_CONFIGURED", "Website login has not been configured by an administrator.")
		return
	}
	info, err := a.agyAuthEditor().CheckAGYAuthJSON(ctx, username, password, agySelection(target))
	if err != nil {
		if !supplierWaitFailure(w, err) {
			agyAuthJSONFail(w, agyAuthJSONProblem(err))
		}
		return
	}
	if target.RemoteID == nil || info.RecordID != *target.RemoteID || core.NormalizeEmail(info.Account) != core.NormalizeEmail(target.Account) {
		agyAuthJSONLocalFailure(w, core.ErrAccountIdentityChanged)
		return
	}
	if !info.Editable {
		fail(w, 409, "AUTH_JSON_NOT_EDITABLE", "The supplier does not allow Auth JSON updates for this account's current status.")
		return
	}
	proxyURL := strings.TrimSpace(input.ProxyURL)
	client, err := a.agyClient(proxyURL)
	if err != nil {
		agyOAuthFailure(w, err)
		return
	}
	var check *agy.ProxyCheck
	if proxyURL != "" {
		value, err := client.TestProxy(ctx)
		if err != nil {
			agyOAuthFailure(w, err)
			return
		}
		check = &value
	}
	current, err := a.agyWebAuthJSONTarget(ctx, user, target.ID, admin)
	if err != nil {
		agyAuthJSONLocalFailure(w, err)
		return
	}
	if agyAuthJSONTarget(current, admin) != agyAuthJSONTarget(target, admin) {
		agyAuthJSONLocalFailure(w, core.ErrAccountIdentityChanged)
		return
	}
	auth, err := agy.GenerateAuthorization()
	if err != nil {
		internal(w)
		return
	}
	id, err := randomToken()
	if err != nil {
		internal(w)
		return
	}
	binding := agyAuthJSONTarget(target, admin)
	f := agyFlow{ID: id, Provider: "agy", Purpose: "update", OwnerID: user.ID, AuthVersion: user.AuthVersion,
		VendorID: strconv.FormatUint(target.VendorID, 10), UpdateTarget: &binding, ProxyURL: proxyURL,
		AuthURL: auth.URL, State: auth.State, Verifier: auth.Verifier, ExpiresAt: time.Now().UTC().Add(agyFlowLifetime),
		Status: "awaiting_code", ProxyCheck: check}
	if err := a.saveAGYFlow(ctx, f, ""); err != nil {
		vendorFailure(w, err)
		return
	}
	ok(w, agyFlowView(f))
}

func (a *app) exchangeAGYAuthJSONFlow(w http.ResponseWriter, r *http.Request, user *core.User, target core.AGYSyncedAccount, admin bool, id string) {
	if !a.limitVendorAction(w, r, user.ID, "agy-auth-update-exchange", 30) {
		return
	}
	var input struct {
		CallbackURL string `json:"callback_url"`
	}
	if !decodeAGY(w, r, &input) {
		return
	}
	f, previous, release, err := a.lockAGYFlow(r.Context(), user, id)
	if err != nil {
		vendorFailure(w, err)
		return
	}
	defer release()
	if !agyAuthJSONFlowMatches(f, target, admin) {
		vendorFailure(w, agyFlowMissing())
		return
	}
	code, err := agyCallback(input.CallbackURL, f.State)
	if err != nil {
		vendorFailure(w, err)
		return
	}
	if f.Status == "ready" && f.CodeHash == digest(code) {
		ok(w, agyFlowView(f))
		return
	}
	if f.Status != "awaiting_code" {
		fail(w, 409, "AGY_EXCHANGE_ALREADY_STARTED", "This code has already been exchanged or its result is unconfirmed. Start a new authorization.")
		return
	}
	client, err := a.agyClient(f.ProxyURL)
	if err != nil {
		agyOAuthFailure(w, err)
		return
	}
	f.Status, f.CodeHash = "exchanging", digest(code)
	if err := a.saveAGYFlow(r.Context(), f, previous); err != nil {
		vendorFailure(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 60*time.Second)
	defer cancel()
	f, previous, err = a.loadAGYFlow(ctx, user, id)
	if err != nil {
		vendorFailure(w, err)
		return
	}
	credentials, exchangeErr := client.Exchange(ctx, code, f.Verifier)
	// Consume the verifier even if the result is invalid or the local account
	// changed. A lost response must never replay Google's single-use code.
	f.Verifier = ""
	if exchangeErr != nil {
		f.Status = "exchange_failed"
		if err := a.saveAGYFlow(ctx, f, previous); err != nil {
			vendorFailure(w, err)
			return
		}
		agyOAuthFailure(w, exchangeErr)
		return
	}
	current, err := a.agyWebAuthJSONTarget(ctx, user, target.ID, admin)
	if err != nil || !agyAuthJSONFlowMatches(f, current, admin) {
		f.Status = "exchange_failed"
		_ = a.saveAGYFlow(ctx, f, previous)
		if err == nil {
			err = core.ErrAccountIdentityChanged
		}
		agyAuthJSONLocalFailure(w, err)
		return
	}
	authJSON, err := core.ValidateAGYAuthJSON(credentials.AuthJSON)
	if err != nil || core.NormalizeEmail(credentials.Email) != core.NormalizeEmail(stringValue(authJSON["id_token_email"])) {
		f.Status = "exchange_failed"
		if err := a.saveAGYFlow(ctx, f, previous); err != nil {
			vendorFailure(w, err)
			return
		}
		fail(w, 502, "AGY_INVALID_CREDENTIALS", "Google did not return complete AGY credentials. Start a new authorization.")
		return
	}
	if core.NormalizeEmail(credentials.Email) != core.NormalizeEmail(target.Account) {
		f.Status = "exchange_failed"
		if err := a.saveAGYFlow(ctx, f, previous); err != nil {
			vendorFailure(w, err)
			return
		}
		fail(w, 400, "AGY_ACCOUNT_MISMATCH", "The authorized Google email must match the account being updated.")
		return
	}
	f.Status, f.AccountEmail, f.AuthJSON = "ready", credentials.Email, authJSON
	if err := a.saveAGYFlow(ctx, f, previous); err != nil {
		vendorFailure(w, err)
		return
	}
	ok(w, agyFlowView(f))
}

type resolvedAGYAuthJSONFlow struct {
	AuthJSON   json.RawMessage
	flow       agyFlow
	previous   string
	release    func()
	dispatched bool
}

func (a *app) resolveAGYAuthJSONFlow(ctx context.Context, user *core.User, target core.AGYSyncedAccount, admin bool, id string) (*resolvedAGYAuthJSONFlow, error) {
	f, previous, release, err := a.lockAGYFlow(ctx, user, id)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*resolvedAGYAuthJSONFlow, error) { release(); return nil, err }
	if !agyAuthJSONFlowMatches(f, target, admin) {
		return fail(agyFlowMissing())
	}
	if f.Status == "updating" || f.Status == "updated" || f.Status == "unknown" || f.Status == "rejected" || f.Status == "failed" {
		return fail(credentialProblem(409, "AGY_FLOW_UPDATE_FINISHED", "This authorization has already been used for an update. Check the account before trying again."))
	}
	if f.Status != "ready" || f.AuthJSON == nil {
		return fail(credentialProblem(409, "AGY_AUTHORIZATION_NOT_READY", "Complete Google authorization before updating."))
	}
	auth, err := core.ValidateAGYAccountAuthJSON(f.AuthJSON, target.Account)
	if err != nil {
		return fail(err)
	}
	raw, err := common.Marshal(auth)
	if err != nil {
		return fail(err)
	}
	return &resolvedAGYAuthJSONFlow{AuthJSON: raw, flow: f, previous: previous, release: release}, nil
}

func (f *resolvedAGYAuthJSONFlow) beforeWrite(ctx context.Context, a *app, user *core.User) error {
	if f.dispatched || f.flow.UpdateTarget == nil {
		return core.ErrAccountIdentityChanged
	}
	target, err := a.agyWebAuthJSONTarget(ctx, user, f.flow.UpdateTarget.AccountID, f.flow.UpdateTarget.Admin)
	if err != nil {
		return err
	}
	if !agyAuthJSONFlowMatches(f.flow, target, f.flow.UpdateTarget.Admin) {
		return core.ErrAccountIdentityChanged
	}
	f.flow.Status = "updating"
	if err := a.saveAGYFlow(ctx, f.flow, f.previous); err != nil {
		return err
	}
	_, previous, err := a.loadAGYFlow(ctx, user, f.flow.ID)
	if err != nil {
		return err
	}
	f.previous, f.dispatched = previous, true
	return nil
}

func (f *resolvedAGYAuthJSONFlow) finish(ctx context.Context, a *app, status string, result map[string]any) {
	if !f.dispatched {
		return
	}
	switch status {
	case "updated", "unknown", "rejected", "failed":
	default:
		status = "unknown"
	}
	f.flow.Status, f.flow.UpdateResult = status, result
	f.flow.AuthJSON, f.flow.Verifier, f.flow.ProxyURL, f.flow.AuthURL = nil, "", "", ""
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_ = a.saveAGYFlow(ctx, f.flow, f.previous)
}
