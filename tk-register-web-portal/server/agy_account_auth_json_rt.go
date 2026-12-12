package main

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"goapi-tk-register/server/common"
	"goapi-tk-register/server/internal/agy"
	"goapi-tk-register/server/internal/core"
)

type agyAuthJSONRTClient interface {
	RefreshAuthJSON(context.Context, string) (agy.Credentials, error)
	TestProxy(context.Context) (agy.ProxyCheck, error)
}

type agyAuthJSONRTInput struct {
	RefreshToken string
	ProxyMode    string
	ProxyURL     string
}

// RT updates deliberately have no reusable temporary flow or submit payload.
// Reject duplicate keys so proxy selection and token attribution are unambiguous.
func decodeAGYAuthJSONRT(w http.ResponseWriter, r *http.Request, testOnly bool) (agyAuthJSONRTInput, bool) {
	var input agyAuthJSONRTInput
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		fail(w, 415, "INVALID_CONTENT_TYPE", "Use application/json.")
		return input, false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	start, err := d.Token()
	fields := map[string]string{}
	valid := err == nil && start == json.Delim('{')
	for valid && d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		_, duplicate := fields[name]
		if err != nil || !ok || duplicate || name != "proxy_mode" && name != "proxy_url" && (testOnly || name != "refresh_token") {
			valid = false
			break
		}
		var raw json.RawMessage
		var value string
		if d.Decode(&raw) != nil || len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
			valid = false
			break
		}
		fields[name] = value
	}
	if valid {
		end, e := d.Token()
		valid = e == nil && end == json.Delim('}') && d.Decode(new(any)) == io.EOF
	}
	if !valid {
		fail(w, 400, "INVALID_REQUEST", "Check the RT update fields. Do not include extra or duplicate fields.")
		return input, false
	}
	input = agyAuthJSONRTInput{RefreshToken: strings.TrimSpace(fields["refresh_token"]), ProxyMode: fields["proxy_mode"], ProxyURL: strings.TrimSpace(fields["proxy_url"])}
	_, hasProxy := fields["proxy_url"]
	if input.ProxyMode != "saved" && input.ProxyMode != "custom" && input.ProxyMode != "direct" || hasProxy && input.ProxyMode != "custom" || input.ProxyMode == "custom" && (!hasProxy || input.ProxyURL == "") {
		fail(w, 400, "INVALID_REQUEST", "Choose a valid proxy mode and provide proxy_url only for a custom proxy.")
		return input, false
	}
	if !testOnly && (input.RefreshToken == "" || len(input.RefreshToken) > 8192 || strings.IndexFunc(input.RefreshToken, unicode.IsSpace) >= 0 || strings.IndexFunc(input.RefreshToken, unicode.IsControl) >= 0) {
		fail(w, 400, "AGY_INVALID_REFRESH_TOKEN", "Provide one refresh token per request.")
		return input, false
	}
	return input, true
}

func (a *app) newAGYAuthJSONRTClient(proxy string) (agyAuthJSONRTClient, error) {
	if a.agyAuthJSONRTClient != nil {
		return a.agyAuthJSONRTClient(proxy)
	}
	return agy.NewClient(proxy)
}

func (a *app) agyAuthJSONRTProxy(ctx context.Context, target core.AGYSyncedAccount, input agyAuthJSONRTInput) (string, error) {
	if input.ProxyMode == "saved" {
		return a.store.AGYAccountSavedProxy(ctx, target)
	}
	if input.ProxyMode == "custom" {
		return input.ProxyURL, nil
	}
	return "", nil
}

func maskAGYAuthJSONRTProxy(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "[REDACTED]"
	}
	if u.User != nil {
		u.User = url.UserPassword("••••", "••••")
	}
	return strings.ReplaceAll(u.String(), "%E2%80%A2", "•")
}

