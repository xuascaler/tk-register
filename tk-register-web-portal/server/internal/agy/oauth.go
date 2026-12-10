// Package agy implements the Antigravity OAuth handshake without modifying
// upstream projects, onboarding, privacy settings, or the existing Claude flow.
package agy

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

const (
	AuthorizeURL    = "https://accounts.google.com/o/oauth2/v2/auth"
	TokenURL        = "https://oauth2.googleapis.com/token"
	UserInfoURL     = "https://www.googleapis.com/oauth2/v2/userinfo"
	RedirectURI     = "http://localhost:8085/callback"
	ClientID        = "1071006060591-tmhssin2h21lcre235vtolojh4g403ep.apps.googleusercontent.com"
	Scopes          = "https://www.googleapis.com/auth/cloud-platform https://www.googleapis.com/auth/userinfo.email https://www.googleapis.com/auth/userinfo.profile https://www.googleapis.com/auth/cclog https://www.googleapis.com/auth/experimentsandconfigs"
	proxyCheckURL   = "https://api.ipify.org/?format=json"
	requestTimeout  = 30 * time.Second
	maxResponseBody = 256 << 10
)

type Authorization struct {
	URL      string
	State    string
	Verifier string
}

type Credentials struct {
	Email    string
	Plan     string
	AuthJSON map[string]any
}

type ProxyCheck struct {
	OK        bool      `json:"ok"`
	IP        string    `json:"ip"`
	CheckedAt time.Time `json:"checked_at"`
	ElapsedMS int64     `json:"elapsed_ms"`
}

// Error contains only safe classifications. Provider bodies, URLs, codes and
// tokens are deliberately never included in returned errors.
type Error struct {
	Stage      string
	Code       string
	HTTPStatus int
}

func (e *Error) Error() string {
	switch e.Code {
	case "INVALID_PROXY":
		return "Enter a valid HTTP, HTTPS, SOCKS5 or SOCKS5H proxy URL."
	case "PROXY_FORBIDDEN", "ADDRESS_FORBIDDEN":
		return "The proxy must resolve exclusively to public Internet addresses."
	case "INVALID_CALLBACK":
		return "The authorization callback is invalid. Start a new authorization flow."
	case "INVALID_REFRESH_TOKEN":
		return "Enter a valid refresh token."
	case "INVALID_PLAN_SELECTION":
		return "Choose Auto, Pro, Ultra 5x, or Ultra 20x."
	case "PLAN_QUERY_FAILED":
		return "Unable to read this account's AGY plan. Check the connection and try again."
	case "PLAN_UNSUPPORTED":
		return "Google could not confirm a supported AGY plan. Select Pro, Ultra 5x, or Ultra 20x manually and validate the refresh token again."
	case "INVALID_TOKEN_RESPONSE":
		if e.Stage == "refresh" {
			return "Google did not return complete credentials. Import a valid refresh token or authorize the account again."
		}
		return "Google did not return complete access and refresh tokens. Start a new authorization flow."
	case "INVALID_EMAIL_RESPONSE":
		return "Google did not return a valid account email. Start a new authorization flow."
	case "INVALID_EXIT_IP":
		return "The proxy check did not return a public exit IP address."
	case "REQUEST_TIMEOUT":
		if e.Stage == "proxy_test" {
			return "The proxy test timed out. Check the proxy connection and try again."
		}
		if e.Stage == "refresh" {
			return "The token refresh request timed out. Its result could not be confirmed. Authorize the account again if the refresh token no longer works."
		}
		return "The authorization request timed out. Its result could not be confirmed. Start a new authorization flow instead of resending the code."
	case "CONNECTION_FAILED", "DNS_FAILED":
		if e.Stage == "proxy_test" || e.Stage == "network" {
			return "The proxy connection could not be established. Check the proxy and try again."
		}
		if e.Stage == "refresh" {
			return "The token refresh connection failed. Check the connection and import the refresh token again."
		}
		return "The authorization connection failed. Start a new authorization flow before trying again."
	case "UPSTREAM_REJECTED":
		if e.Stage == "proxy_test" {
			return "The proxy check was rejected. Check the proxy configuration."
		}
		if e.Stage == "refresh" {
			return "Google rejected the refresh token request. Check the refresh token or authorize the account again."
		}
		return "The authorization provider rejected the request. Start a new authorization flow."
	case "INVALID_RESPONSE", "INCOMPLETE_RESPONSE":
		if e.Stage == "proxy_test" {
			return "The proxy check returned an unreadable response."
		}
		if e.Stage == "refresh" {
			return "Google returned an unreadable token refresh response. Authorize the account again if the refresh token no longer works."
		}
		return "The authorization provider returned an unreadable response. Start a new authorization flow."
	case "TARGET_FORBIDDEN", "INVALID_ADDRESS":
		return "The authorization request destination is not permitted."
	default:
		return "Authorization could not be started. Please try again later."
	}
}

func failure(stage, code string, status int) error {
	return &Error{Stage: stage, Code: code, HTTPStatus: status}
}

