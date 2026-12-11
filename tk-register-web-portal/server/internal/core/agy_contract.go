package core

import (
	"bytes"
	"encoding/json"
	"io"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"goapi-tk-register/server/common"
)

const AGYSubmitPath = "/supplier-account/api/openapi/agy/accounts"

func AGYPlans() []string { return []string{"agy/pro", "agy/ultra-5x", "agy/ultra-20x"} }

func AGYRegistrationLocations() []string {
	return []string{"US", "VN", "SG", "GB", "MY", "DE", "ID", "HK", "ZA", "PH", "CA", "KR", "FR", "JP", "TW", "PT", "AU", "IT", "NL", "BR", "NZ", "PK", "IN", "ES", "DK", "NP", "IL", "EG", "FI", "AE", "PE", "KH", "KE", "GE", "TH", "MX", "LT", "IE", "NG"}
}

func agyEmail(value string) bool {
	if len(value) == 0 || len(value) > 254 || strings.IndexFunc(value, unicode.IsSpace) >= 0 || strings.ContainsRune(value, 0) {
		return false
	}
	parsed, err := mail.ParseAddress(value)
	return err == nil && parsed.Address == value && strings.Contains(value, "@")
}

// ValidateAGYSubmissionInput is independent of Claude's plans, dates and Auth
// JSON shape. The safe map is the only request data stored outside encryption.
func ValidateAGYSubmissionInput(input map[string]any) (map[string]any, map[string]any, error) {
	invalid := func(message string) (map[string]any, map[string]any, error) {
		return nil, nil, vendorError(400, "INVALID_PARAMETERS", message)
	}
	allowed := map[string]bool{"plan": true, "account": true, "auth_json": true, "register_location": true, "register_time": true, "plan_start_time": true, "plan_end_time": true, "proxy_url": true, "remark": true}
	for key := range input {
		if !allowed[key] {
			return invalid("An unsupported AGY account parameter was supplied.")
		}
	}
	out := map[string]any{}
	for _, key := range []string{"plan", "account", "register_location", "register_time", "plan_start_time", "plan_end_time"} {
		value, err := stringField(input, key, true, 254)
		if err != nil {
			return invalid(err.Error())
		}
		out[key] = strings.TrimSpace(value)
	}
	if !enumValue(out["plan"].(string), AGYPlans()...) {
		return invalid("Choose a supported AGY plan.")
	}
	account := NormalizeEmail(out["account"].(string))
	if !agyEmail(account) {
		return invalid("Use a valid AGY account email address.")
	}
	out["account"] = account
	if !enumValue(out["register_location"].(string), AGYRegistrationLocations()...) {
		return invalid("Choose a supported AGY registration location.")
	}
	start, end := out["plan_start_time"].(string), out["plan_end_time"].(string)
	registered := out["register_time"].(string)
	if !validDate(registered) {
		return invalid("Use YYYY-MM-DD for the registration date.")
	}
	if !validDate(start) || !validDate(end) {
		return invalid("Use YYYY-MM-DD for plan dates.")
	}
	if registered > start {
		return invalid("Registration date must be on or before the plan start date.")
	}
	if end <= start {
		return invalid("Plan end date must be after the plan start date.")
	}
	auth, err := ValidateAGYAuthJSON(input["auth_json"])
	if err != nil {
		return nil, nil, err
	}
	if NormalizeEmail(auth["id_token_email"].(string)) != account {
		return invalid("The Auth JSON email must match the AGY account email.")
	}
	out["auth_json"] = auth
	if _, exists := input["proxy_url"]; exists {
		proxy, err := stringField(input, "proxy_url", false, 4096)
		if err != nil || (proxy != "" && !validAGYProxyURL(proxy)) {
			return invalid("Use a valid HTTP, HTTPS, SOCKS5 or SOCKS5H proxy URL.")
		}
		if proxy != "" {
			out["proxy_url"] = proxy
		}
	}
	if _, exists := input["remark"]; exists {
		remark, err := stringField(input, "remark", false, 2000)
		if err != nil {
			return invalid("The remark must be at most 2000 characters.")
		}
		if remark != "" {
			out["remark"] = remark
		}
	}
	safe := make(map[string]any, len(out))
	for key, value := range out {
		if key == "auth_json" || key == "proxy_url" {
			safe[key] = "[REDACTED]"
		} else {
			safe[key] = value
		}
	}
	return out, safe, nil
}

