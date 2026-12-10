package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-redis/redis/v8"
	"goapi-tk-register/server/internal/agy"
	"goapi-tk-register/server/internal/core"
)

const agyFlowLifetime = 30 * time.Minute

type agyOAuthClient interface {
	Exchange(context.Context, string, string) (agy.Credentials, error)
	TestProxy(context.Context) (agy.ProxyCheck, error)
}

type agyFlow struct {
	ID, Provider, VendorID, ProxyURL, AuthURL, State, Verifier string
	OwnerID, AuthVersion                                       uint64
	ExpiresAt                                                  time.Time
	Status, CodeHash, AccountEmail, SubmissionKey              string
	AuthJSON                                                   map[string]any
	ProxyCheck                                                 *agy.ProxyCheck
	Purpose                                                    string
	CredentialSource                                           string
	DetectedPlan                                               string
	SelectedPlan                                               string
	UpdateTarget                                               *agyAuthJSONFlowTarget
	UpdateResult                                               map[string]any
}

func agySubmissionFlow(f agyFlow) bool {
	return (f.Purpose == "" || f.Purpose == "submit") && f.UpdateTarget == nil
}

func agyFlowKey(owner uint64, id string) string {
	return redisPrefix + "agy-credential-flow:" + strconv.FormatUint(owner, 10) + ":" + id
}

func agyFlowMissing() error {
	return credentialProblem(404, "AGY_FLOW_NOT_FOUND", "This AGY authorization has expired or does not exist. Start again.")
}

func agyFlowView(f agyFlow) map[string]any {
	view := map[string]any{"flow_id": f.ID, "status": f.Status, "expires_at": f.ExpiresAt}
	if f.Status == "awaiting_code" {
		view["auth_url"] = f.AuthURL
	}
	if f.AccountEmail != "" {
		view["account_email"] = f.AccountEmail
	}
	if plan := agyRTFlowPlan(f); f.CredentialSource == "refresh_token" && plan != "" {
		view["plan"] = plan
	}
	if f.ProxyCheck != nil {
		view["proxy_check"] = f.ProxyCheck
	}
	if f.Purpose == "update" && f.UpdateResult != nil {
		view["result"] = f.UpdateResult
	}
	return view
}

func (a *app) agyClient(proxy string) (agyOAuthClient, error) {
	if a.agyOAuthClient != nil {
		return a.agyOAuthClient(proxy)
	}
	return agy.NewClient(proxy)
}

func (a *app) currentAGYUser(w http.ResponseWriter, ctx context.Context, user *core.User) bool {
	current, err := a.store.GetUserByID(ctx, user.ID)
	if err != nil || current.Status != "active" || current.AuthVersion != user.AuthVersion || current.Role != user.Role {
		fail(w, 401, "UNAUTHENTICATED", "Please sign in again.")
		return false
	}
	return true
}

func agyOAuthFailure(w http.ResponseWriter, err error) {
	var problem *agy.Error
	if errors.As(err, &problem) {
		// The client deliberately exposes only safe, fixed diagnostic messages.
		fail(w, 502, problem.Code, problem.Error())
		return
	}
	fail(w, 502, "AGY_AUTHORIZATION_FAILED", "AGY authorization could not complete. Start a new authorization and try again.")
}

func (a *app) loadAGYFlow(ctx context.Context, user *core.User, id string) (agyFlow, string, error) {
	var f agyFlow
	if !credentialFlowID.MatchString(id) {
		return f, "", agyFlowMissing()
	}
	value, err := a.redis.Get(ctx, agyFlowKey(user.ID, id)).Result()
	if errors.Is(err, redis.Nil) {
		return f, "", agyFlowMissing()
	}
	if err != nil {
		return f, "", err
	}
	plain, err := a.store.OpenAGYFlow(user.ID, id, value)
	if err != nil || json.Unmarshal([]byte(plain), &f) != nil || f.ID != id || f.OwnerID != user.ID || f.AuthVersion != user.AuthVersion || f.Provider != "agy" || !f.ExpiresAt.After(time.Now()) {
		return agyFlow{}, "", agyFlowMissing()
	}
	return f, value, nil
}

