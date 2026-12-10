package main

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode"

	"goapi-tk-register/server/internal/agy"
	"goapi-tk-register/server/internal/core"
)

// Kept separate from the authorization-code client contract: adding RT imports
// must not change the existing Claude or AGY callback exchange paths.
type agyRefreshTokenClient interface {
	ImportRefreshTokenWithPlan(context.Context, string, string) (agy.Credentials, error)
}

func validAGYRTPlan(plan string) bool {
	for _, supported := range core.AGYPlans() {
		if plan == supported {
			return true
		}
	}
	return false
}

// SelectedPlan is bound during manual verification; DetectedPlan remains the
// automatic path. Previously issued flows remain usable only while their
// bound plan is still supported for new submissions.
func agyRTFlowPlan(f agyFlow) string {
	plan := f.SelectedPlan
	if plan == "" {
		plan = f.DetectedPlan
	}
	if !validAGYRTPlan(plan) {
		return ""
	}
	return plan
}

func (a *app) importAGYRefreshToken(w http.ResponseWriter, r *http.Request, user *core.User) {
	if !a.limitVendorAction(w, r, user.ID, "agy-import-rt", 100) {
		return
	}
	var input struct {
		VendorID     string `json:"vendor_id"`
		RefreshToken string `json:"refresh_token"`
		ProxyURL     string `json:"proxy_url"`
		Plan         string `json:"plan"`
	}
	if !decodeAGY(w, r, &input) {
		return
	}
	selection := input.Plan
	if selection == "" {
		selection = "auto"
	}
	if selection != "auto" && !validAGYRTPlan(selection) {
		fail(w, 400, "AGY_INVALID_PLAN_SELECTION", "Choose Auto, Pro, Ultra 5x, or Ultra 20x.")
		return
	}
	token := strings.TrimSpace(input.RefreshToken)
	if token == "" || len(token) > 8192 || strings.ContainsRune(token, '\x00') || strings.IndexFunc(token, unicode.IsSpace) >= 0 {
		fail(w, 400, "AGY_INVALID_REFRESH_TOKEN", "Provide one refresh token per request.")
		return
	}
	vendor, err := a.agyFlowVendor(r.Context(), input.VendorID)
	if err != nil {
		vendorFailure(w, err)
		return
	}
	if !a.currentAGYUser(w, r.Context(), user) {
		return
	}
	proxyURL := strings.TrimSpace(input.ProxyURL)
	client, err := a.agyClient(proxyURL)
	if err != nil {
		agyOAuthFailure(w, err)
		return
	}
	importer, supported := client.(agyRefreshTokenClient)
	if !supported {
		fail(w, 503, "AGY_RT_IMPORT_UNAVAILABLE", "Refresh token import is temporarily unavailable.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	credentials, err := importer.ImportRefreshTokenWithPlan(ctx, token, selection)
	if err != nil {
		agyOAuthFailure(w, err)
		return
	}
	if !a.currentAGYUser(w, ctx, user) {
		return
	}
	authJSON, err := core.ValidateAGYAuthJSON(credentials.AuthJSON)
	email := core.NormalizeEmail(credentials.Email)
	if err != nil || email == "" || !strings.EqualFold(email, stringValue(authJSON["id_token_email"])) {
		fail(w, 502, "AGY_INVALID_CREDENTIALS", "Google did not return complete AGY credentials. Verify the refresh token again.")
		return
	}
	if selection == "auto" && !validAGYRTPlan(credentials.Plan) {
		fail(w, 502, "AGY_PLAN_NOT_DETECTED", "A supported AGY plan could not be detected. Validate the refresh token again.")
		return
	}
	id, err := randomToken()
	if err != nil {
		vendorFailure(w, err)
		return
	}
	f := agyFlow{
		ID: id, Provider: "agy", Purpose: "submit", CredentialSource: "refresh_token",
		OwnerID: user.ID, AuthVersion: user.AuthVersion, VendorID: vendor.ID,
		ProxyURL: proxyURL, ExpiresAt: time.Now().UTC().Add(agyFlowLifetime),
		Status: "ready", AccountEmail: email, AuthJSON: authJSON,
	}
	if selection == "auto" {
		f.DetectedPlan = credentials.Plan
	} else {
		f.SelectedPlan = selection
	}
	if err := a.saveAGYFlow(ctx, f, ""); err != nil {
		vendorFailure(w, err)
		return
	}
	// The public view contains a handle, expiry, status, verified email and plan.
	// Tokens and proxy credentials stay in the existing encrypted AGY flow.
	ok(w, agyFlowView(f))
}