// Unknown Auth JSON fields are preserved inside the encrypted snapshot and
// outbound body. The upstream documentation does not define an auth_method enum.
func ValidateAGYAuthJSON(input any) (map[string]any, error) {
	invalid := func(message string) (map[string]any, error) {
		return nil, vendorError(400, "INVALID_PARAMETERS", message)
	}
	var raw []byte
	var err error
	if value, ok := input.(string); ok {
		raw = []byte(value)
	} else {
		raw, err = common.Marshal(input)
	}
	if err != nil || len(raw) == 0 || len(raw) > 1<<20 {
		return invalid("AGY Auth JSON must be a JSON object no larger than 1 MiB.")
	}
	var auth map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&auth) != nil || auth == nil || decoder.Decode(new(any)) != io.EOF {
		return invalid("AGY Auth JSON must be a JSON object.")
	}
	method, err := stringField(auth, "auth_method", true, 64)
	if err != nil || strings.IndexFunc(method, unicode.IsControl) >= 0 {
		return invalid("AGY Auth JSON requires a nonempty auth_method.")
	}
	email, err := stringField(auth, "id_token_email", true, 254)
	if err != nil || !agyEmail(email) {
		return invalid("AGY Auth JSON requires a valid id_token_email.")
	}
	token, ok := auth["token"].(map[string]any)
	if !ok {
		return invalid("AGY Auth JSON requires a token object.")
	}
	for _, key := range []string{"access_token", "refresh_token"} {
		value, err := stringField(token, key, true, 64<<10)
		if err != nil || strings.IndexFunc(value, unicode.IsSpace) >= 0 || strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return invalid("AGY Auth JSON requires nonempty access_token and refresh_token values.")
		}
	}
	expiry, err := stringField(token, "expiry", true, 80)
	if err != nil {
		return invalid("AGY token expiry must use RFC3339 format.")
	}
	if _, err = time.Parse(time.RFC3339, expiry); err != nil {
		return invalid("AGY token expiry must use RFC3339 format.")
	}
	return auth, nil
}

func validAGYProxyURL(value string) bool {
	if strings.IndexFunc(value, unicode.IsSpace) >= 0 || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return false
	}
	proxy, err := url.Parse(value)
	if err != nil || !enumValue(proxy.Scheme, "http", "https", "socks5", "socks5h") || proxy.Hostname() == "" || proxy.Fragment != "" || proxy.RawQuery != "" || (proxy.Path != "" && proxy.Path != "/") {
		return false
	}
	if port := proxy.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return false
		}
	}
	return true
}

func parseAGYAcceptance(raw []byte) (string, string, bool) {
	var body struct {
		ID    json.RawMessage `json:"id"`
		Alias *string         `json:"alias"`
	}
	if json.Unmarshal(raw, &body) != nil || body.Alias == nil || strings.TrimSpace(*body.Alias) == "" || len(*body.Alias) > 160 || strings.IndexFunc(*body.Alias, unicode.IsControl) >= 0 {
		return "", "", false
	}
	id := string(body.ID)
	if len(body.ID) > 0 && body.ID[0] == '"' {
		if json.Unmarshal(body.ID, &id) != nil {
			return "", "", false
		}
	}
	n, err := strconv.ParseUint(id, 10, 64)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != id {
		return "", "", false
	}
	return id, *body.Alias, true
}