func (a *app) saveAGYFlow(ctx context.Context, f agyFlow, previous string) error {
	ttl := time.Until(f.ExpiresAt)
	if ttl <= 0 || ttl > agyFlowLifetime {
		return agyFlowMissing()
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	sealed, err := a.store.SealAGYFlow(f.OwnerID, f.ID, string(raw))
	if err != nil {
		return err
	}
	key := agyFlowKey(f.OwnerID, f.ID)
	if previous == "" {
		saved, err := a.redis.SetNX(ctx, key, sealed, ttl).Result()
		if err != nil {
			return err
		}
		if !saved {
			return credentialProblem(409, "AGY_FLOW_CONFLICT", "Start a new AGY authorization.")
		}
		return nil
	}
	saved, err := replaceCredentialFlow.Run(ctx, a.redis, []string{key}, previous, sealed, ttl.Milliseconds()).Int()
	if err != nil {
		return err
	}
	if saved != 1 {
		return agyFlowMissing()
	}
	return nil
}

func (a *app) lockAGYFlow(ctx context.Context, user *core.User, id string) (agyFlow, string, func(), error) {
	f, previous, err := a.loadAGYFlow(ctx, user, id)
	if err != nil {
		return f, previous, nil, err
	}
	token, err := randomToken()
	if err != nil {
		return f, previous, nil, err
	}
	key := agyFlowKey(user.ID, id) + ":lease"
	locked, err := a.redis.SetNX(ctx, key, token, 100*time.Second).Result()
	if err != nil {
		return f, previous, nil, err
	}
	if !locked {
		return f, previous, nil, credentialProblem(409, "AGY_FLOW_BUSY", "This AGY authorization is being processed. Please wait.")
	}
	release := func() { a.releaseDeletionLease(key, token) }
	f, previous, err = a.loadAGYFlow(ctx, user, id)
	if err != nil {
		release()
		return f, previous, nil, err
	}
	return f, previous, release, nil
}

func (a *app) agyFlowVendor(ctx context.Context, id string) (core.VendorDTO, error) {
	vendors, err := a.store.Vendors(ctx)
	if err != nil {
		return core.VendorDTO{}, err
	}
	for _, v := range vendors {
		if (id == "" && v.Code == "tk-register-0") || (id != "" && v.ID == id) {
			if !v.Enabled || !v.Configured {
				return v, credentialProblem(409, "AGY_VENDOR_UNAVAILABLE", "This vendor is not configured or is disabled.")
			}
			return v, nil
		}
	}
	return core.VendorDTO{}, credentialProblem(400, "INVALID_VENDOR", "Select an available AGY vendor.")
}

func (a *app) agyCredentialRoutes(w http.ResponseWriter, r *http.Request, user *core.User, route string) {
	if route == "agy/credential-flows/import-rt" && r.Method == http.MethodPost {
		a.importAGYRefreshToken(w, r, user)
		return
	}
	if route == "agy/credential-flows" && r.Method == http.MethodPost {
		a.startAGYFlow(w, r, user)
		return
	}
	if route == "agy/proxy-test" && r.Method == http.MethodPost {
		if !a.limitVendorAction(w, r, user.ID, "agy-proxy-test", 20) {
			return
		}
		var input struct {
			ProxyURL string `json:"proxy_url"`
		}
		if !decodeAGY(w, r, &input) {
			return
		}
		if strings.TrimSpace(input.ProxyURL) == "" {
			fail(w, 400, "INVALID_PROXY", "Enter a proxy URL to test.")
			return
		}
		client, err := a.agyClient(strings.TrimSpace(input.ProxyURL))
		if err != nil {
			agyOAuthFailure(w, err)
			return
		}
		check, err := client.TestProxy(r.Context())
		if err != nil {
			agyOAuthFailure(w, err)
			return
		}
		ok(w, map[string]any{"proxy_check": check})
		return
	}
	parts := strings.Split(strings.TrimPrefix(route, "agy/credential-flows/"), "/")
	if len(parts) == 1 && r.Method == http.MethodGet {
		f, _, err := a.loadAGYFlow(r.Context(), user, parts[0])
		if err == nil && !agySubmissionFlow(f) {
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
		a.exchangeAGYFlow(w, r, user, parts[0])
		return
	}
	fail(w, 404, "NOT_FOUND", "This AGY authorization endpoint does not exist.")
}

func (a *app) startAGYFlow(w http.ResponseWriter, r *http.Request, user *core.User) {
	if !a.limitVendorAction(w, r, user.ID, "agy-authorize", 20) {
		return
	}
	var input struct {
		VendorID string `json:"vendor_id"`
		ProxyURL string `json:"proxy_url"`
	}
	if !decodeAGY(w, r, &input) {
		return
	}
	vendor, err := a.agyFlowVendor(r.Context(), input.VendorID)
	if err != nil {
		vendorFailure(w, err)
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
		value, err := client.TestProxy(r.Context())
		if err != nil {
			agyOAuthFailure(w, err)
			return
		}
		check = &value
	}
	if !a.currentAGYUser(w, r.Context(), user) {
		return
	}
	auth, err := agy.GenerateAuthorization()
	if err != nil {
		vendorFailure(w, err)
		return
	}
	id, err := randomToken()
	if err != nil {
		vendorFailure(w, err)
		return
	}
	f := agyFlow{ID: id, Provider: "agy", Purpose: "submit", OwnerID: user.ID, AuthVersion: user.AuthVersion, VendorID: vendor.ID,
		ProxyURL: proxyURL, AuthURL: auth.URL, State: auth.State, Verifier: auth.Verifier, ExpiresAt: time.Now().UTC().Add(agyFlowLifetime), Status: "awaiting_code", ProxyCheck: check}
	if err := a.saveAGYFlow(r.Context(), f, ""); err != nil {
		vendorFailure(w, err)
		return
	}
	ok(w, agyFlowView(f))
}

func agyCallback(raw, expectedState string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || len(raw) > 16384 || u.Scheme != "http" || u.Host != "localhost:8085" || u.Path != "/callback" || u.User != nil || u.Fragment != "" {
		return "", credentialProblem(400, "AGY_INVALID_CALLBACK", "Paste the complete http://localhost:8085/callback URL from Google.")
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q["state"]) != 1 || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(expectedState)) != 1 {
		return "", credentialProblem(400, "AGY_STATE_MISMATCH", "This callback does not match the current AGY authorization.")
	}
	if q.Get("error") != "" {
		return "", credentialProblem(400, "AGY_AUTHORIZATION_DENIED", "Google authorization was not granted. Start again.")
	}
	if len(q["code"]) != 1 || q.Get("code") == "" || len(q.Get("code")) > 8192 || strings.ContainsAny(q.Get("code"), "\r\n\x00") {
		return "", credentialProblem(400, "AGY_INVALID_CALLBACK", "The callback URL must contain one authorization code.")
	}
	return q.Get("code"), nil
}

func (a *app) exchangeAGYFlow(w http.ResponseWriter, r *http.Request, user *core.User, id string) {
	if !a.limitVendorAction(w, r, user.ID, "agy-exchange", 30) {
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
	if !agySubmissionFlow(f) {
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
	if !a.currentAGYUser(w, r.Context(), user) {
		return
	}
	f.Status, f.CodeHash = "exchanging", digest(code)
	if err := a.saveAGYFlow(r.Context(), f, previous); err != nil {
		vendorFailure(w, err)
		return
	}
	// Persist the result even if the browser disconnects. An interrupted or
	// ambiguous exchange remains unusable, rather than replaying a consumed code.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 60*time.Second)
	defer cancel()
	f, previous, err = a.loadAGYFlow(ctx, user, id)
	if err != nil {
		vendorFailure(w, err)
		return
	}
	credentials, err := client.Exchange(ctx, code, f.Verifier)
	if err != nil {
		f.Status, f.Verifier = "exchange_failed", ""
		if saveErr := a.saveAGYFlow(ctx, f, previous); saveErr != nil {
			vendorFailure(w, saveErr)
			return
		}
		agyOAuthFailure(w, err)
		return
	}
	if !a.currentAGYUser(w, ctx, user) {
		return
	}
	authJSON, err := core.ValidateAGYAuthJSON(credentials.AuthJSON)
	if err != nil || !strings.EqualFold(credentials.Email, stringValue(authJSON["id_token_email"])) {
		f.Status, f.Verifier = "exchange_failed", ""
		if saveErr := a.saveAGYFlow(ctx, f, previous); saveErr != nil {
			vendorFailure(w, saveErr)
			return
		}
		fail(w, 502, "AGY_INVALID_CREDENTIALS", "Google did not return complete AGY credentials. Start a new authorization.")
		return
	}
	f.Status, f.AccountEmail, f.AuthJSON, f.Verifier = "ready", credentials.Email, authJSON, ""
	if err := a.saveAGYFlow(ctx, f, previous); err != nil {
		vendorFailure(w, err)
		return
	}
	ok(w, agyFlowView(f))
}

func (a *app) submitAGYFlow(w http.ResponseWriter, r *http.Request, user *core.User, id string, input core.AGYCreateSubmissionInput) {
	f, previous, release, err := a.lockAGYFlow(r.Context(), user, id)
	if err != nil {
		vendorFailure(w, err)
		return
	}
	defer release()
	if !agySubmissionFlow(f) {
		vendorFailure(w, agyFlowMissing())
		return
	}
	if f.Status != "ready" || f.AuthJSON == nil {
		fail(w, 409, "AGY_AUTHORIZATION_NOT_READY", "Complete Google authorization before submitting.")
		return
	}
	if input.VendorID != "" && input.VendorID != f.VendorID {
		fail(w, 409, "AGY_FLOW_CHANGED", "The vendor has changed. Start a new authorization.")
		return
	}
	if input.Parameters == nil {
		input.Parameters = map[string]any{}
	}
	if _, exists := input.Parameters["auth_json"]; exists {
		fail(w, 400, "AGY_FLOW_CREDENTIAL_OVERRIDE", "Authorized credentials cannot be replaced in this submission.")
		return
	}
	if !strings.EqualFold(strings.TrimSpace(stringValue(input.Parameters["account"])), f.AccountEmail) {
		fail(w, 400, "AGY_ACCOUNT_MISMATCH", "The submitted account must match the authorized Google email.")
		return
	}
	if raw, exists := input.Parameters["proxy_url"]; exists {
		proxy, valid := raw.(string)
		if !valid || strings.TrimSpace(proxy) != f.ProxyURL {
			fail(w, 409, "AGY_FLOW_CHANGED", "The proxy has changed. Start a new authorization.")
			return
		}
	}
	if !credentialFlowID.MatchString(input.ClientRequestKey) || len(input.ClientRequestKey) > 80 {
		fail(w, 400, "INVALID_REQUEST_KEY", "Use a unique request key between 16 and 80 characters.")
		return
	}
	if f.SubmissionKey != "" && f.SubmissionKey != input.ClientRequestKey {
		fail(w, 409, "AGY_FLOW_ALREADY_SUBMITTED", "This authorization is already linked to a submission. Check submission history before continuing.")
		return
	}
	input.VendorID, input.CredentialSource = f.VendorID, "oauth"
	if f.CredentialSource == "refresh_token" {
		boundPlan := agyRTFlowPlan(f)
		if boundPlan == "" {
			fail(w, 409, "AGY_PLAN_NOT_DETECTED", "Validate the refresh token again to confirm the plan selection.")
			return
		}
		if raw, exists := input.Parameters["plan"]; exists {
			if plan, valid := raw.(string); !valid || plan != boundPlan {
				fail(w, 409, "AGY_FLOW_PLAN_MISMATCH", "The submitted plan does not match the verified plan selection. Validate the refresh token again.")
				return
			}
		}
		input.Parameters["plan"] = boundPlan
		input.CredentialSource = f.CredentialSource
	}
	input.Parameters["auth_json"] = f.AuthJSON
	if f.ProxyURL != "" {
		input.Parameters["proxy_url"] = f.ProxyURL
	}
	if _, _, err := core.ValidateAGYSubmissionInput(input.Parameters); err != nil {
		vendorFailure(w, err)
		return
	}
	if f.SubmissionKey == "" {
		f.SubmissionKey = input.ClientRequestKey
		if err := a.saveAGYFlow(r.Context(), f, previous); err != nil {
			vendorFailure(w, err)
			return
		}
	}
	if !a.currentAGYUser(w, r.Context(), user) {
		return
	}
	result, err := a.agyService().Create(r.Context(), user.ID, input, "web", nil)
	if err != nil {
		vendorFailure(w, err)
		return
	}
	ok(w, result)
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}
