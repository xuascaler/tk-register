package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"goapi-tk-register/server/internal/core"
)

const agyAccountEditAPIPath = agyAccountsAPIPath + "/edit"

type agyAccountEditAPIInput struct {
	Username string
	Account  string
	Patch    core.AGYAccountEditPatch
}

// Presence is part of this API's contract: omitted fields stay unchanged,
// explicit empty notes/proxy clear their value, and null is never omission.
func decodeAGYAccountEditAPIInput(reader io.Reader) (agyAccountEditAPIInput, error) {
	var input agyAccountEditAPIInput
	invalid := errors.New("invalid AGY account edit request")
	d := json.NewDecoder(reader)
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return input, invalid
	}
	seen := make(map[string]bool)
	changes := 0
	for d.More() {
		key, err := d.Token()
		name, valid := key.(string)
		if err != nil || !valid || seen[name] {
			return input, invalid
		}
		seen[name] = true
		var raw json.RawMessage
		if d.Decode(&raw) != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return input, invalid
		}
		var dest *string
		switch name {
		case "username":
			dest = &input.Username
		case "account":
			dest = &input.Account
		case "plan":
			input.Patch.Plan = new(string)
			dest = input.Patch.Plan
		case "register_time":
			input.Patch.RegisterTime = new(string)
			dest = input.Patch.RegisterTime
		case "plan_start_time":
			input.Patch.PlanStartTime = new(string)
			dest = input.Patch.PlanStartTime
		case "plan_end_time":
			input.Patch.PlanEndTime = new(string)
			dest = input.Patch.PlanEndTime
		case "remark":
			input.Patch.Remark = new(string)
			dest = input.Patch.Remark
		case "proxy_url":
			input.Patch.ProxyURL = new(string)
			dest = input.Patch.ProxyURL
		case "auth_json":
			if len(raw) > 0 && raw[0] == '"' {
				var text string
				if json.Unmarshal(raw, &text) != nil {
					return input, invalid
				}
				raw = json.RawMessage(strings.TrimSpace(text))
			}
			raw = bytes.TrimSpace(raw)
			if len(raw) == 0 || raw[0] != '{' || !json.Valid(raw) {
				return input, invalid
			}
			input.Patch.AuthJSON = raw
		default:
			return input, invalid
		}
		if dest != nil && json.Unmarshal(raw, dest) != nil {
			return input, invalid
		}
		if name == "plan" || name == "register_time" || name == "plan_start_time" || name == "plan_end_time" {
			if strings.TrimSpace(*dest) == "" {
				return input, invalid
			}
		}
		if name != "username" && name != "account" {
			changes++
		}
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') || d.Decode(new(any)) != io.EOF {
		return input, invalid
	}
	input.Username = core.NormalizeEmail(input.Username)
	input.Account = strings.TrimSpace(input.Account)
	if !seen["username"] || !seen["account"] || changes == 0 || !validAccountLookupIdentity(input.Username, input.Account) {
		return input, invalid
	}
	return input, nil
}

func agyAccountEditAPIFail(w http.ResponseWriter, problem authJSONProblem) {
	if problem.code == "INSUFFICIENT_SCOPE" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="tk-register", error="insufficient_scope", scope="`+core.AGYAccountEditScope+`"`)
	} else if problem.code == "INVALID_API_TOKEN" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="tk-register", error="invalid_token"`)
	}
	authJSONFail(w, problem)
}

func (a *app) agyAccountEditAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		fail(w, 405, "METHOD_NOT_ALLOWED", "Use POST to edit an AGY account.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 70*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	user, token, valid := a.authenticateBearer(w, r, core.AGYAccountEditScope)
	if !valid {
		return
	}
	if r.URL.RawQuery != "" {
		fail(w, 400, "INVALID_REQUEST", "Send username, account and edit fields in the JSON request body.")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		fail(w, 415, "INVALID_CONTENT_TYPE", "Use application/json.")
		return
	}
	input, err := decodeAGYAccountEditAPIInput(http.MaxBytesReader(w, r.Body, 3<<20))
	if err != nil {
		fail(w, 400, "INVALID_REQUEST", "Provide username, account and at least one edit field. Do not include null, extra or duplicate fields.")
		return
	}
	// Personal tokens cannot use administrator or member visibility to mutate
	// accounts belonging to anyone else.
	if input.Username != core.NormalizeEmail(user.Email) {
		fail(w, 404, "ACCOUNT_NOT_FOUND", "The requested account was not found.")
		return
	}
	if !a.limitVendorAction(w, r, user.ID, "agy-account-edit-api", 100) {
		return
	}
	target, err := a.store.AGYAccountAuthJSONTarget(ctx, user.ID, "tk-register-0", input.Account)
	if err != nil {
		agyAccountEditAPIFail(w, agyEditProblem(err))
		return
	}
	a.runAGYAccountEdit(w, r, &user, target, agyAccountEditRequest{patch: &input.Patch, token: &token})
}
