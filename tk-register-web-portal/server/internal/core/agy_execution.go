package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"goapi-tk-register/server/common"
	"gorm.io/gorm"
)

// AGYService owns AGY history and account projection. It never calls Claude
// submission, restore, credential-update or synchronization services.
type AGYService struct {
	Store       *Store
	Transport   http.RoundTripper
	ErrorLogger *log.Logger
}

func (v *AGYService) Create(ctx context.Context, userID uint64, input AGYCreateSubmissionInput, source string, apiTokenID *uint64) (AGYSubmissionDetail, error) {
	if !clientKeyPattern.MatchString(input.ClientRequestKey) {
		return AGYSubmissionDetail{}, vendorError(400, "INVALID_REQUEST_KEY", "Provide a unique request key of 16 to 80 letters, digits, underscores or hyphens.")
	}
	if !enumValue(source, "web", "api") || (source == "api") != (apiTokenID != nil) {
		return AGYSubmissionDetail{}, vendorError(400, "INVALID_SOURCE", "Invalid AGY submission source.")
	}
	if input.CredentialSource == "" {
		input.CredentialSource = "json"
	}
	if !enumValue(input.CredentialSource, "json", "oauth", "refresh_token") || (source == "api" && input.CredentialSource == "refresh_token") {
		return AGYSubmissionDetail{}, vendorError(400, "INVALID_SOURCE", "Invalid AGY credential source.")
	}
	normalized, safe, err := ValidateAGYSubmissionInput(input.Parameters)
	if err != nil {
		return AGYSubmissionDetail{}, err
	}
	var user User
	if err = v.Store.DB.WithContext(ctx).Where("id = ? AND status = ?", userID, "active").First(&user).Error; err != nil {
		return AGYSubmissionDetail{}, err
	}
	if apiTokenID != nil {
		var token UserAPIToken
		if err = v.Store.DB.WithContext(ctx).Where("id = ? AND user_id = ? AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)", *apiTokenID, userID, time.Now().UTC()).First(&token).Error; errors.Is(err, gorm.ErrRecordNotFound) {
			return AGYSubmissionDetail{}, vendorError(401, "INVALID_API_TOKEN", "A valid TK Register API token is required.")
		} else if err != nil {
			return AGYSubmissionDetail{}, err
		}
		if !apiTokenHasScope(token.Scope, AGYSubmitScope) {
			return AGYSubmissionDetail{}, vendorError(403, "INSUFFICIENT_SCOPE", "This API token does not permit AGY submissions.")
		}
	}
	if err := v.Store.recoverAGYExecutions(ctx, userID); err != nil {
		return AGYSubmissionDetail{}, err
	}
	var vendor Vendor
	if input.VendorID == "" {
		err = v.Store.DB.WithContext(ctx).Where("code = ?", "tk-register-0").First(&vendor).Error
	} else {
		id, parseErr := ParseBusinessID(input.VendorID)
		if parseErr != nil {
			return AGYSubmissionDetail{}, parseErr
		}
		err = v.Store.DB.WithContext(ctx).First(&vendor, id).Error
	}
	if err != nil {
		return AGYSubmissionDetail{}, err
	}
	canonical, err := jsonText(map[string]any{"vendor_id": idString(vendor.ID), "parameters": normalized})
	if err != nil {
		return AGYSubmissionDetail{}, err
	}
	fingerprint := v.Store.fingerprint(canonical)
	scope := AGYSubmissionScope{OwnerIDs: []uint64{userID}}
	replay := func() (AGYSubmissionDetail, bool, error) {
		var existing AGYSubmission
		err := v.Store.DB.WithContext(ctx).Where("user_id = ? AND client_request_key = ?", userID, input.ClientRequestKey).First(&existing).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return AGYSubmissionDetail{}, false, nil
		}
		if err != nil {
			return AGYSubmissionDetail{}, false, err
		}
		if existing.RequestHash != fingerprint {
			return AGYSubmissionDetail{}, true, vendorError(409, "IDEMPOTENCY_CONFLICT", "This request key was already used with different parameters.")
		}
		detail, err := v.Store.AGYSubmissionDetail(ctx, scope, existing.ID)
		return detail, true, err
	}
	if detail, exists, err := replay(); exists || err != nil {
		return detail, err
	}
	credential, token, err := v.credential(ctx, vendor)
	if err != nil {
		return AGYSubmissionDetail{}, err
	}
	safeJSON, err := jsonText(safe)
	if err != nil {
		return AGYSubmissionDetail{}, err
	}
	secretValues := map[string]any{"auth_json": normalized["auth_json"]}
	if proxy, exists := normalized["proxy_url"]; exists {
		secretValues["proxy_url"] = proxy
	}
	secretJSON, err := jsonText(secretValues)
	if err != nil {
		return AGYSubmissionDetail{}, err
	}
	secret, err := v.Store.encrypt(agySubmissionSecretKey(userID, input.ClientRequestKey), secretJSON)
	if err != nil {
		return AGYSubmissionDetail{}, err
	}
	accountKey := v.Store.fingerprint("agy-account:" + idString(vendor.ID) + ":" + normalized["account"].(string))
	record := AGYSubmission{UserID: userID, VendorID: vendor.ID, CredentialID: credential.ID, ContractVersion: 1,
		ClientRequestKey: input.ClientRequestKey, RequestHash: fingerprint, Source: source, CredentialSource: input.CredentialSource,
		APITokenID: apiTokenID, ActiveAccountKey: &accountKey, Account: normalized["account"].(string), Plan: normalized["plan"].(string),
		ParametersJSON: safeJSON, SecretParametersCiphertext: secret, Status: "running"}
	execution := AGYProtocolExecution{RequestID: uuid.NewString(), Operation: "push", Status: "running", RequestJSON: safeJSON}
	err = v.Store.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&record).Error; err != nil {
			return err
		}
		execution.SubmissionID = record.ID
		if err := tx.Create(&execution).Error; err != nil {
			return err
		}
		_, err := ensureAGYSyncedAccountTx(tx, record)
		return err
	})
	if err != nil {
		if detail, exists, replayErr := replay(); exists || replayErr != nil {
			return detail, replayErr
		}
		var existing AGYSubmission
		if queryErr := v.Store.DB.WithContext(ctx).Where("active_account_key = ?", accountKey).First(&existing).Error; queryErr == nil {
			if existing.Status == "unknown" {
				return AGYSubmissionDetail{}, vendorError(409, "AGY_RESULT_UNCONFIRMED", "An earlier submission for this AGY account is unconfirmed. Contact an administrator and do not resubmit.")
			}
			return AGYSubmissionDetail{}, vendorError(409, "ACCOUNT_ALREADY_SUBMITTED", "This AGY account has already been submitted or is being submitted.")
		}
		return AGYSubmissionDetail{}, persistenceFailure("create_agy_submission", err)
	}
	// Once the intent is durable, a browser disconnect must not interrupt result
	// recording. There is one HTTP call, no retry and no outbound worker queue.
	result := v.execute(vendor, token, execution.RequestID, normalized)
	return v.finish(record, execution, result, normalized, token)
}

