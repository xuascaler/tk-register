package agy

import (
	"context"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"
	"unicode"
)

// RefreshAuthJSON obtains replacement credentials for an existing account.
// It is independent of account import: there is no plan discovery, submission,
// project creation, authorization flow, or persistent intermediate credential.
func (c *Client) RefreshAuthJSON(ctx context.Context, refreshToken string) (Credentials, error) {
	refreshToken = strings.TrimSpace(refreshToken)
	if refreshToken == "" || len(refreshToken) > 8192 || strings.IndexFunc(refreshToken, unicode.IsSpace) >= 0 || strings.IndexFunc(refreshToken, unicode.IsControl) >= 0 {
		return Credentials{}, failure("refresh", "INVALID_REFRESH_TOKEN", 0)
	}
	form := url.Values{"client_id": {ClientID}, "client_secret": {c.clientSecret}, "grant_type": {"refresh_token"}, "refresh_token": {refreshToken}}
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, TokenURL, strings.NewReader(form.Encode()))
	// Refresh tokens may rotate. Neither the transport nor this operation may
	// replay a token request whose outcome is unknown.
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
	if token.RefreshToken == "" {
		token.RefreshToken = refreshToken
	}
	if !validToken(token.AccessToken) || !validToken(token.RefreshToken) || token.ExpiresIn <= 0 || token.ExpiresIn > 366*24*60*60 || token.TokenType != "" && !strings.EqualFold(token.TokenType, "Bearer") {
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
	if err != nil || parsed.Address != email || len(email) > 254 || strings.IndexFunc(email, unicode.IsSpace) >= 0 || strings.IndexFunc(email, unicode.IsControl) >= 0 {
		return Credentials{}, failure("userinfo", "INVALID_EMAIL_RESPONSE", http.StatusOK)
	}
	resultToken := map[string]any{"access_token": token.AccessToken, "refresh_token": token.RefreshToken, "expiry": expiry.Format(time.RFC3339)}
	if token.TokenType != "" {
		resultToken["token_type"] = token.TokenType
	}
	return Credentials{Email: email, AuthJSON: map[string]any{"auth_method": "consumer", "id_token_email": email, "token": resultToken}}, nil
}
