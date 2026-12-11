package core

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// AGYSubmissionAuditBackfillResult contains counts only, never credentials or
// ciphertext. Missing counts describe the validated plan; inserted counts are
// set only after the complete transaction commits.
type AGYSubmissionAuditBackfillResult struct {
	DryRun              bool `json:"dry_run"`
	AcceptedSubmissions int  `json:"accepted_submissions"`
	AuthJSONExisting    int  `json:"auth_json_existing"`
	ProxyURLExisting    int  `json:"proxy_url_existing"`
	AuthJSONMissing     int  `json:"auth_json_missing"`
	ProxyURLMissing     int  `json:"proxy_url_missing"`
	AuthJSONInserted    int  `json:"auth_json_inserted"`
	ProxyURLInserted    int  `json:"proxy_url_inserted"`
}

type agyAuditBackfillPlan struct {
	auth  []AGYAccountAuthJSONAudit
	proxy []AGYAccountProxyURLAudit
	count AGYSubmissionAuditBackfillResult
}

func agyAuditBackfillError(id uint64, reason string) error {
	return fmt.Errorf("AGY audit backfill: submission %d: %s", id, reason)
}

// BackfillAGYSubmissionAudits reads only local durable submission results. It
// never reconciles accounts, schedules jobs, migrates schema, or contacts a
// supplier. Every target is checked before any insertion, within one transaction
// for apply. Missing audit tables are allowed only during the read-only preview.
func (s *Store) BackfillAGYSubmissionAudits(ctx context.Context, dryRun bool) (AGYSubmissionAuditBackfillResult, error) {
	if dryRun {
		plan, err := s.prepareAGYAuditBackfill(s.DB.WithContext(ctx), false)
		if err != nil {
			return AGYSubmissionAuditBackfillResult{}, err
		}
		plan.count.DryRun = true
		return plan.count, nil
	}
	var result AGYSubmissionAuditBackfillResult
	var safeErr error
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		plan, err := s.prepareAGYAuditBackfill(tx, true)
		if err != nil {
			safeErr = err
			return err
		}
		for i := range plan.auth {
			if err := tx.Create(&plan.auth[i]).Error; err != nil {
				safeErr = agyAuditBackfillError(plan.auth[i].SubmissionID, "could not insert Auth JSON audit; transaction rolled back")
				return safeErr
			}
		}
		for i := range plan.proxy {
			if err := tx.Create(&plan.proxy[i]).Error; err != nil {
				safeErr = agyAuditBackfillError(plan.proxy[i].SubmissionID, "could not insert proxy audit; transaction rolled back")
				return safeErr
			}
		}
		result = plan.count
		return nil
	})
	if err != nil {
		if safeErr != nil {
			return AGYSubmissionAuditBackfillResult{}, safeErr
		}
		return AGYSubmissionAuditBackfillResult{}, agyAuditBackfillError(0, "transaction outcome could not be confirmed; run a read-only preview before retrying")
	}
	result.AuthJSONInserted, result.ProxyURLInserted = result.AuthJSONMissing, result.ProxyURLMissing
	return result, nil
}

