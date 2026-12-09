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
		account, err := s.findAGYTarget(targetCtx, username, password, target, &nextRead)
		targetCancel()
		results[i] = AccountResult{Target: target, Err: err}
		if err == nil {
			results[i].Account = &account
		}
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

func (s *session) findAGYTarget(ctx context.Context, username, password string, target Target, nextRead *time.Time) (Account, error) {
	var empty Account
	email := strings.TrimSpace(target.Account)
	if email == "" || len(email) > 512 || strings.ContainsAny(email, "\r\n\x00") {
		return empty, safeError(CodeContractMismatch)
	}
	if target.RecordID != "" && positiveID(json.RawMessage(strconv.Quote(target.RecordID))) != target.RecordID {
		return empty, safeError(CodeContractMismatch)
	}
	var matches []Account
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
				matches = append(matches, row)
			}
		}
		readCount += int64(len(rows))
		if readCount == *total {
			if len(matches) == 0 {
				return empty, authError(CodeAccountNotFound)
			}
			if len(matches) != 1 {
				return empty, authError(CodeAccountAmbiguous)
			}
			return matches[0], nil
		}
		if len(rows) == 0 {
			return empty, safeError(CodeContractMismatch)
		}
	}
	return empty, safeError(CodeContractMismatch)
}
