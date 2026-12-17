package supplier

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"goapi-tk-register/server/common"
)

// CollectAGYTargets is a read-only, bounded AGY website lookup. Return IDs are
// website row IDs; a1_id is a distinct platform mapping and is never a search ID.
// One session and one reauthentication budget are shared by the batch.
func (c *Client) CollectAGYTargets(ctx context.Context, username, password string, targets []Target) ([]AccountResult, error) {
	if len(targets) > maxBatchTargets {
		return nil, safeError(CodeContractMismatch)
	}
	results := make([]AccountResult, len(targets))
	if len(targets) == 0 {
		return results, nil
	}
	ctx, cancel := context.WithTimeout(ctx, maxBatchDuration)
	defer cancel()
	s := c.newSession()
	defer s.http.CloseIdleConnections()
	s.remaining = maxBatchSearchRequests + 5
	s.classifyReadErrors = true
	s.retryAccountQueries = true
	if err := s.authenticate(ctx, username, password, false); err != nil {
		return nil, err
	}
	type key struct{ account, id string }
	seen := make(map[key]AccountResult)
	var nextRead time.Time
	for i, target := range targets {
		k := key{normalizeAccount(target.Account), target.RecordID}
		if result, found := seen[k]; found {
			results[i] = result
			results[i].Target = target
			continue
		}
		targetCtx, targetCancel := context.WithTimeout(ctx, maxTargetDuration)
		match, err := s.findAGYTarget(targetCtx, username, password, target, &nextRead)
		results[i] = AccountResult{Target: target, Err: err}
		if err == nil {
			account := match.account
			if targetCtx.Value(statusReasonsKey{}) == true {
				account.UpstreamErrorMessage, results[i].ReasonError = s.agyStatusReason(targetCtx, username, password, match, &nextRead)
			}
			results[i].Account = &account
		}
		targetCancel()
		seen[k] = results[i]
	}
	return results, nil
}

func (s *session) agyTargetRead(ctx context.Context, username, password, path string, nextRead *time.Time) (int, []byte, error) {
	if s.readAuthError != nil {
		return 0, nil, s.readAuthError
	}
	if s.targetReads >= maxBatchSearchRequests {
		return 0, nil, safeError(CodeUnavailable)
	}
	if err := waitCollection(ctx, max(time.Duration(0), time.Until(*nextRead))); err != nil {
		return 0, nil, collectionTransportError(ctx, err)
	}
	*nextRead = time.Now().Add(minBatchReadInterval)
	s.targetReads++
	status, body, err := s.request(ctx, http.MethodGet, path, nil)
	if err != nil || (status != http.StatusUnauthorized && status != http.StatusForbidden) {
		return status, body, err
	}
	if s.readReauthenticated {
		s.readAuthError = safeError(CodeSessionExpired)
		return 0, nil, s.readAuthError
	}
	s.readReauthenticated = true
	if err = s.reauthenticate(ctx, username, password); err != nil {
		s.readAuthError = err
		return 0, nil, err
	}
	status, body, err = s.request(ctx, http.MethodGet, path, nil)
	if err == nil && (status == http.StatusUnauthorized || status == http.StatusForbidden) {
		s.readAuthError = safeError(CodeSessionExpired)
		return 0, nil, s.readAuthError
	}
	return status, body, err
}

// Keep the matched row's credentials local to this read for redaction only.
type agyTargetMatch struct {
	account    Account
	authConfig json.RawMessage
}

func (s *session) agyStatusReason(ctx context.Context, username, password string, match agyTargetMatch, nextRead *time.Time) (*string, error) {
	if match.account.Status == nil {
		return nil, nil
	}
	var suffix string
	switch *match.account.Status {
	case "sync_failed":
		suffix = "/check-fail-reason"
	case "login_failed", "bound_failed", "banned", "offline":
		suffix = "/claude-status-reason"
	default:
		return nil, nil
	}
	// The supplier uses the same reason endpoints for AGY, keyed by website
	// record ID. Share the target's session, request budget and deadline.
	initialToken := s.token
	status, body, err := s.agyTargetRead(ctx, username, password, apiPrefix+"/accounts/"+match.account.ID+suffix, nextRead)
	if err != nil {
		return nil, err
	}
	if err = readStatus(status); err != nil {
		return nil, err
	}
	var config any
	if nestedObject(match.authConfig, &config) != nil {
		return nil, safeError(CodeContractMismatch)
	}
	// A reason response can follow a session refresh.
	secrets := append([]string{password, initialToken, s.token}, secretLeaves(config, false)...)
	return parseStatusReason(body, secrets...)
}

func (s *session) findAGYTarget(ctx context.Context, username, password string, target Target, nextRead *time.Time) (agyTargetMatch, error) {
	var empty agyTargetMatch
	email := strings.TrimSpace(target.Account)
	if email == "" || len(email) > 512 || strings.ContainsAny(email, "\r\n\x00") {
		return empty, safeError(CodeContractMismatch)
	}
	if target.RecordID != "" && positiveID(json.RawMessage(strconv.Quote(target.RecordID))) != target.RecordID {
		return empty, safeError(CodeContractMismatch)
	}
	var match agyTargetMatch
	matches := 0
	seen := make(map[string]bool)
	readCount, expectedTotal := int64(0), int64(-1)
	for page := 1; page <= maxTargetSearchPages; page++ {
		params := url.Values{
			"status": {"all"}, "provider": {"agy"}, "account_type": {"2"},
			"keyword": {email}, "page": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(pageSize)},
		}
		status, body, err := s.agyTargetRead(ctx, username, password, apiPrefix+"/accounts?"+params.Encode(), nextRead)
		if err != nil {
			return empty, err
		}
		if err = readStatus(status); err != nil {
			return empty, err
		}
		var result struct {
			List  json.RawMessage `json:"list"`
			Total json.RawMessage `json:"total"`
		}
		if common.Unmarshal(body, &result) != nil {
			return empty, safeError(CodeContractMismatch)
		}
		total, err := optionalInt(result.Total)
		if err != nil || total == nil || *total > maxTargetSearchPages*pageSize || len(result.List) == 0 || strings.TrimSpace(string(result.List)) == "null" || (expectedTotal >= 0 && expectedTotal != *total) {
			return empty, safeError(CodeContractMismatch)
		}
		expectedTotal = *total
		var rows []agyRawAccount
		if common.Unmarshal(result.List, &rows) != nil || len(rows) > pageSize || readCount+int64(len(rows)) > *total {
			return empty, safeError(CodeContractMismatch)
		}
		at := time.Now().UTC()
		for _, raw := range rows {
			row, err := parseAGYAccount(raw)
			if err != nil || seen[row.ID] {
				return empty, safeError(CodeContractMismatch)
			}
			seen[row.ID] = true
			row.CollectedAt = at
			if normalizeAccount(row.Account) == normalizeAccount(email) && (target.RecordID == "" || target.RecordID == row.ID) {
				matches++
				match = agyTargetMatch{account: row, authConfig: raw.AuthConfig}
			}
		}
		readCount += int64(len(rows))
		if readCount == *total {
			if matches == 0 {
				return empty, authError(CodeAccountNotFound)
			}
			if matches != 1 {
				return empty, authError(CodeAccountAmbiguous)
			}
			return match, nil
		}
		if len(rows) == 0 {
			return empty, safeError(CodeContractMismatch)
		}
	}
	return empty, safeError(CodeContractMismatch)
}
