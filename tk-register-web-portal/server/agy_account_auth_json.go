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

type agyAuthJSONOperation struct {
	token *core.UserAPIToken
	admin bool
	flow  *resolvedAGYAuthJSONFlow
}

// Session callers keep the original authentication version and role throughout
// the bounded update. Member visibility does not authorize credential writes.
func (a *app) agyWebAuthJSONTarget(ctx context.Context, user *core.User, id uint64, admin bool) (core.AGYSyncedAccount, error) {
	current, err := a.store.GetUserByID(ctx, user.ID)
	if err != nil || current.Status != "active" || current.AuthVersion != user.AuthVersion || current.Role != user.Role {
		return core.AGYSyncedAccount{}, &core.VendorError{Status: 401, Code: "UNAUTHENTICATED", Message: "Please sign in again."}
	}
	return a.store.AGYWebAuthJSONTarget(ctx, user.ID, id, admin)
}

// This decoder accepts exactly one method, preserving original JSON numbers.
func decodeAGYWebAuthJSON(reader io.Reader) (json.RawMessage, string, error) {
	invalid := errors.New("provide exactly one auth_json or flow_id")
	d := json.NewDecoder(reader)
	start, err := d.Token()
	if err != nil || start != json.Delim('{') || !d.More() {
		return nil, "", invalid
	}
	key, err := d.Token()
	if err != nil {
		return nil, "", invalid
	}
	var raw json.RawMessage
	if key != "auth_json" && key != "flow_id" {
		return nil, "", invalid
	}
	if d.Decode(&raw) != nil || d.More() {
		return nil, "", invalid
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') || d.Decode(new(any)) != io.EOF {
		return nil, "", invalid
	}
	if key == "flow_id" {
		var id string
		if json.Unmarshal(raw, &id) != nil || !credentialFlowID.MatchString(id) {
			return nil, "", invalid
		}
		return nil, id, nil
	}
	if len(raw) > 0 && raw[0] == '"' {
		// Browser editors send the original document as a string so JavaScript
		// never rounds extension numbers. Unwrap only the envelope string.
		var document string
		if json.Unmarshal(raw, &document) != nil {
			return nil, "", invalid
		}
		raw = json.RawMessage(document)
	}
	return raw, "", nil
}