func agyBackfillLock(tx *gorm.DB, lock bool) *gorm.DB {
	if lock {
		return tx.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	return tx
}

func (s *Store) prepareAGYAuditBackfill(tx *gorm.DB, lock bool) (agyAuditBackfillPlan, error) {
	var plan agyAuditBackfillPlan
	authTable := tx.Migrator().HasTable(&AGYAccountAuthJSONAudit{})
	proxyTable := tx.Migrator().HasTable(&AGYAccountProxyURLAudit{})
	if lock && (!authTable || !proxyTable) {
		return plan, agyAuditBackfillError(0, "audit schema is missing; apply requires both audit tables")
	}
	var submissions []AGYSubmission
	if err := tx.Where("status = ?", "accepted").Order("id").Find(&submissions).Error; err != nil {
		return plan, agyAuditBackfillError(0, "could not read accepted submissions")
	}
	if len(submissions) == 0 {
		return plan, nil
	}
	ids, keys := make([]uint64, 0, len(submissions)), make([]string, 0, len(submissions))
	for _, sub := range submissions {
		ids = append(ids, sub.ID)
		keys = append(keys, accountDigest(idString(sub.UserID), idString(sub.VendorID), NormalizeEmail(sub.Account)))
	}
	// Lock all executions before any submission/account, following finish's order
	// without holding one account while waiting for another execution in its group.
	var executions []AGYProtocolExecution
	if err := agyBackfillLock(tx, lock).Where("submission_id IN ?", ids).Order("id").Find(&executions).Error; err != nil {
		return plan, agyAuditBackfillError(0, "could not read submission executions")
	}
	if lock {
		if err := agyBackfillLock(tx, true).Where("id IN ?", ids).Order("id").Find(&submissions).Error; err != nil {
			return plan, agyAuditBackfillError(0, "could not lock accepted submissions")
		}
	}
	var accounts []AGYSyncedAccount
	if err := agyBackfillLock(tx, lock).Where("account_key IN ?", keys).Order("id").Find(&accounts).Error; err != nil {
		return plan, agyAuditBackfillError(0, "could not read account mappings")
	}
	for _, sub := range submissions {
		var matchingExecutions []AGYProtocolExecution
		for _, execution := range executions {
			if execution.SubmissionID == sub.ID {
				matchingExecutions = append(matchingExecutions, execution)
			}
		}
		if len(matchingExecutions) != 1 {
			return plan, agyAuditBackfillError(sub.ID, "expected exactly one successful execution")
		}
		execution := matchingExecutions[0]
		if sub.Status != "accepted" || execution.Status != "succeeded" || execution.Operation != "push" || execution.HTTPStatus == nil || *execution.HTTPStatus < 200 || *execution.HTTPStatus >= 300 || execution.RequestID == "" || sub.RemoteID == nil || !validSupplierRecordID(*sub.RemoteID) || !strings.HasPrefix(sub.Plan, "agy/") || sub.UserID == 0 || sub.VendorID == 0 || !enumValue(sub.Source, "web", "api") || !enumValue(sub.CredentialSource, "json", "oauth", "refresh_token") || (sub.Source == "api") != (sub.APITokenID != nil) {
			return plan, agyAuditBackfillError(sub.ID, "submission/execution metadata is inconsistent")
		}
		if sub.FinishedAt == nil || execution.FinishedAt == nil || sub.FinishedAt.IsZero() || !sub.FinishedAt.Equal(*execution.FinishedAt) {
			return plan, agyAuditBackfillError(sub.ID, "original completion time is missing or inconsistent")
		}
		remoteID, _, valid := parseAGYAcceptance([]byte(execution.ResultJSON))
		if !valid || remoteID != *sub.RemoteID {
			return plan, agyAuditBackfillError(sub.ID, "successful execution does not match the Return ID")
		}
		key := accountDigest(idString(sub.UserID), idString(sub.VendorID), NormalizeEmail(sub.Account))
		var matchingAccounts []AGYSyncedAccount
		for _, account := range accounts {
			if account.AccountKey == key {
				matchingAccounts = append(matchingAccounts, account)
			}
		}
		if len(matchingAccounts) != 1 || matchingAccounts[0].UserID != sub.UserID || matchingAccounts[0].VendorID != sub.VendorID || NormalizeEmail(matchingAccounts[0].Account) != NormalizeEmail(sub.Account) {
			return plan, agyAuditBackfillError(sub.ID, "account ownership mapping is missing or inconsistent")
		}
		account := matchingAccounts[0]
		if err := s.prepareAGYSubmissionAuditBackfill(tx, lock, authTable, proxyTable, sub, execution, account, &plan); err != nil {
			return plan, err
		}
		plan.count.AcceptedSubmissions++
	}
	return plan, nil
}

func agyBackfillObject(raw string) (map[string]any, error) {
	var value map[string]any
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil || value == nil || decoder.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("invalid JSON object")
	}
	return value, nil
}

