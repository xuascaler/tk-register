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

	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

type agyAccountEditor interface {
	UpdateAGYAccount(context.Context, string, string, supplier.Target, supplier.AGYAccountEdit) (supplier.EditInfo, error)
}

func (a *app) agyEditor() agyAccountEditor {
	if a.agyAccountEditor != nil {
		return a.agyAccountEditor
	}
	if a.supplierClient != nil {
		return a.supplierClient
	}
	return supplier.NewClient()
}

// Preserve the original credential JSON, and distinguish omitted proxy from
// explicit empty proxy. Reject duplicate/unknown fields and client-selected IDs.
func decodeAGYAccountEdit(reader io.Reader) (core.AGYAccountEditInput, error) {
	var input core.AGYAccountEditInput
	invalid := errors.New("invalid AGY edit fields")
	d := json.NewDecoder(reader)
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
		var raw json.RawMessage
		if d.Decode(&raw) != nil || string(raw) == "null" {
			return input, invalid
		}
		var dest *string
		switch name {
		case "revision":
			dest = &input.Revision
		case "plan":
			dest = &input.Plan
		case "register_time":
			input.RegisterTime = new(string)
			dest = input.RegisterTime
		case "plan_start_time":
			dest = &input.PlanStartTime
		case "plan_end_time":
			dest = &input.PlanEndTime
		case "remark":
			dest = &input.Remark
		case "proxy_url":
			input.ProxyURL = new(string)
			dest = input.ProxyURL
		case "auth_json":
			if len(raw) > 0 && raw[0] == '"' {
				var text string
				if json.Unmarshal(raw, &text) != nil {
					return input, invalid
				}
				raw = json.RawMessage(strings.TrimSpace(text))
			}
			input.AuthJSON = raw
		default:
			return input, invalid
		}
		if dest != nil && json.Unmarshal(raw, dest) != nil {
			return input, invalid
		}
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') || d.Decode(new(any)) != io.EOF {
		return input, invalid
	}
	for _, name := range []string{"revision", "plan", "plan_start_time", "plan_end_time", "remark"} {
		if !seen[name] {
			return input, invalid
		}
	}
	return input, nil
}

func agyEditProblem(err error) authJSONProblem {
	p := agyAuthJSONProblem(err)
	switch p.code {
	case "AUTH_JSON_UPDATE_UNCONFIRMED":
		return authJSONProblem{504, "ACCOUNT_EDIT_UNCONFIRMED", "The supplier has not confirmed the account edit. Check the account before trying again."}
	case "AUTH_JSON_UPDATE_REJECTED":
		return authJSONProblem{502, "ACCOUNT_EDIT_REJECTED", "The supplier rejected the account edit. Saved account information has been retained."}
	case "AUTH_JSON_NOT_EDITABLE":
		return authJSONProblem{409, "ACCOUNT_EDIT_NOT_EDITABLE", "Credentials and proxy cannot be changed in the account's current state."}
	case "AUTH_JSON_UNAVAILABLE":
		return authJSONProblem{502, "ACCOUNT_EDIT_UNAVAILABLE", "The supplier website could not be reached or returned an unsupported response."}
	case "ACCOUNT_NOT_ACCEPTED":
		return authJSONProblem{409, "ACCOUNT_NOT_ACCEPTED", "Only an accepted AGY account can be edited."}
	case "AUTH_JSON_UNSUPPORTED":
		return authJSONProblem{409, "ACCOUNT_EDIT_UNSUPPORTED", "Editing is unavailable for this AGY account."}
	case "AUTH_JSON_LOGIN_FAILED":
		return authJSONProblem{502, "ACCOUNT_EDIT_LOGIN_FAILED", "The supplier website login failed. Ask an administrator to check Account sync settings."}
	default:
		return p
	}
}

type agyAccountEditRequest struct {
	input core.AGYAccountEditInput
	patch *core.AGYAccountEditPatch
	token *core.UserAPIToken
	admin bool
}