func (a *app) agyAccountAuthJSON(w http.ResponseWriter, r *http.Request, user *core.User, id uint64, admin bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		fail(w, 405, "METHOD_NOT_ALLOWED", "This method is not supported.")
		return
	}
	if r.URL.RawQuery != "" {
		fail(w, 400, "INVALID_REQUEST", "Send the update fields in the JSON request body.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 70*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	target, err := a.agyWebAuthJSONTarget(ctx, user, id, admin)
	if err != nil {
		agyAuthJSONLocalFailure(w, err)
		return
	}
	if r.Method == http.MethodGet {
		retry, err := loginAttempt.Run(ctx, a.redis, []string{redisPrefix + "agy-account-auth-json:rate:GET:" + strconv.FormatUint(user.ID, 10)}, 300, 60).Int()
		if err != nil {
			internal(w)
			return
		}
		if retry > 0 {
			rateFailure(w, retry)
			return
		}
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
		if target.RemoteID == nil || info.RecordID != *target.RemoteID || !strings.EqualFold(strings.TrimSpace(info.Account), strings.TrimSpace(target.Account)) {
			agyAuthJSONLocalFailure(w, core.ErrAccountIdentityChanged)
			return
		}
		if _, err = a.agyWebAuthJSONTarget(ctx, user, id, admin); err != nil {
			agyAuthJSONLocalFailure(w, err)
			return
		}
		if err = a.store.CheckAGYAuthJSONOwnership(ctx, target); err != nil {
			agyAuthJSONLocalFailure(w, err)
			return
		}
		ok(w, map[string]any{"account": info.Account, "plan": info.Plan, "editable": info.Editable, "reason": info.Reason, "supplier_record_id": info.RecordID, "updated_at": target.AuthJSONUpdatedAt})
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		fail(w, 415, "INVALID_CONTENT_TYPE", "Use application/json.")
		return
	}
	raw, flowID, err := decodeAGYWebAuthJSON(http.MaxBytesReader(w, r.Body, 3<<20))
	if err != nil {
		fail(w, 400, "INVALID_REQUEST", "Provide either auth_json or flow_id, not both. Do not include extra or duplicate fields.")
		return
	}
	operation := agyAuthJSONOperation{admin: admin}
	if flowID != "" {
		operation.flow, err = a.resolveAGYAuthJSONFlow(ctx, user, target, admin, flowID)
		if err != nil {
			vendorFailure(w, err)
			return
		}
		defer operation.flow.release()
		raw = operation.flow.AuthJSON
	}
	auth, err := core.ValidateAGYAccountAuthJSON(string(raw), target.Account)
	if err != nil {
		vendorFailure(w, err)
		return
	}
	raw, err = common.Marshal(auth)
	if err != nil {
		internal(w)
		return
	}
	a.runAGYAccountAuthJSONUpdate(w, r, user, target, raw, operation)
}

func (a *app) runAGYAccountAuthJSONUpdate(w http.ResponseWriter, r *http.Request, user *core.User, target core.AGYSyncedAccount, raw json.RawMessage, operation agyAuthJSONOperation) {
	ctx := r.Context()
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
	source, credentialSource := "web", "json"
	var tokenID, tokenRevision *uint64
	if operation.token != nil {
		source, tokenID, tokenRevision = "api", &operation.token.ID, &operation.token.Revision
	}
	if operation.flow != nil {
		credentialSource = "oauth"
	}
	if source == "web" {
		if _, err := a.agyWebAuthJSONTarget(writeCtx, user, target.ID, operation.admin); err != nil {
			agyAuthJSONLocalFailure(w, err)
			return
		}
	}
	audit, err := a.store.BeginAGYAuthJSONUpdate(writeCtx, target, user.ID, w.Header().Get("X-Request-ID"), source, tokenID, tokenRevision, raw, credentialSource)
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
		if operation.token == nil {
			if _, err := a.agyWebAuthJSONTarget(checkCtx, user, target.ID, operation.admin); err != nil {
				return err
			}
		}
		if err := a.store.CheckAGYAuthJSONUpdate(checkCtx, target, audit.ID, info.RecordID); err != nil {
			return err
		}
		if operation.flow != nil {
			return operation.flow.beforeWrite(checkCtx, a, user)
		}
		return nil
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
		if operation.flow != nil {
			operation.flow.finish(context.Background(), a, status, map[string]any{"code": problem.code, "message": problem.message})
		}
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
	readBase := context.Background()
	if operation.token == nil {
		// Preserve the website request's pinned exchange rate for this response.
		readBase = context.WithoutCancel(r.Context())
	}
	readCtx, stopRead := context.WithTimeout(readBase, 5*time.Second)
	var result any
	var lookupErr error
	if operation.token != nil {
		var account core.AccountDTO
		account, lookupErr = a.store.LookupAGYSyncedAccountForUser(readCtx, user.ID, "tk-register-0", target.Account)
		if lookupErr == nil {
			result = publicAccountLookup(account, user.Email, values.Int("account_sync_interval_seconds"))
		}
	} else {
		var account core.AccountDTO
		account, lookupErr = a.store.AGYAccount(readCtx, user.ID, target.ID, operation.admin)
		if lookupErr == nil {
			result = account
		}
	}
	stopRead()
	if lookupErr != nil {
		message = "Auth JSON updated, but saved account data could not be loaded. Reload the account."
	}
	response := map[string]any{"updated": true, "audit_id": auditID, "refresh_status": "not_requested", "refresh_message": message, "account": result, "updated_at": at}
	if operation.flow != nil {
		operation.flow.finish(context.Background(), a, status, response)
	}
	ok(w, response)
}