func agySubmissionSecretKey(userID uint64, key string) string {
	return "agy-submission:" + idString(userID) + ":" + key
}

func (v *AGYService) credential(ctx context.Context, vendor Vendor) (VendorCredential, string, error) {
	if !vendor.Enabled {
		return VendorCredential{}, "", vendorError(409, "VENDOR_DISABLED", "This vendor is currently disabled.")
	}
	origin, err := url.Parse(vendor.BaseURL)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil || origin.RawQuery != "" || origin.Fragment != "" || origin.Path != "" {
		return VendorCredential{}, "", vendorError(409, "UNSUPPORTED_VENDOR", "The configured vendor must have a valid HTTPS origin.")
	}
	var credential VendorCredential
	if err = v.Store.DB.WithContext(ctx).Where("vendor_id = ?", vendor.ID).Order("id DESC").First(&credential).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return credential, "", vendorError(409, "VENDOR_NOT_CONFIGURED", "An administrator must configure this vendor before accounts can be submitted.")
	} else if err != nil {
		return credential, "", err
	}
	token, err := v.Store.decrypt(credentialKey(vendor.ID), credential.SecretCiphertext)
	if err != nil {
		return credential, "", err
	}
	if strings.TrimSpace(token) == "" || strings.ContainsAny(token, "\r\n\x00") {
		return credential, "", vendorError(409, "VENDOR_NOT_CONFIGURED", "The vendor access token has not been configured correctly.")
	}
	return credential, token, nil
}

