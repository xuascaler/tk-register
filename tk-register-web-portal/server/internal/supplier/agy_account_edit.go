package supplier

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"goapi-tk-register/server/common"
)

// AGYAccountEdit contains only fields supported by the AGY website edit form.
// The caller resolves immutable identity and current values from local audits,
// checks ownership, and holds the AGY mutation lease throughout the operation.
// Nil credentials/proxy mean keep; a non-nil empty proxy explicitly removes it.
type AGYAccountEdit struct {
	Plan, PlanStartTime, PlanEndTime, RegisterTime, RegisterLocation, Remark string
	AuthJSON                                                                 json.RawMessage
	ProxyURL                                                                 *string
}

func agyAccountEditBody(target Target, edit AGYAccountEdit) (map[string]any, error) {
	if target.RecordID == "" || positiveID(json.RawMessage(strconv.Quote(target.RecordID))) != target.RecordID ||
		strings.TrimSpace(target.Account) == "" || len(target.Account) > 254 || strings.ContainsAny(target.Account, "\r\n\x00") ||
		!strings.HasPrefix(edit.Plan, "agy/") || len(edit.Plan) > 64 || strings.TrimSpace(edit.RegisterLocation) == "" || len(edit.RegisterLocation) > 16 || len([]rune(edit.Remark)) > 2000 {
		return nil, safeError(CodeContractMismatch)
	}
	for _, date := range []string{edit.RegisterTime, edit.PlanStartTime, edit.PlanEndTime} {
		if _, err := time.Parse("2006-01-02", date); err != nil {
			return nil, safeError(CodeContractMismatch)
		}
	}
	if edit.RegisterTime > edit.PlanStartTime || edit.PlanEndTime <= edit.PlanStartTime {
		return nil, safeError(CodeContractMismatch)
	}
	body := map[string]any{
		"provider": "agy", "account_type": 2, "account_id": target.Account,
		"cpa_plan": edit.Plan, "cpa_plan_start_time": edit.PlanStartTime,
		"cpa_plan_end_time": edit.PlanEndTime, "cpa_register_location": edit.RegisterLocation,
		"cpa_register_time": edit.RegisterTime,
		"remark":            edit.Remark,
	}
	// Do not send unrelated provider fields, masked credentials, or blank auth.
	// An absent cpa_proxy_url is the website's unchanged-proxy contract.
	if len(edit.AuthJSON) != 0 {
		var object map[string]json.RawMessage
		if len(edit.AuthJSON) > maxAGYAuthJSONBytes || common.Unmarshal(edit.AuthJSON, &object) != nil || len(object) == 0 {
			return nil, &Error{Code: CodeInvalidAuthJSON, Message: "AGY Auth JSON must be a non-empty JSON object no larger than 1 MiB."}
		}
		body["cpa_auth_json"] = string(edit.AuthJSON)
	}
	if edit.ProxyURL != nil {
		proxy := *edit.ProxyURL
		if len(proxy) > 4096 || strings.Contains(proxy, "****") || strings.Contains(proxy, "••") {
			return nil, safeError(CodeContractMismatch)
		}
		body["cpa_proxy_url"] = proxy
	}
	return body, nil
}

// UpdateAGYAccount uses the already accepted supplier Return ID. Opening or
// saving the editor never fetches an upstream account to refill metadata. The
// supplier remains authoritative for status/lock eligibility at PUT time.
// Shared transport performs exactly one PUT, never replaying an uncertain write.
func (c *Client) UpdateAGYAccount(ctx context.Context, username, password string, target Target, edit AGYAccountEdit) (EditInfo, error) {
	info := EditInfo{RecordID: target.RecordID, Account: target.Account, Plan: edit.Plan}
	body, err := agyAccountEditBody(target, edit)
	if err != nil {
		return info, err
	}
	if target.BeforeUpdate == nil {
		return info, safeError(CodeContractMismatch)
	}
	s := c.newSession()
	defer s.http.CloseIdleConnections()
	s.classifyReadErrors = true
	if err := s.authenticate(ctx, username, password, false); err != nil {
		return info, err
	}
	if err := target.BeforeUpdate(ctx, info); err != nil {
		return info, err
	}
	return info, s.updateRequest(ctx, target.RecordID, body)
}
