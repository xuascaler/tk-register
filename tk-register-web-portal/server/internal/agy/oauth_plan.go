package agy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

const (
	loadCodeAssistURL = "https://cloudcode-pa.googleapis.com/v1internal:loadCodeAssist"
	codeAssistVersion = "2.23.0"
)

// codeAssistTier accepts Google's string and object representations. Invalid
// types fail the query instead of falling back to a different tier.
type codeAssistTier struct {
	ID string `json:"id"`
}

func (t *codeAssistTier) UnmarshalJSON(data []byte) error {
	if strings.HasPrefix(strings.TrimSpace(string(data)), `"`) {
		return json.Unmarshal(data, &t.ID)
	}
	type tier codeAssistTier
	return json.Unmarshal(data, (*tier)(t))
}

// loadPlan only reads the account's existing entitlement. It must never onboard
// a project or change privacy settings to make an unsupported account eligible.
func (c *Client) loadPlan(ctx context.Context, accessToken string) (string, error) {
	body := `{"metadata":{"ideType":"ANTIGRAVITY","ideVersion":"` + codeAssistVersion + `","ideName":"antigravity"}}`
	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, loadCodeAssistURL, strings.NewReader(body))
	request.GetBody = nil
	request.Header.Set("Authorization", "Bearer "+accessToken)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "antigravity/hub/"+codeAssistVersion+" windows/amd64")
	var result struct {
		PaidTier    *codeAssistTier `json:"paidTier"`
		CurrentTier *codeAssistTier `json:"currentTier"`
	}
	// Use the same restricted client as token refresh and identity lookup. No
	// fallback host or retry may bypass the selected proxy or repeat the import.
	if err := c.readJSON(request, "plan", &result); err != nil {
		status := 0
		var safe *Error
		if errors.As(err, &safe) {
			status = safe.HTTPStatus
		}
		return "", failure("plan", "PLAN_QUERY_FAILED", status)
	}
	tierID := ""
	if result.PaidTier != nil {
		tierID = strings.TrimSpace(result.PaidTier.ID)
	}
	if tierID == "" && result.CurrentTier != nil {
		tierID = strings.TrimSpace(result.CurrentTier.ID)
	}
	// Do not infer Pro from a generic standard tier, an unrecognised tier, or
	// the absence of subscription information.
	tierID = strings.ToLower(tierID)
	switch tierID {
	case "g1-pro-tier":
		return "agy/pro", nil
	case "g1-ultra-lite-tier":
		return "agy/ultra-5x", nil
	case "g1-ultra-tier":
		return "agy/ultra-20x", nil
	}
	// Pro variants still share one supplier plan. Ultra variants do not: only
	// the known tier IDs above identify 5x or 20x. Never guess an unknown Ultra
	// variant from its family or its display name (both tiers use the same name).
	prefix, suffix := "g1-pro-", "-tier"
	if strings.HasPrefix(tierID, prefix) && strings.HasSuffix(tierID, suffix) && len(tierID) > len(prefix)+len(suffix) {
		return "agy/pro", nil
	}
	return "", failure("plan", "PLAN_UNSUPPORTED", http.StatusOK)
}