func (v *AGYService) client(vendor Vendor) *http.Client {
	transport := v.Transport
	if transport == nil {
		transport = verifiedVendorTransport
		if vendor.Code == "tk-register-0" && vendor.BaseURL == VendorOrigin {
			transport = approvedVendorTransport
		}
	}
	return &http.Client{Transport: transport, Timeout: 30 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
}

func (v *AGYService) execute(vendor Vendor, token, requestID string, input map[string]any) executionResult {
	raw, err := common.Marshal(input)
	if err != nil {
		return executionResult{status: "failed", code: "INVALID_PARAMETERS", message: "The AGY request could not be encoded."}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 32*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, vendor.BaseURL+AGYSubmitPath, bytes.NewReader(raw))
	if err != nil {
		return executionResult{status: "failed", code: "INVALID_VENDOR", message: "The AGY endpoint is invalid."}
	}
	// bytes.Reader enables GetBody. Disable it and send the request without
	// Idempotency-Key so net/http cannot retry a possibly delivered POST.
	request.GetBody = nil
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("X-Request-ID", requestID)
	response, err := v.client(vendor).Do(request)
	if err != nil {
		code, message := "UPSTREAM_UNCONFIRMED", "The AGY submission result is unconfirmed. Do not resubmit."
		var timeout interface{ Timeout() bool }
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
			code, message = "UPSTREAM_TIMEOUT", "The AGY submission timed out and its result is unconfirmed. Do not resubmit."
		}
		return executionResult{status: "unknown", code: code, message: message}
	}
	defer response.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(response.Body, 256<<10+1))
	status := response.StatusCode
	result := executionResult{status: "unknown", httpStatus: &status, responseBody: body,
		responseTruncated: len(body) > 256<<10, responseIncomplete: readErr != nil,
		code: "UPSTREAM_UNCONFIRMED", message: "The upstream did not confirm the AGY submission. Do not resubmit."}
	if readErr != nil || result.responseTruncated {
		result.code, result.message = "UPSTREAM_RESPONSE_INCOMPLETE", "The AGY response was incomplete and its result is unconfirmed. Do not resubmit."
		if status >= 200 && status < 300 {
			result.code, result.message = "UPSTREAM_ACCEPTANCE_INCOMPLETE", "The upstream returned success, but account details are incomplete. Do not resubmit."
		}
		return result
	}
	if status < 200 || status >= 300 {
		// These are the documented AGY rejection responses. Other HTTP statuses
		// do not prove that creation failed, so keep the account occupied.
		if status == http.StatusBadRequest || status == http.StatusForbidden {
			result.status, result.code = "failed", "UPSTREAM_REJECTED"
			result.message = "The vendor rejected the AGY submission. Check the account parameters and vendor permission."
		}
		return result
	}
	id, alias, valid := parseAGYAcceptance(body)
	if !valid {
		result.code = "UPSTREAM_ACCEPTANCE_INCOMPLETE"
		result.message = "The upstream returned success, but account details are incomplete. Do not resubmit."
		return result
	}
	result.status, result.code, result.message = "succeeded", "", "The vendor accepted the AGY account. Acceptance does not confirm that it is active."
	result.remoteID, result.alias = &id, &alias
	result.responseBody = nil
	return result
}