func (a *app) agyAccountEdit(w http.ResponseWriter, r *http.Request, user *core.User, id uint64, admin bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		fail(w, 405, "METHOD_NOT_ALLOWED", "Use GET or POST to edit an AGY account.")
		return
	}
	if r.URL.RawQuery != "" {
		fail(w, 400, "INVALID_REQUEST", "Send edit fields in the JSON request body.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 70*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	target, err := a.agyWebAuthJSONTarget(ctx, user, id, admin)
	if err != nil {
		authJSONFail(w, agyEditProblem(err))
		return
	}
	if !a.limitVendorAction(w, r, user.ID, "agy-account-edit-"+r.Method, 100) {
		return
	}
	if r.Method == http.MethodGet {
		form, err := a.store.AGYAccountEditForm(ctx, target)
		if err != nil {
			authJSONFail(w, agyEditProblem(err))
			return
		}
		ok(w, form)
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		fail(w, 415, "INVALID_CONTENT_TYPE", "Use application/json.")
		return
	}
	input, err := decodeAGYAccountEdit(http.MaxBytesReader(w, r.Body, 3<<20))
	if err != nil {
		fail(w, 400, "INVALID_REQUEST", "Provide revision, plan, plan_start_time, plan_end_time and remark. Do not include extra or duplicate fields.")
		return
	}
	a.runAGYAccountEdit(w, r, user, target, agyAccountEditRequest{input: input, admin: admin})
}

// Web edits and token API edits dispatch exactly one write and persist the same
// audit + post-edit sync transaction. Each caller keeps its own authentication.
func (a *app) runAGYAccountEdit(w http.ResponseWriter, r *http.Request, user *core.User, target core.AGYSyncedAccount, request agyAccountEditRequest) {
	ctx := r.Context()
	failEdit := func(problem authJSONProblem) {
		if request.token != nil {
			agyAccountEditAPIFail(w, problem)
		} else {
			authJSONFail(w, problem)
		}
	}
	reauthorize := func(checkCtx context.Context) error {
		if request.token != nil {
			_, err := a.store.AGYAccountAuthJSONTarget(checkCtx, user.ID, "tk-register-0", target.Account)
			return err
		}
		_, err := a.agyWebAuthJSONTarget(checkCtx, user, target.ID, request.admin)
		return err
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
	lease, err := randomToken()
	if err != nil {
		internal(w)
		return
	}
	// This is deliberately the same AGY credential and collection lease used
	// by Auth JSON updates. Claude has separate locks and is not delayed.
	lockKey := redisPrefix + "agy-account-auth-json:lease:" + digest(strconv.FormatUint(target.VendorID, 10)+":"+core.NormalizeEmail(target.Account))
	for _, key := range []string{lockKey, agyAccountSyncLeaseKey} {
		locked, err := a.redis.SetNX(ctx, key, lease, 90*time.Second).Result()
		if err != nil {
			internal(w)
			return
		}
		if !locked {
			code, message := "ACCOUNT_EDIT_RUNNING", "An update for this account is already running. Please wait."
			if key == agyAccountSyncLeaseKey {
				code, message = "SYNC_RUNNING", "An AGY account sync is running. Please try again shortly."
			}
			fail(w, 409, code, message)
			return
		}
		defer func(key string) {
			releaseCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			_ = releaseSend.Run(releaseCtx, a.redis, []string{key}, lease).Err()
		}(key)
	}
	// After authorization, finish the bounded dispatch and audit even if the
	// browser closes. Never retry PUT after a timeout or expired session.
	writeCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 55*time.Second)
	defer stop()
	if err := reauthorize(writeCtx); err != nil {
		failEdit(agyEditProblem(err))
		return
	}
	var op core.AGYAccountEditOperation
	if request.token != nil && request.patch != nil {
		op, err = a.store.BeginAGYAccountEditAPI(writeCtx, target, user.ID, request.token.ID, request.token.Revision, w.Header().Get("X-Request-ID"), *request.patch)
	} else {
		op, err = a.store.BeginAGYAccountEdit(writeCtx, target, user.ID, w.Header().Get("X-Request-ID"), request.input)
	}
	if err != nil {
		failEdit(agyEditProblem(err))
		return
	}
	w.Header().Set("X-Account-Edit-Audit-ID", strconv.FormatUint(op.Audit.ID, 10))
	selection := agySelection(target)
	selection.BeforeUpdate = func(checkCtx context.Context, info supplier.EditInfo) error {
		if info.RecordID != selection.RecordID || !strings.EqualFold(strings.TrimSpace(info.Account), strings.TrimSpace(target.Account)) {
			return core.ErrAccountIdentityChanged
		}
		if err := reauthorize(checkCtx); err != nil {
			return err
		}
		return a.store.CheckAGYAccountEdit(checkCtx, target, op.Audit.ID)
	}
	edit := supplier.AGYAccountEdit{Plan: op.Values.Plan, RegisterTime: op.Values.RegisterTime, PlanStartTime: op.Values.PlanStartTime, PlanEndTime: op.Values.PlanEndTime, RegisterLocation: op.Values.RegisterLocation, Remark: op.Values.Remark, AuthJSON: op.AuthJSON, ProxyURL: op.ProxyURL}
	updateCtx, stopUpdate := context.WithTimeout(writeCtx, 35*time.Second)
	info, updateErr := a.agyEditor().UpdateAGYAccount(updateCtx, username, password, selection, edit)
	stopUpdate()
	if updateErr == nil && (info.RecordID != selection.RecordID || !strings.EqualFold(info.Account, target.Account)) {
		updateErr = &supplier.Error{Code: supplier.CodeUpdateUnconfirmed}
	}
	at := time.Now().UTC()
	status, code := "updated", ""
	var problem authJSONProblem
	if updateErr != nil {
		problem = agyEditProblem(updateErr)
		if seconds, _, _, _ := supplier.RetryDetails(updateErr); seconds > 0 {
			problem = authJSONProblem{429, "SUPPLIER_RATE_LIMITED", supplierWaitMessage(updateErr)}
		}
		status, code = "failed", problem.code
		if code == "ACCOUNT_EDIT_UNCONFIRMED" {
			status = "unknown"
		} else if code == "ACCOUNT_EDIT_REJECTED" || code == "ACCOUNT_EDIT_NOT_EDITABLE" || code == "ACCOUNT_OWNERSHIP_CONFLICT" {
			status = "rejected"
		}
	}
	saveCtx, stopSave := context.WithTimeout(context.Background(), 5*time.Second)
	current, persistErr := a.store.FinishAGYAccountEdit(saveCtx, op, status, info.RecordID, code, at)
	stopSave()
	if persistErr != nil {
		log.Printf("AGY edit audit completion failed request_id=%s audit_id=%d outcome=%s", op.Audit.RequestID, op.Audit.ID, status)
	}
	if updateErr != nil {
		if !supplierWaitFailure(w, updateErr) {
			failEdit(problem)
		}
		return
	}
	readCtx, stopRead := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer stopRead()
	refreshStatus, message := "unconfirmed", "The supplier accepted the edit, but its local sync task could not be confirmed. Reload the account before trying again; do not automatically resend the edit."
	var jobID *string
	localSaved := persistErr == nil && current
	if localSaved {
		job, err := a.store.AGYAccountEditSyncJob(readCtx, target.ID, op.Audit.ID)
		if err == nil {
			id := strconv.FormatUint(job.ID, 10)
			jobID = &id
			refreshStatus, message = "queued", "Account edited. Sync is queued; account status and plan will update after synchronization."
		}
	}
	var result any
	if request.token != nil {
		account, err := a.store.LookupAGYSyncedAccountForUser(readCtx, user.ID, "tk-register-0", target.Account)
		if err == nil {
			result = publicAccountLookup(account, user.Email, values.Int("account_sync_interval_seconds"))
		}
	} else {
		account, err := a.store.AGYAccount(readCtx, user.ID, target.ID, request.admin)
		if err == nil {
			result = account
		}
	}
	ok(w, map[string]any{"updated": true, "audit_id": strconv.FormatUint(op.Audit.ID, 10), "sync_job_id": jobID, "account": result, "updated_at": at, "local_saved": localSaved, "refresh_status": refreshStatus, "refresh_message": message})
}