func (a *app) agyAccountAuthJSONRT(w http.ResponseWriter, r *http.Request, user *core.User, id uint64, admin, testOnly bool) {
	if r.URL.RawQuery != "" {
		fail(w, 400, "INVALID_REQUEST", "Send the update fields in the JSON request body.")
		return
	}
	if r.Method != http.MethodPost && (r.Method != http.MethodGet || testOnly) {
		fail(w, 405, "METHOD_NOT_ALLOWED", "This method is not supported.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 125*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	target, err := a.agyWebAuthJSONTarget(ctx, user, id, admin)
	if err != nil {
		agyAuthJSONLocalFailure(w, err)
		return
	}
	if r.Method == http.MethodGet {
		if !a.limitVendorAction(w, r, user.ID, "agy-auth-update-rt-proxy", 300) {
			return
		}
		proxy, err := a.store.AGYAccountSavedProxy(ctx, target)
		if err != nil {
			agyAuthJSONLocalFailure(w, err)
			return
		}
		ok(w, map[string]any{"has_proxy": proxy != "", "proxy_url_masked": maskAGYAuthJSONRTProxy(proxy)})
		return
	}
	input, valid := decodeAGYAuthJSONRT(w, r, testOnly)
	if !valid {
		return
	}
	if !testOnly {
		a.runAGYAccountAuthJSONUpdate(w, r, user, target, nil, agyAuthJSONOperation{admin: admin, rt: &input})
		return
	}
	if !a.limitVendorAction(w, r, user.ID, "agy-auth-update-rt-proxy-test", 20) {
		return
	}
	proxy, err := a.agyAuthJSONRTProxy(ctx, target, input)
	if err != nil {
		agyAuthJSONLocalFailure(w, err)
		return
	}
	client, err := a.newAGYAuthJSONRTClient(proxy)
	if err != nil {
		agyOAuthFailure(w, err)
		return
	}
	check, err := client.TestProxy(ctx)
	if err != nil {
		agyOAuthFailure(w, err)
		return
	}
	if _, err = a.agyWebAuthJSONTarget(ctx, user, id, admin); err != nil {
		agyAuthJSONLocalFailure(w, err)
		return
	}
	ok(w, map[string]any{"proxy_check": check})
}

// Called while the same account/sync leases used by Auth JSON writes are held.
// Credentials remain in this request only and never enter a submission flow.
func (a *app) prepareAGYAuthJSONRT(w http.ResponseWriter, ctx context.Context, user *core.User, target core.AGYSyncedAccount, operation agyAuthJSONOperation, username, password string) (json.RawMessage, bool) {
	info, err := a.agyAuthEditor().CheckAGYAuthJSON(ctx, username, password, agySelection(target))
	if err != nil {
		if !supplierWaitFailure(w, err) {
			agyAuthJSONFail(w, agyAuthJSONProblem(err))
		}
		return nil, false
	}
	if target.RemoteID == nil || info.RecordID != *target.RemoteID || core.NormalizeEmail(info.Account) != core.NormalizeEmail(target.Account) {
		agyAuthJSONLocalFailure(w, core.ErrAccountIdentityChanged)
		return nil, false
	}
	if !info.Editable {
		fail(w, 409, "AUTH_JSON_NOT_EDITABLE", "The supplier does not allow Auth JSON updates for this account's current status.")
		return nil, false
	}
	proxy, err := a.agyAuthJSONRTProxy(ctx, target, *operation.rt)
	if err != nil {
		agyAuthJSONLocalFailure(w, err)
		return nil, false
	}
	client, err := a.newAGYAuthJSONRTClient(proxy)
	if err != nil {
		agyOAuthFailure(w, err)
		return nil, false
	}
	refreshCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	credentials, err := client.RefreshAuthJSON(refreshCtx, operation.rt.RefreshToken)
	cancel()
	if err != nil {
		agyOAuthFailure(w, err)
		return nil, false
	}
	current, err := a.agyWebAuthJSONTarget(ctx, user, target.ID, operation.admin)
	if err != nil {
		agyAuthJSONLocalFailure(w, err)
		return nil, false
	}
	if agyAuthJSONTarget(current, operation.admin) != agyAuthJSONTarget(target, operation.admin) {
		agyAuthJSONLocalFailure(w, core.ErrAccountIdentityChanged)
		return nil, false
	}
	auth, err := core.ValidateAGYAuthJSON(credentials.AuthJSON)
	if err != nil || core.NormalizeEmail(credentials.Email) == "" || core.NormalizeEmail(credentials.Email) != core.NormalizeEmail(stringValue(auth["id_token_email"])) {
		fail(w, 502, "AGY_INVALID_CREDENTIALS", "Google did not return complete AGY credentials. Try a valid refresh token.")
		return nil, false
	}
	if core.NormalizeEmail(credentials.Email) != core.NormalizeEmail(target.Account) {
		fail(w, 400, "AGY_ACCOUNT_MISMATCH", "The refresh token email must match the account being updated.")
		return nil, false
	}
	raw, err := common.Marshal(auth)
	if err != nil {
		internal(w)
		return nil, false
	}
	return raw, true
}