func agyRedactionValues(input map[string]any, token string) []string {
	values := []string{token}
	collectSecretStrings(input["auth_json"], &values)
	if proxy, ok := input["proxy_url"].(string); ok && proxy != "" {
		values = append(values, proxy)
		if parsed, err := url.Parse(proxy); err == nil && parsed.User != nil {
			values = append(values, parsed.User.Username())
			if password, set := parsed.User.Password(); set {
				values = append(values, password)
			}
		}
	}
	return values
}

func safeAGYAlias(alias string, secrets []string) string {
	value := redactLogText(logSecretReplacer(secrets).Replace(alias))
	if logCredentialMarker.MatchString(logRedactedCredential.ReplaceAllString(value, "")) {
		return "[REDACTED]"
	}
	if len(value) > 160 {
		return "[REDACTED]"
	}
	return value
}

func (v *AGYService) finish(record AGYSubmission, execution AGYProtocolExecution, result executionResult, input map[string]any, token string) (AGYSubmissionDetail, error) {
	secrets := agyRedactionValues(input, token)
	secretLeaves := make([]any, len(secrets))
	for i, secret := range secrets {
		secretLeaves[i] = secret
	}
	body, truncated, omitted := safeVendorErrorBody(result, map[string]any{"auth_json": secretLeaves}, token)
	if result.status == "succeeded" {
		body, truncated, omitted = "", false, ""
	}
	var encryptedBody string
	if len(result.responseBody) > 0 {
		var err error
		encryptedBody, err = v.Store.encrypt("agy-execution:"+execution.RequestID, string(result.responseBody))
		if err != nil {
			v.logResult(record, execution, result, secrets, "encrypt_diagnostic", "failed", err, nil)
			return AGYSubmissionDetail{}, persistenceFailure("encrypt_agy_diagnostic", err)
		}
	}
	resultJSON := ""
	var alias *string
	if result.status == "succeeded" {
		safeAlias := safeAGYAlias(*result.alias, secrets)
		alias = &safeAlias
		resultJSON, _ = jsonText(map[string]any{"id": *result.remoteID, "alias": safeAlias})
	}
	if result.status != "succeeded" {
		v.logResult(record, execution, result, secrets, "upstream", "unconfirmed_or_rejected", nil, nil)
	}
	now := time.Now().UTC()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err := v.persistResult(ctx, record, execution, result, secrets, func(tx *gorm.DB) error {
		updated := tx.Model(&AGYProtocolExecution{}).Where("id = ? AND status = ?", execution.ID, "running").Updates(map[string]any{
			"status": result.status, "http_status": result.httpStatus, "error_code": result.code, "message": result.message,
			"result_json": resultJSON, "error_body": body, "error_body_ciphertext": encryptedBody, "error_body_truncated": truncated,
			"error_body_incomplete": result.responseIncomplete, "error_body_omitted_reason": omitted, "finished_at": now,
		})
		if updated.Error != nil {
			return persistenceFailure("save_agy_execution", updated.Error)
		}
		if updated.RowsAffected != 1 {
			return persistenceFailure("save_agy_execution", errors.New("AGY execution is no longer running"))
		}
		status := result.status
		if status == "succeeded" {
			status = "accepted"
		}
		changes := map[string]any{"status": status, "remote_id": result.remoteID, "remote_alias": alias, "finished_at": now}
		if status == "failed" {
			changes["active_account_key"] = nil
		}
		updated = tx.Model(&AGYSubmission{}).Where("id = ? AND status = ?", record.ID, "running").Updates(changes)
		if updated.Error != nil {
			return persistenceFailure("save_agy_submission", updated.Error)
		}
		if updated.RowsAffected != 1 {
			return persistenceFailure("save_agy_submission", errors.New("AGY submission is no longer running"))
		}
		var saved AGYSubmission
		if err := tx.First(&saved, record.ID).Error; err != nil {
			return err
		}
		account, err := ensureAGYSyncedAccountTx(tx, saved)
		if err != nil {
			return err
		}
		if saved.Status == "accepted" {
			if err := v.Store.recordAGYSubmissionAuthJSONAuditTx(tx, saved, execution, account, input["auth_json"], now); err != nil {
				return persistenceFailure("save_agy_auth_json_audit", err)
			}
			proxyURL, _ := input["proxy_url"].(string)
			if err := v.Store.recordAGYSubmissionProxyURLAuditTx(tx, saved, execution, account, proxyURL, now); err != nil {
				return persistenceFailure("save_agy_proxy_url_audit", err)
			}
		}
		return enqueueAGYPostSubmissionSyncTx(tx, saved, account, now)
	})
	if err != nil {
		return AGYSubmissionDetail{}, vendorError(500, "AGY_RESULT_SAVE_FAILED", "The AGY request was sent, but its local result could not be confirmed. Do not resubmit; check submission history or contact an administrator.")
	}
	return v.Store.AGYSubmissionDetail(ctx, AGYSubmissionScope{OwnerIDs: []uint64{record.UserID}}, record.ID)
}