type Client struct {
	httpClient   *http.Client
	now          func() time.Time
	clientSecret string
}

func GenerateAuthorization() (Authorization, error) {
	state, err := randomValue()
	if err != nil {
		return Authorization{}, err
	}
	verifier, err := randomValue()
	if err != nil {
		return Authorization{}, err
	}
	challenge := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"client_id": {ClientID}, "redirect_uri": {RedirectURI},
		"response_type": {"code"}, "scope": {Scopes}, "state": {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"}, "access_type": {"offline"},
		"prompt": {"consent"}, "include_granted_scopes": {"true"},
	}
	return Authorization{URL: AuthorizeURL + "?" + q.Encode(), State: state, Verifier: verifier}, nil
}

func randomValue() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", failure("start", "RANDOM_UNAVAILABLE", 0)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func NewClient(proxyURL string) (*Client, error) {
	transport, err := newTransport(proxyURL, netDependencies{})
	if err != nil {
		return nil, err
	}
	secret := strings.TrimSpace(os.Getenv("ANTIGRAVITY_OAUTH_CLIENT_SECRET"))
	if secret == "" {
		secret = defaultClientSecret
	}
	return &Client{httpClient: &http.Client{
		Transport: allowedTransport{next: transport}, Timeout: requestTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}, now: time.Now, clientSecret: secret}, nil
}

var verifierPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

func (c *Client) Exchange(ctx context.Context, code, verifier string) (Credentials, error) {
	code = strings.TrimSpace(code)
	if code == "" || len(code) > 8192 || strings.ContainsAny(code, "\r\n\x00") || !verifierPattern.MatchString(verifier) {
		return Credentials{}, failure("exchange", "INVALID_CALLBACK", 0)
	}
	form := url.Values{
		"client_id": {ClientID}, "client_secret": {c.clientSecret}, "code": {code},
		"redirect_uri": {RedirectURI}, "grant_type": {"authorization_code"}, "code_verifier": {verifier},
	}
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, TokenURL, strings.NewReader(form.Encode()))
	// Do not let net/http replay a single-use code after a reused connection fails.
	request.GetBody = nil
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var token struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	// Authorization codes are single-use. Never retry this request automatically.
	if err := c.readJSON(request, "exchange", &token); err != nil {
		return Credentials{}, err
	}
	if !validToken(token.AccessToken) || !validToken(token.RefreshToken) || token.ExpiresIn <= 0 || token.ExpiresIn > 366*24*60*60 {
		return Credentials{}, failure("exchange", "INVALID_TOKEN_RESPONSE", http.StatusOK)
	}
	if token.TokenType != "" && !strings.EqualFold(token.TokenType, "Bearer") {
		return Credentials{}, failure("exchange", "INVALID_TOKEN_RESPONSE", http.StatusOK)
	}
	obtainedAt := c.now().UTC()
	expiry := obtainedAt.Add(time.Duration(token.ExpiresIn) * time.Second)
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
	resultToken := map[string]any{
		"access_token": token.AccessToken, "refresh_token": token.RefreshToken,
		"expiry": expiry.Format(time.RFC3339),
	}
	if token.TokenType != "" {
		resultToken["token_type"] = token.TokenType
	}
	return Credentials{Email: email, AuthJSON: map[string]any{
		"auth_method": "consumer", "id_token_email": email, "token": resultToken,
	}}, nil
}

func validToken(token string) bool {
	return token != "" && len(token) <= 32<<10 && !strings.ContainsAny(token, "\r\n\x00 \t")
}

func (c *Client) TestProxy(ctx context.Context) (ProxyCheck, error) {
	started := c.now()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, proxyCheckURL, nil)
	var result struct {
		IP string `json:"ip"`
	}
	if err := c.readJSON(request, "proxy_test", &result); err != nil {
		return ProxyCheck{}, err
	}
	if !publicAddress(result.IP) {
		return ProxyCheck{}, failure("proxy_test", "INVALID_EXIT_IP", http.StatusOK)
	}
	finished := c.now()
	return ProxyCheck{OK: true, IP: result.IP, CheckedAt: finished.UTC(), ElapsedMS: finished.Sub(started).Milliseconds()}, nil
}

func (c *Client) readJSON(request *http.Request, stage string, out any) error {
	response, err := c.httpClient.Do(request)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return failure(stage, "REQUEST_TIMEOUT", 0)
		}
		var safe *Error
		if errors.As(err, &safe) {
			return failure(stage, safe.Code, 0)
		}
		return failure(stage, "CONNECTION_FAILED", 0)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return failure(stage, "UPSTREAM_REJECTED", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBody+1))
	if err != nil {
		return failure(stage, "INCOMPLETE_RESPONSE", response.StatusCode)
	}
	if len(body) > maxResponseBody || json.Unmarshal(body, out) != nil {
		return failure(stage, "INVALID_RESPONSE", response.StatusCode)
	}
	return nil
}
