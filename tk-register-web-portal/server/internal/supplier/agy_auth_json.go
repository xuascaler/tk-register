package supplier

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"goapi-tk-register/server/common"
)

const maxAGYAuthJSONBytes = 1 << 20

const CodeAGYRegistrationDateRequired = "supplier_agy_registration_date_required"

// CheckAGYAuthJSON reads the AGY website's current identity and editability.
// It never invokes Target.BeforeUpdate or returns the existing credentials.
func (c *Client) CheckAGYAuthJSON(ctx context.Context, username, password string, target Target) (EditInfo, error) {
	s := c.newSession()
	defer s.http.CloseIdleConnections()
	s.classifyReadErrors = true
	if err := s.authenticate(ctx, username, password, false); err != nil {
		return EditInfo{}, err
	}
	row, err := s.findAGYEditAccount(ctx, username, password, target)
	if err == nil && row.info.Editable {
		_, err = row.agyRegistrationDate()
	}
	return row.info, err
}

// UpdateAGYAuthJSON changes the credentials of an existing website row. It is
// independent of submission and Claude's edit-body construction. The caller
// validates the complete AGY credential schema and holds an AGY mutation lease.
func (c *Client) UpdateAGYAuthJSON(ctx context.Context, username, password string, target Target, authJSON json.RawMessage) (EditInfo, error) {
	var object map[string]json.RawMessage
	if len(authJSON) > maxAGYAuthJSONBytes || common.Unmarshal(authJSON, &object) != nil || len(object) == 0 {
		return EditInfo{}, &Error{Code: CodeInvalidAuthJSON, Message: "AGY Auth JSON must be a non-empty JSON object no larger than 1 MiB."}
	}
	s := c.newSession()
	defer s.http.CloseIdleConnections()
	s.classifyReadErrors = true
	if err := s.authenticate(ctx, username, password, false); err != nil {
		return EditInfo{}, err
	}
	// Always re-read metadata and eligibility at save time. The expected Return
	// ID, when supplied, must still identify this exact email/provider record.
	row, err := s.findAGYEditAccount(ctx, username, password, target)
	if err != nil {
		return EditInfo{}, err
	}
	if !row.info.Editable {
		return row.info, authError(CodeNotEditable)
	}
	body, err := row.agyAuthJSONUpdateBody(authJSON)
	if err != nil {
		return row.info, err
	}
	encrypted, err := encryptPassword(s.publicKey, "")
	if err != nil {
		return row.info, safeError(CodeContractMismatch)
	}
	body["enc_adc_config"] = encrypted
	if target.BeforeUpdate != nil {
		if err := target.BeforeUpdate(ctx, row.info); err != nil {
			return row.info, err
		}
	}
	// Shared transport has no PUT replay, including on expired authentication.
	return row.info, s.updateRequest(ctx, row.info.RecordID, body)
}

