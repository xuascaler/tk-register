package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"goapi-tk-register/server/common"
	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

const agyAccountAuthJSONAPIPath = agyAccountsAPIPath + "/auth-json"

type agyAccountAuthEditor interface {
	CheckAGYAuthJSON(context.Context, string, string, supplier.Target) (supplier.EditInfo, error)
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
	var upstream *supplier.Error
	if errors.As(err, &upstream) && upstream.Code == supplier.CodeAGYRegistrationDateRequired {
		return authJSONProblem{400, "REGISTRATION_DATE_REQUIRED", "This AGY account has no registration date. Add register_time through Edit account before updating Auth JSON."}
	}
	var local *core.VendorError
	if errors.As(err, &local) {
		return authJSONProblem{local.Status, local.Code, local.Message}
	}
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
	a.runAGYAccountAuthJSONUpdate(w, r, &user, target, json.RawMessage(raw), agyAuthJSONOperation{token: &token})
}
