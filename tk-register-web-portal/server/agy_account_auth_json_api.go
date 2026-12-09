package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"goapi-tk-register/server/common"
	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

const agyAccountAuthJSONAPIPath = agyAccountsAPIPath + "/auth-json"

type agyAccountAuthEditor interface {
	UpdateAGYAuthJSON(context.Context, string, string, supplier.Target, json.RawMessage) (supplier.EditInfo, error)
}

func (a *app) agyAuthEditor() agyAccountAuthEditor {
	if a.agyAccountAuthEditor != nil {
		return a.agyAccountAuthEditor
	}
	if a.supplierClient != nil {
		return a.supplierClient
	}
	return supplier.NewClient()
}

// Keep the Claude envelope contract while preserving AGY extension numbers.
// No proxy/plan fields or client-chosen IDs can enter this operation.
func decodeAGYAuthJSONAPIInput(reader io.Reader) (authJSONAPIInput, error) {
	var input authJSONAPIInput
	invalid := errors.New("provide username, account and auth_json in one JSON object")
	d := json.NewDecoder(reader)
	d.UseNumber()
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return input, invalid
	}
	seen := make(map[string]bool)
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return input, invalid
		}
		name, valid := key.(string)
		if !valid || seen[name] {
			return input, invalid
		}
		seen[name] = true
		switch name {
		case "username":
			err = d.Decode(&input.Username)
		case "account":
			err = d.Decode(&input.Account)
		case "auth_json":
			err = d.Decode(&input.AuthJSON)
		default:
			return input, invalid
		}
		if err != nil {
			return input, invalid
		}
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') {
		return input, invalid
	}
	if d.Decode(new(any)) != io.EOF || len(seen) != 3 {
		return input, invalid
	}
	input.Username = core.NormalizeEmail(input.Username)
	input.Account = strings.TrimSpace(input.Account)
	if !validAccountLookupIdentity(input.Username, input.Account) {
		return input, invalid
	}
	return input, nil
}

func agyAuthJSONProblem(err error) authJSONProblem {
	switch {
	case errors.Is(err, core.ErrNotFound):
		return authJSONProblem{404, "ACCOUNT_NOT_FOUND", "The requested account was not found."}
	case errors.Is(err, core.ErrAccountIdentityChanged):
		return authJSONProblem{409, "ACCOUNT_CHANGED", "This account changed. Reload its data before updating."}
	case errors.Is(err, core.ErrInvalidAPIToken):
		return authJSONProblem{401, "INVALID_API_TOKEN", "A valid TK Register API token is required."}
	case errors.Is(err, core.ErrAPITokenScope):
		return authJSONProblem{403, "INSUFFICIENT_SCOPE", "This API token does not have the required permission."}
	default:
		return authJSONError(err)
	}
}

func agyAuthJSONFail(w http.ResponseWriter, p authJSONProblem) {
	if p.code == "INSUFFICIENT_SCOPE" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="tk-register", error="insufficient_scope", scope="`+core.AGYAuthJSONUpdateScope+`"`)
	} else if p.code == "INVALID_API_TOKEN" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="tk-register", error="invalid_token"`)
	}
	authJSONFail(w, p)
}

func agyAuthJSONLocalFailure(w http.ResponseWriter, err error) {
	var validation *core.VendorError
	if errors.As(err, &validation) {
		vendorFailure(w, err)
		return
	}
	if errors.Is(err, core.ErrNotFound) || errors.Is(err, core.ErrAccountIdentityChanged) ||
		errors.Is(err, core.ErrAccountOwnershipConflict) || errors.Is(err, core.ErrInvalidAPIToken) ||
		errors.Is(err, core.ErrAPITokenScope) || errors.Is(err, core.ErrCurrentCredentialRunning) {
		agyAuthJSONFail(w, agyAuthJSONProblem(err))
		return
	}
	internal(w)
}

func (a *app) agyAccountAuthJSONAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		fail(w, 405, "METHOD_NOT_ALLOWED", "Use POST to update account Auth JSON.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 70*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	user, token, valid := a.authenticateBearer(w, r, core.AGYAuthJSONUpdateScope)
	if !valid {
		return
	}
	if r.URL.RawQuery != "" {
		fail(w, 400, "INVALID_REQUEST", "Send username, account and auth_json in the JSON request body.")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		fail(w, 415, "INVALID_CONTENT_TYPE", "Use application/json.")
		return
	}
	input, err := decodeAGYAuthJSONAPIInput(http.MaxBytesReader(w, r.Body, 3<<20))
	if err != nil {
		fail(w, 400, "INVALID_REQUEST", "Provide username, account and auth_json in one JSON object. Do not include extra or duplicate fields.")
		return
	}
	if input.Username != core.NormalizeEmail(user.Email) {
		fail(w, 404, "ACCOUNT_NOT_FOUND", "The requested account was not found.")
		return
	}
	target, err := a.store.AGYAccountAuthJSONTarget(ctx, user.ID, "tk-register-0", input.Account)
	if err != nil {
		agyAuthJSONLocalFailure(w, err)
		return
	}
	normalized, err := core.ValidateAGYAccountAuthJSON(input.AuthJSON, target.Account)
	if err != nil {
		vendorFailure(w, err)
		return
	}
	raw, err := common.Marshal(normalized)
	if err != nil {
		internal(w)
		return
	}
	r = r.WithContext(accountSyncTrace(ctx, "agy_auth_json_update", user.ID, target.ID))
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
	rateKey := redisPrefix + "agy-account-auth-json:rate:POST:" + strconv.FormatUint(user.ID, 10)
	retry, err := loginAttempt.Run(ctx, a.redis, []string{rateKey}, 100, 60).Int()
	if err != nil {
		internal(w)
		return
	}
	if retry > 0 {
		rateFailure(w, retry)
		return
	}
	lease, err := randomToken()
	if err != nil {
		internal(w)
		return
	}
	lockKey := redisPrefix + "agy-account-auth-json:lease:" + digest(strconv.FormatUint(target.VendorID, 10)+":"+core.NormalizeEmail(target.Account))
	locked, err := a.redis.SetNX(ctx, lockKey, lease, 90*time.Second).Result()
	if err != nil {
		internal(w)
		return
	}
	if !locked {
		fail(w, 409, "AUTH_JSON_UPDATE_RUNNING", "An update for this account is already running. Please wait.")
		return
	}
	release := func(key string) {
		releaseCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		_ = releaseSend.Run(releaseCtx, a.redis, []string{key}, lease).Err()
	}
	defer release(lockKey)
	locked, err = a.redis.SetNX(ctx, agyAccountSyncLeaseKey, lease, 90*time.Second).Result()
	if err != nil {
		internal(w)
		return
	}
	if !locked {
		fail(w, 409, "SYNC_RUNNING", "An AGY account sync is running. Please try again shortly.")
		return
	}
	defer release(agyAccountSyncLeaseKey)
	// Finish the bounded write/audit after authorization even if the caller leaves.
	writeCtx, stopWrite := context.WithTimeout(context.WithoutCancel(r.Context()), 55*time.Second)
	defer stopWrite()
	audit, err := a.store.BeginAGYAuthJSONUpdate(writeCtx, target, user.ID, w.Header().Get("X-Request-ID"), "api", &token.ID, &token.Revision, json.RawMessage(raw))
	if err != nil {
		agyAuthJSONLocalFailure(w, err)
		return
	}
	auditID := strconv.FormatUint(audit.ID, 10)
	w.Header().Set("X-Auth-JSON-Audit-ID", auditID)
	selection := agySelection(target)
	selection.BeforeUpdate = func(checkCtx context.Context, info supplier.EditInfo) error {
		if !strings.EqualFold(strings.TrimSpace(info.Account), strings.TrimSpace(target.Account)) || info.RecordID != selection.RecordID {
			return core.ErrAccountIdentityChanged
		}
		return a.store.CheckAGYAuthJSONUpdate(checkCtx, target, audit.ID, info.RecordID)
	}
	updateCtx, stopUpdate := context.WithTimeout(writeCtx, 35*time.Second)
	info, updateErr := a.agyAuthEditor().UpdateAGYAuthJSON(updateCtx, username, password, selection, json.RawMessage(raw))
	stopUpdate()
	at := time.Now().UTC()
	status, code := "updated", ""
	problem := authJSONProblem{}
	if updateErr != nil {
		problem = agyAuthJSONProblem(updateErr)
		if seconds, _, _, _ := supplier.RetryDetails(updateErr); seconds > 0 {
			problem = authJSONProblem{429, "SUPPLIER_RATE_LIMITED", supplierWaitMessage(updateErr)}
		}
		code, status = problem.code, "failed"
		if code == "AUTH_JSON_UPDATE_UNCONFIRMED" {
			status = "unknown"
		} else if code == "AUTH_JSON_UPDATE_REJECTED" || code == "AUTH_JSON_NOT_EDITABLE" || code == "ACCOUNT_OWNERSHIP_CONFLICT" {
			status = "rejected"
		}
	}
	saveCtx, stopSave := context.WithTimeout(context.Background(), 5*time.Second)
	unchanged, persistErr := a.store.FinishAGYAuthJSONUpdate(saveCtx, audit, status, info.RecordID, code, at)
	stopSave()
	if persistErr != nil {
		// Avoid logging raw database errors, which can contain credential data.
		log.Printf("AGY Auth JSON audit completion failed request_id=%s audit_id=%s outcome=%s", audit.RequestID, auditID, status)
	}
	if updateErr != nil {
		if !supplierWaitFailure(w, updateErr) {
			agyAuthJSONFail(w, problem)
		}
		return
	}
	message := "Auth JSON updated. Account status is updated by scheduled background checks."
	if persistErr != nil {
		message = "Auth JSON updated, but local metadata could not be saved. Reload the account before trying again."
	} else if !unchanged {
		message = "Auth JSON updated, but this local account changed during the request. Reload its current data."
	}
	// Read the saved projection only; no collection, submission, or sync job.
	readCtx, stopRead := context.WithTimeout(context.Background(), 5*time.Second)
	account, lookupErr := a.store.LookupAGYSyncedAccountForUser(readCtx, user.ID, "tk-register-0", target.Account)
	stopRead()
	var result any
	if lookupErr == nil {
		result = publicAccountLookup(account, user.Email, values.Int("account_sync_interval_seconds"))
	} else {
		message = "Auth JSON updated, but saved account data could not be loaded. Reload the account."
	}
	ok(w, map[string]any{"updated": true, "audit_id": auditID, "refresh_status": "not_requested", "refresh_message": message, "account": result, "updated_at": at})
}