func (s *session) findAGYEditAccount(ctx context.Context, username, password string, target Target) (editRecord, error) {
	var empty editRecord
	email := strings.TrimSpace(target.Account)
	if email == "" || len(email) > 512 || strings.ContainsAny(email, "\r\n\x00") ||
		(target.RecordID != "" && positiveID(json.RawMessage(strconv.Quote(target.RecordID))) != target.RecordID) {
		return empty, safeError(CodeContractMismatch)
	}
	var matches []editRecord
	var nextRead time.Time
	seen := make(map[string]bool)
	readCount, expectedTotal := int64(0), int64(-1)
	for page := 1; page <= maxTargetSearchPages; page++ {
		params := url.Values{
			"status": {"all"}, "provider": {"agy"}, "account_type": {"2"},
			"keyword": {email}, "page": {strconv.Itoa(page)}, "page_size": {strconv.Itoa(pageSize)},
		}
		status, body, err := s.agyTargetRead(ctx, username, password, apiPrefix+"/accounts?"+params.Encode(), &nextRead)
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
		if err != nil || total == nil || *total > maxTargetSearchPages*pageSize || len(result.List) == 0 ||
			strings.TrimSpace(string(result.List)) == "null" || (expectedTotal >= 0 && expectedTotal != *total) {
			return empty, safeError(CodeContractMismatch)
		}
		expectedTotal = *total
		var rows []editRecord
		if common.Unmarshal(result.List, &rows) != nil || len(rows) > pageSize || readCount+int64(len(rows)) > *total {
			return empty, safeError(CodeContractMismatch)
		}
		for _, row := range rows {
			id := positiveID(row.ID)
			kind, err := optionalInt(row.AccountType)
			if id == "" || seen[id] || row.Provider != "agy" || err != nil || kind == nil || *kind != 2 {
				return empty, safeError(CodeContractMismatch)
			}
			seen[id] = true
			row.config = make(map[string]json.RawMessage)
			if nestedObject(row.AuthConfig, &row.config) != nil {
				return empty, safeError(CodeContractMismatch)
			}
			var account, plan string
			if common.Unmarshal(row.config["account"], &account) != nil || strings.TrimSpace(account) == "" || len(account) > 512 ||
				common.Unmarshal(row.config["plan"], &plan) != nil || !strings.HasPrefix(plan, "agy/") || len(plan) > 256 {
				return empty, safeError(CodeContractMismatch)
			}
			if normalizeAccount(account) != normalizeAccount(email) || (target.RecordID != "" && target.RecordID != id) {
				continue
			}
			row.info = EditInfo{RecordID: id, Account: strings.TrimSpace(account), Plan: plan}
			if err := row.checkAGYAuthJSONEligibility(); err != nil {
				return empty, err
			}
			matches = append(matches, row)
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

func (r *editRecord) checkAGYAuthJSONEligibility() error {
	locked, err := optionalInt(r.IsLocked)
	if err != nil {
		return err
	}
	if locked != nil && *locked != 0 {
		r.info.Reason = "The supplier has locked this account. Auth JSON cannot be updated."
		return nil
	}
	platform, err := numericText(r.PlatformID)
	if err != nil {
		return err
	}
	var platformID int64
	if platform != "" {
		platformID, err = strconv.ParseInt(platform, 10, 64)
		if err != nil {
			return safeError(CodeContractMismatch)
		}
	}
	status := strings.ToLower(strings.TrimSpace(r.Status))
	if platformID > 0 && status != "ban" && status != "offline" && status != "login_failed" {
		r.info.Reason = "The supplier does not allow Auth JSON updates for this account in its current state."
		return nil
	}
	// The website also treats its negative pending-sync ID as not yet assigned.
	r.info.Editable = true
	return nil
}

func (r editRecord) agyRegistrationDate() (string, error) {
	// Legacy accounts may predate the supplier's required registration date.
	// Never invent one from the current date, plan dates or creation timestamp.
	var registrationDate string
	if raw, exists := r.config["register_time"]; exists && string(raw) != "null" {
		if common.Unmarshal(raw, &registrationDate) != nil {
			return "", safeError(CodeContractMismatch)
		}
	}
	if strings.TrimSpace(registrationDate) == "" {
		return "", &Error{Code: CodeAGYRegistrationDateRequired, Message: "This AGY account has no registration date. Add register_time through Edit account before updating Auth JSON.", RequestNotSent: true}
	}
	if _, err := time.Parse("2006-01-02", registrationDate); err != nil {
		return "", safeError(CodeContractMismatch)
	}
	return registrationDate, nil
}

func (r editRecord) agyAuthJSONUpdateBody(authJSON json.RawMessage) (map[string]any, error) {
	registrationDate, err := r.agyRegistrationDate()
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"provider": "agy", "model": r.Model, "account_type": 2,
		"account_id": r.info.Account, "remark": r.Remark,
		"adc_config": "", "api_key": "", "region": "", "aws_region": "",
		"aws_project_id": "", "aws_auth_type": "arn", "proxy_type": "", "proxy_region": "",
		"cpa_auth_json":     strings.TrimSpace(string(authJSON)),
		"cpa_register_time": registrationDate,
	}
	for _, key := range []string{"plan", "plan_start_time", "plan_end_time", "register_location"} {
		var value string
		if common.Unmarshal(r.config[key], &value) != nil || strings.TrimSpace(value) == "" {
			return nil, safeError(CodeContractMismatch)
		}
		body["cpa_"+key] = value
	}
	// AGY's edit form omits an unchanged proxy. Never write back a masked proxy
	// or empty cpa_proxy_url. The registration date is preserved from the fresh
	// upstream metadata, just like the other AGY account fields.
	return body, nil
}
