package agy

import (
	"context"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"
)

// ImportRefreshToken exchanges a supplied refresh token for current credentials
// and verifies the account email and supported plan with Google. It never submits an account or
// changes the account's upstream project, plan or privacy settings.
func (c *Client) ImportRefreshToken(ctx context.Context, refreshToken string) (Credentials, error) {
	return c.ImportRefreshTokenWithPlan(ctx, refreshToken, "auto")
}

// ImportRefreshTokenWithPlan verifies credentials and either detects the current
// plan or keeps the caller's explicit Pro/Ultra 5x/Ultra 20x selection. Manual selection does
// not query or change the Google subscription.
func (c *Client) ImportRefreshTokenWithPlan(ctx context.Context, refreshToken, selection string) (Credentials, error) {
	if selection == "" {
		selection = "auto"
	}
	if selection != "auto" && selection != "agy/pro" && selection != "agy/ultra-5x" && selection != "agy/ultra-20x" {
		return Credentials{}, failure("plan", "INVALID_PLAN_SELECTION", 0)
	}
	refreshToken = strings.TrimSpace(refreshToken)
	if !validToken(refreshToken) {
		return Credentials{}, failure("refresh", "INVALID_REFRESH_TOKEN", 0)
	}
	form := url.Values{
		"client_id": {ClientID}, "client_secret": {c.clientSecret},
		"grant_type": {"refresh_token"}, "refresh_token": {refreshToken},
	}
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, TokenURL, strings.NewReader(form.Encode()))
	// A provider may rotate refresh tokens. Do not replay an ambiguous request.
	request.GetBody = nil
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var token struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := c.readJSON(request, "refresh", &token); err != nil {
		return Credentials{}, err
	}
	// Google normally omits refresh_token when it has not been rotated.
	if token.RefreshToken == "" {
		token.RefreshToken = refreshToken
	}
	if !validToken(token.AccessToken) || !validToken(token.RefreshToken) || token.ExpiresIn <= 0 || token.ExpiresIn > 366*24*60*60 {
		return Credentials{}, failure("refresh", "INVALID_TOKEN_RESPONSE", http.StatusOK)
	}
	if token.TokenType != "" && !strings.EqualFold(token.TokenType, "Bearer") {
		return Credentials{}, failure("refresh", "INVALID_TOKEN_RESPONSE", http.StatusOK)
	}
	expiry := c.now().UTC().Add(time.Duration(token.ExpiresIn) * time.Second)

	request, _ = http.NewRequestWithContext(ctx, http.MethodGet, UserInfoURL, nil)
	request.Header.Set("Authorization", "Bearer "+token.AccessToken)
	var identity struct {
		Email string `json:"email"`
	}
	if err := c.readJSON(request, "userinfo", &identity); err != nil {
		return Credentials{}, err
	}
	email := strings.ToLower(strings.TrimSpace(identity.Email))
	parsed, err := mail.ParseAddress(email)
	if err != nil || parsed.Address != email || len(email) > 254 || strings.ContainsAny(email, "\r\n\x00 \t") {
		return Credentials{}, failure("userinfo", "INVALID_EMAIL_RESPONSE", http.StatusOK)
	}
	plan := selection
	if selection == "auto" {
		plan, err = c.loadPlan(ctx, token.AccessToken)
		if err != nil {
			return Credentials{}, err
		}
	}
	resultToken := map[string]any{
		"access_token": token.AccessToken, "refresh_token": token.RefreshToken,
		"expiry": expiry.Format(time.RFC3339),
	}
	if token.TokenType != "" {
		resultToken["token_type"] = token.TokenType
	}
	return Credentials{Email: email, Plan: plan, AuthJSON: map[string]any{
		"auth_method": "consumer", "id_token_email": email, "token": resultToken,
	}}, nil
}