func (s *Store) prepareAGYSubmissionAuditBackfill(tx *gorm.DB, lock, authTable, proxyTable bool, sub AGYSubmission, execution AGYProtocolExecution, account AGYSyncedAccount, plan *agyAuditBackfillPlan) error {
	fail := func(reason string) error { return agyAuditBackfillError(sub.ID, reason) }
	plain, err := s.decrypt(agySubmissionSecretKey(sub.UserID, sub.ClientRequestKey), sub.SecretParametersCiphertext)
	if err != nil {
		return fail("original credentials could not be decrypted")
	}
	secrets, err := agyBackfillObject(plain)
	if err != nil {
		return fail("original credentials are not a valid JSON object")
	}
	authJSON, err := ValidateAGYAuthJSON(secrets["auth_json"])
	if err != nil || NormalizeEmail(fmt.Sprint(authJSON["id_token_email"])) != NormalizeEmail(sub.Account) {
		return fail("original Auth JSON is invalid or belongs to a different account")
	}
	proxyURL := ""
	if value, exists := secrets["proxy_url"]; exists {
		var valid bool
		proxyURL, valid = value.(string)
		if !valid {
			return fail("original proxy URL is not a string")
		}
	}
	if len(proxyURL) > 4096 || (proxyURL != "" && !validAGYProxyURL(proxyURL)) {
		return fail("original proxy URL is invalid")
	}
	var authRows []AGYAccountAuthJSONAudit
	var proxyRows []AGYAccountProxyURLAudit
	selector := "execution_id = ? OR request_id = ? OR (submission_id = ? AND operation = ?)"
	if authTable {
		if err := agyBackfillLock(tx, lock).Where("execution_id = ? OR request_id = ? OR (submission_id = ? AND operation = ?)", execution.ID, execution.RequestID, sub.ID, "submit").Order("id").Find(&authRows).Error; err != nil {
			return fail("could not read existing Auth JSON audits")
		}
	}
	if proxyTable {
		if err := agyBackfillLock(tx, lock).Where(selector, execution.ID, execution.RequestID, sub.ID, "submit").Order("id").Find(&proxyRows).Error; err != nil {
			return fail("could not read existing proxy audits")
		}
	}
	if len(authRows) > 1 || len(proxyRows) > 1 {
		return fail("multiple conflicting audit records exist")
	}
	identity := ""
	bindIdentity := func(candidate string) bool {
		decoded, err := hex.DecodeString(candidate)
		if err != nil || len(decoded) != 32 || (identity != "" && identity != candidate) {
			return false
		}
		identity = candidate
		return true
	}
	if account.CurrentSubmissionID != nil && *account.CurrentSubmissionID == sub.ID {
		if account.RemoteID == nil || *account.RemoteID != *sub.RemoteID || !bindIdentity(account.IdentityKey) {
			return fail("current account binding does not match the submission")
		}
	}
	var jobs []AGYAccountPostSubmitSyncJob
	// Jobs can be claimed concurrently; their attribution/identity is immutable.
	if err := tx.Where("submission_id = ? AND source = ?", sub.ID, "submit").Find(&jobs).Error; err != nil {
		return fail("could not read historical account identity")
	}
	for _, job := range jobs {
		if job.AccountID != account.ID || job.UserID != sub.UserID || job.SubmissionTriggerID == nil || *job.SubmissionTriggerID != sub.ID || !bindIdentity(job.IdentityKey) {
			return fail("historical synchronization identity is inconsistent")
		}
	}
	for _, audit := range authRows {
		if !bindIdentity(audit.IdentityKey) {
			return fail("existing Auth JSON audit identity is inconsistent")
		}
	}
	for _, audit := range proxyRows {
		if !bindIdentity(audit.IdentityKey) {
			return fail("existing proxy audit identity is inconsistent")
		}
	}
	if identity == "" {
		return fail("historical account identity cannot be established safely")
	}
	at := execution.FinishedAt.UTC()
	expectedAuth := AGYAccountAuthJSONAudit{AccountID: account.ID, SubmissionID: sub.ID, ExecutionID: &execution.ID, OwnerID: sub.UserID, ActorID: sub.UserID, VendorID: sub.VendorID, IdentityKey: identity, RequestID: execution.RequestID, Source: sub.Source, CredentialSource: sub.CredentialSource, APITokenID: sub.APITokenID, Operation: "submit", Status: "accepted", RemoteID: *sub.RemoteID, CreatedAt: at, FinishedAt: agyAuditTime(at)}
	expectedProxy := AGYAccountProxyURLAudit{AccountID: account.ID, SubmissionID: sub.ID, ExecutionID: &execution.ID, OwnerID: sub.UserID, ActorID: sub.UserID, VendorID: sub.VendorID, IdentityKey: identity, RequestID: execution.RequestID, Source: sub.Source, CredentialSource: sub.CredentialSource, APITokenID: sub.APITokenID, Operation: "submit", Status: "accepted", RemoteID: *sub.RemoteID, CreatedAt: at, FinishedAt: agyAuditTime(at)}
	if len(authRows) == 1 {
		audit := authRows[0]
		audit.ID, audit.AuthJSONCiphertext = 0, ""
		audit.CreatedAt = audit.CreatedAt.UTC()
		if audit.FinishedAt != nil {
			audit.FinishedAt = agyAuditTime(audit.FinishedAt.UTC())
		}
		if !reflect.DeepEqual(audit, expectedAuth) {
			return fail("existing Auth JSON audit attribution is inconsistent")
		}
		raw, err := s.decrypt(agyAuthJSONAuditEncryptionKey(authRows[0]), authRows[0].AuthJSONCiphertext)
		saved, parseErr := agyBackfillObject(raw)
		if err != nil || parseErr != nil || !reflect.DeepEqual(saved, authJSON) {
			return fail("existing Auth JSON audit content does not match the original submission")
		}
		plan.count.AuthJSONExisting++
	} else {
		raw, err := jsonText(authJSON)
		if err != nil {
			return fail("original Auth JSON could not be encoded")
		}
		expectedAuth.AuthJSONCiphertext, err = s.encrypt(agyAuthJSONAuditEncryptionKey(expectedAuth), raw)
		if err != nil {
			return fail("Auth JSON audit could not be encrypted")
		}
		plan.auth = append(plan.auth, expectedAuth)
		plan.count.AuthJSONMissing++
	}
	proxyObject := map[string]any{"proxy_url": proxyURL}
	if len(proxyRows) == 1 {
		audit := proxyRows[0]
		audit.ID, audit.ProxyURLCiphertext = 0, ""
		audit.CreatedAt = audit.CreatedAt.UTC()
		if audit.FinishedAt != nil {
			audit.FinishedAt = agyAuditTime(audit.FinishedAt.UTC())
		}
		if !reflect.DeepEqual(audit, expectedProxy) {
			return fail("existing proxy audit attribution is inconsistent")
		}
		raw, err := s.decrypt(agyProxyURLAuditEncryptionKey(proxyRows[0]), proxyRows[0].ProxyURLCiphertext)
		saved, parseErr := agyBackfillObject(raw)
		if err != nil || parseErr != nil || !reflect.DeepEqual(saved, proxyObject) {
			return fail("existing proxy audit content does not match the original submission")
		}
		plan.count.ProxyURLExisting++
	} else {
		raw, err := jsonText(proxyObject)
		if err != nil {
			return fail("proxy audit could not be encoded")
		}
		expectedProxy.ProxyURLCiphertext, err = s.encrypt(agyProxyURLAuditEncryptionKey(expectedProxy), raw)
		if err != nil {
			return fail("proxy audit could not be encrypted")
		}
		plan.proxy = append(plan.proxy, expectedProxy)
		plan.count.ProxyURLMissing++
	}
	return nil
}