// Exactly one result transaction; no deadlock retry and no supplier retry.
func (v *AGYService) persistResult(ctx context.Context, record AGYSubmission, execution AGYProtocolExecution, result executionResult, secrets []string, apply func(*gorm.DB) error) error {
	tx := v.Store.DB.WithContext(ctx).Begin()
	if tx.Error != nil {
		v.logResult(record, execution, result, secrets, "begin_result_transaction", "not_started", tx.Error, nil)
		return tx.Error
	}
	finished := false
	defer func() {
		if !finished {
			_, rollbackErr := rollbackExecutionTx(tx)
			v.logResult(record, execution, result, secrets, "result_transaction_panic", "failed", nil, rollbackErr)
		}
	}()
	if err := apply(tx); err != nil {
		_, rollbackErr := rollbackExecutionTx(tx)
		finished = true
		v.logResult(record, execution, result, secrets, "save_result", "rolled_back", err, rollbackErr)
		return err
	}
	err := tx.Commit().Error
	finished = true
	if err != nil {
		_, rollbackErr := rollbackExecutionTx(tx)
		v.logResult(record, execution, result, secrets, "commit_result_transaction", "commit_unknown", err, rollbackErr)
	}
	return err
}

func (v *AGYService) logResult(record AGYSubmission, execution AGYProtocolExecution, result executionResult, secrets []string, stage, outcome string, err, rollbackErr error) {
	var staged *executionPersistenceError
	if errors.As(err, &staged) {
		stage, err = staged.stage, staged.cause
	}
	event := map[string]any{"provider": "agy", "submission_id": record.ID, "execution_id": execution.ID, "request_id": execution.RequestID,
		"vendor_id": record.VendorID, "stage": stage, "outcome": outcome, "upstream_status": result.status,
		"upstream_http_status": result.httpStatus, "error_code": result.code, "error": classifyPersistenceError(err)}
	if result.remoteID != nil {
		event["upstream_account_id"] = *result.remoteID
	}
	if result.alias != nil {
		event["upstream_alias"] = AGYDisplayText(safeAGYAlias(*result.alias, secrets))
	}
	if rollbackErr != nil {
		event["rollback_error"] = classifyPersistenceError(rollbackErr)
	}
	// Do not include err.Error(), SQL, proxy URLs, Auth JSON or raw responses.
	raw, _ := json.Marshal(event)
	logger := v.ErrorLogger
	if logger == nil {
		logger = log.Default()
	}
	logger.Printf("TK_REGISTER_AGY_RESULT %s", raw)
}
