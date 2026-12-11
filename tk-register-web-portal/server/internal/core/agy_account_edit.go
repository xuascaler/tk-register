package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// AGYAccountEditAudit retains complete non-secret before/after metadata. Secret
// replacements live only in the independently encrypted credential audit rows.
// Account identity and submission records are never rewritten by an edit.
type AGYAccountEditAudit struct {
	ID               uint64  `gorm:"primaryKey;index:idx_agy_edit_history,priority:3"`
	AccountID        uint64  `gorm:"not null;index:idx_agy_edit_history,priority:1"`
	SubmissionID     uint64  `gorm:"not null;index"`
	OwnerID          uint64  `gorm:"not null;index"`
	ActorID          uint64  `gorm:"not null;index"`
	VendorID         uint64  `gorm:"not null;index"`
	IdentityKey      string  `gorm:"size:64;not null;index:idx_agy_edit_history,priority:2"`
	RemoteID         string  `gorm:"size:32;not null"`
	RequestID        string  `gorm:"size:64;not null;uniqueIndex:idx_agy_edit_request"`
	Source           string  `gorm:"size:16;not null"`
	Revision         string  `gorm:"size:64;not null"`
	BeforeJSON       string  `gorm:"type:text;not null"`
	AfterJSON        string  `gorm:"type:text;not null"`
	AfterPlan        string  `gorm:"size:64;not null"`
	APITokenID       *uint64 `gorm:"index"`
	APITokenRevision *uint64
	AuthJSONAuditID  *uint64
	ProxyURLAuditID  *uint64
	Status           string `gorm:"size:24;not null;index"`
	ErrorCode        string `gorm:"size:80;not null;default:''"`
	CreatedAt        time.Time
	FinishedAt       *time.Time
}

func (AGYAccountEditAudit) TableName() string { return "agy_account_edit_audits" }

type AGYAccountEditValues struct {
	Plan             string `json:"plan"`
	RegisterLocation string `json:"register_location"`
	RegisterTime     string `json:"register_time"`
	PlanStartTime    string `json:"plan_start_time"`
	PlanEndTime      string `json:"plan_end_time"`
	Remark           string `json:"remark"`
}

type AGYAccountEditForm struct {
	AGYAccountEditValues
	Account             string `json:"account"`
	Revision            string `json:"revision"`
	CredentialsEditable bool   `json:"credentials_editable"`
	CredentialsReason   string `json:"credentials_reason"`
	HasAuthJSON         bool   `json:"has_auth_json"`
	HasProxy            bool   `json:"has_proxy"`
	ProxyURLMasked      string `json:"proxy_url_masked"`
}

// Omitted secret fields mean keep; an explicitly empty ProxyURL means direct.
// Account email and registration location are deliberately absent from input.
type AGYAccountEditInput struct {
	Revision      string          `json:"revision"`
	Plan          string          `json:"plan"`
	RegisterTime  *string         `json:"register_time,omitempty"`
	PlanStartTime string          `json:"plan_start_time"`
	PlanEndTime   string          `json:"plan_end_time"`
	Remark        string          `json:"remark"`
	AuthJSON      json.RawMessage `json:"auth_json,omitempty"`
	ProxyURL      *string         `json:"proxy_url,omitempty"`
}

// Pointer metadata preserves omission independently from explicit clearing.
// Only the API merge uses confirmed edits ahead of an outstanding observation;
// the browser form and account projection continue to show observed plans.
type AGYAccountEditPatch struct {
	Plan          *string
	RegisterTime  *string
	PlanStartTime *string
	PlanEndTime   *string
	Remark        *string
	AuthJSON      json.RawMessage
	ProxyURL      *string
}

type AGYAccountEditOperation struct {
	Audit    AGYAccountEditAudit
	Values   AGYAccountEditValues
	AuthJSON json.RawMessage `json:"-"`
	ProxyURL *string         `json:"-"`
}

func agyEditScope(tx *gorm.DB, target AGYSyncedAccount) *gorm.DB {
	return tx.Where("account_id = ? AND identity_key = ? AND submission_id = ? AND owner_id = ? AND vendor_id = ? AND remote_id = ?",
		target.ID, target.IdentityKey, *target.CurrentSubmissionID, target.UserID, target.VendorID, *target.RemoteID)
}

func checkAGYUnresolvedEdit(tx *gorm.DB, target AGYSyncedAccount) error {
	var unresolved AGYAccountEditAudit
	err := agyEditScope(tx, target).Where("status IN ?", []string{"pending", "unknown"}).Order("id DESC").First(&unresolved).Error
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if unresolved.Status == "pending" && unresolved.CreatedAt.After(time.Now().UTC().Add(-2*time.Minute)) {
		return vendorError(409, "ACCOUNT_EDIT_RUNNING", "An account edit is already running. Please wait.")
	}
	return vendorError(409, "ACCOUNT_EDIT_UNCONFIRMED", "A previous account edit has an unconfirmed result. Check its upstream result before trying again.")
}

func agyEditCredentialsAllowed(target AGYSyncedAccount) bool {
	if target.PlatformAccountID == nil || *target.PlatformAccountID == "" || *target.PlatformAccountID == "0" {
		return true
	}
	return target.SnapshotStatus != nil && enumValue(*target.SnapshotStatus, "ban", "banned", "offline", "login_failed")
}

func maskedAGYEditProxy(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "[REDACTED]"
	}
	if u.User != nil {
		u.User = url.UserPassword("••••", "••••")
	}
	// Literal bullets make the masking explicit and cannot become credentials.
	return strings.ReplaceAll(u.String(), "%E2%80%A2", "•")
}

// agyEditLocalDataTx reads only durable local history. An invalid latest success
// fails closed; it never falls back to stale credentials from an older attempt.
func (s *Store) agyEditLocalDataTx(tx *gorm.DB, target AGYSyncedAccount, apiMerge ...bool) (AGYAccountEditForm, error) {
	var form AGYAccountEditForm
	if !sameAGYCredentialTarget(target, target) {
		return form, ErrAccountIdentityChanged
	}
	var submission AGYSubmission
	if err := tx.First(&submission, *target.CurrentSubmissionID).Error; err != nil {
		return form, err
	}
	if err := checkAGYCredentialSubmission(tx, target); err != nil {
		return form, err
	}
	if err := checkAGYAuthJSONOwnership(tx, target); err != nil {
		return form, err
	}
	if err := json.Unmarshal([]byte(submission.ParametersJSON), &form.AGYAccountEditValues); err != nil {
		return form, errors.New("invalid saved AGY account metadata")
	}
	form.Plan = submission.Plan
	var edit AGYAccountEditAudit
	err := agyEditScope(tx, target).Where("status = ? AND finished_at IS NOT NULL", "updated").Order("finished_at DESC, id DESC").First(&edit).Error
	if err != nil && !errors.Is(err, ErrNotFound) {
		return form, err
	}
	if err == nil {
		if json.Unmarshal([]byte(edit.AfterJSON), &form.AGYAccountEditValues) != nil {
			return form, errors.New("invalid saved AGY account edit")
		}
	}
	plan, err := currentAGYAccountPlan(tx, target)
	if err != nil {
		return form, err
	}
	form.Plan = plan
	if len(apiMerge) > 0 && apiMerge[0] && edit.ID != 0 {
		var snapshot AGYAccountSnapshot
		err := tx.Where("account_id = ? AND identity_key = ? AND plan IS NOT NULL AND plan <> ?", target.ID, target.IdentityKey, "").Order("collected_at DESC, id DESC").First(&snapshot).Error
		if err != nil && !errors.Is(err, ErrNotFound) {
			return form, err
		}
		if errors.Is(err, ErrNotFound) || snapshot.Plan == nil || !validAGYObservedPlan(*snapshot.Plan) || !edit.FinishedAt.Before(snapshot.CollectedAt) {
			form.Plan = edit.AfterPlan
		}
	}
	if !enumValue(form.RegisterLocation, AGYRegistrationLocations()...) {
		return form, errors.New("saved AGY registration location is invalid")
	}
	form.Account = target.Account
	form.CredentialsEditable = agyEditCredentialsAllowed(target)
	if !form.CredentialsEditable {
		form.CredentialsReason = "ACCOUNT_CREDENTIALS_NOT_EDITABLE"
	}

	// The encrypted submission is a fallback only when there is no successful
	// audit for the current lifetime. It is loaded lazily, once for both secrets.
	var original map[string]any
	loadOriginal := func() error {
		if original != nil {
			return nil
		}
		plain, err := s.decrypt(agySubmissionSecretKey(submission.UserID, submission.ClientRequestKey), submission.SecretParametersCiphertext)
		if err != nil {
			return errors.New("saved AGY credentials could not be read")
		}
		original, err = agyBackfillObject(plain)
		if err != nil {
			return errors.New("saved AGY credentials could not be read")
		}
		return nil
	}
	var auth AGYAccountAuthJSONAudit
	err = agyEditScope(tx, target).Where("status IN ? AND finished_at IS NOT NULL", []string{"accepted", "updated"}).Order("finished_at DESC, id DESC").First(&auth).Error
	authRevision := submission.SecretParametersCiphertext
	if err != nil && !errors.Is(err, ErrNotFound) {
		return form, err
	}
	if err == nil {
		plain, decryptErr := s.decrypt(agyAuthJSONAuditEncryptionKey(auth), auth.AuthJSONCiphertext)
		if decryptErr != nil {
			return form, errors.New("saved AGY credentials could not be read")
		}
		if _, err := ValidateAGYAccountAuthJSON(plain, target.Account); err != nil {
			return form, errors.New("saved AGY credentials are invalid")
		}
		authRevision = auth.AuthJSONCiphertext
	} else {
		if err := loadOriginal(); err != nil {
			return form, err
		}
		if _, err := ValidateAGYAccountAuthJSON(original["auth_json"], target.Account); err != nil {
			return form, errors.New("saved AGY credentials are invalid")
		}
	}
	form.HasAuthJSON = true
	var proxy AGYAccountProxyURLAudit
	err = agyEditScope(tx, target).Where("status IN ? AND finished_at IS NOT NULL", []string{"accepted", "updated"}).Order("finished_at DESC, id DESC").First(&proxy).Error
	proxyRevision := submission.SecretParametersCiphertext
	proxyURL := ""
	if err != nil && !errors.Is(err, ErrNotFound) {
		return form, err
	}
	if err == nil {
		plain, decryptErr := s.decrypt(agyProxyURLAuditEncryptionKey(proxy), proxy.ProxyURLCiphertext)
		var decoded map[string]string
		if decryptErr != nil || json.Unmarshal([]byte(plain), &decoded) != nil || len(decoded) != 1 {
			return form, errors.New("saved AGY proxy could not be read")
		}
		var exists bool
		proxyURL, exists = decoded["proxy_url"]
		if !exists {
			return form, errors.New("saved AGY proxy is invalid")
		}
		proxyRevision = proxy.ProxyURLCiphertext
	} else {
		if err := loadOriginal(); err != nil {
			return form, err
		}
		if value, exists := original["proxy_url"]; exists {
			var valid bool
			proxyURL, valid = value.(string)
			if !valid {
				return form, errors.New("saved AGY proxy is invalid")
			}
		}
	}
	if len(proxyURL) > 4096 || proxyURL != "" && !validAGYProxyURL(proxyURL) {
		return form, errors.New("saved AGY proxy is invalid")
	}
	form.HasProxy, form.ProxyURLMasked = proxyURL != "", maskedAGYEditProxy(proxyURL)
	metadata, err := jsonText(form.AGYAccountEditValues)
	if err != nil {
		return form, err
	}
	status, platformID := "", ""
	if target.SnapshotStatus != nil {
		status = *target.SnapshotStatus
	}
	if target.PlatformAccountID != nil {
		platformID = *target.PlatformAccountID
	}
	form.Revision = accountDigest("agy-account-edit", idString(target.ID), target.IdentityKey, idString(*target.CurrentSubmissionID), *target.RemoteID, metadata, idString(edit.ID), authRevision, proxyRevision, status, platformID)
	return form, nil
}

// AGYAccountEditForm does not contact upstream and never exposes Auth JSON or
// proxy credentials, including through its revision or error messages.
func (s *Store) AGYAccountEditForm(ctx context.Context, target AGYSyncedAccount) (AGYAccountEditForm, error) {
	var result AGYAccountEditForm
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current AGYSyncedAccount
		if err := tx.First(&current, target.ID).Error; err != nil {
			return err
		}
		if !sameAGYCredentialTarget(current, target) {
			return ErrAccountIdentityChanged
		}
		if err := checkAGYUnresolvedEdit(tx, current); err != nil {
			return err
		}
		var err error
		result, err = s.agyEditLocalDataTx(tx, current)
		return err
	})
	return result, err
}

func validateAGYEditInput(input AGYAccountEditInput, current AGYAccountEditForm) (AGYAccountEditValues, json.RawMessage, *string, error) {
	invalid := func(message string) (AGYAccountEditValues, json.RawMessage, *string, error) {
		return AGYAccountEditValues{}, nil, nil, vendorError(400, "INVALID_PARAMETERS", message)
	}
	if !enumValue(input.Plan, AGYPlans()...) && (input.Plan != current.Plan || !validAGYObservedPlan(input.Plan)) {
		return invalid("Choose a supported AGY plan.")
	}
	if !validDate(input.PlanStartTime) || !validDate(input.PlanEndTime) || input.PlanEndTime <= input.PlanStartTime {
		return invalid("Plan end date must be after the start date. Use YYYY-MM-DD.")
	}
	registered := current.RegisterTime
	if input.RegisterTime != nil {
		if registered != "" && *input.RegisterTime != registered {
			return invalid("An existing registration date cannot be changed.")
		}
		registered = *input.RegisterTime
	}
	if registered == "" {
		return AGYAccountEditValues{}, nil, nil, vendorError(400, "REGISTRATION_DATE_REQUIRED", "This AGY account has no registration date. Provide register_time before saving.")
	}
	if !validDate(registered) {
		return invalid("Use YYYY-MM-DD for the registration date.")
	}
	if registered > input.PlanStartTime {
		return invalid("Registration date must be on or before the plan start date.")
	}
	if !utf8.ValidString(input.Remark) || utf8.RuneCountInString(input.Remark) > 2000 || strings.ContainsRune(input.Remark, 0) {
		return invalid("The remark must be at most 2000 characters.")
	}
	values := AGYAccountEditValues{Plan: input.Plan, RegisterLocation: current.RegisterLocation, RegisterTime: registered, PlanStartTime: input.PlanStartTime, PlanEndTime: input.PlanEndTime, Remark: input.Remark}
	var auth json.RawMessage
	if len(input.AuthJSON) > 0 && strings.TrimSpace(string(input.AuthJSON)) != "" {
		var raw any = string(input.AuthJSON)
		if input.AuthJSON[0] == '"' {
			var document string
			if json.Unmarshal(input.AuthJSON, &document) != nil {
				return invalid("Use a valid Auth JSON document.")
			}
			if strings.TrimSpace(document) == "" {
				raw = nil
			} else {
				raw = document
			}
		}
		if raw != nil {
			normalized, err := ValidateAGYAccountAuthJSON(raw, current.Account)
			if err != nil {
				return values, nil, nil, err
			}
			encoded, err := jsonText(normalized)
			if err != nil {
				return values, nil, nil, err
			}
			auth = json.RawMessage(encoded)
		}
	}
	proxy := input.ProxyURL
	if proxy != nil && (len(*proxy) > 4096 || (*proxy != "" && (!validAGYProxyURL(*proxy) || strings.Contains(*proxy, "••") || strings.Contains(*proxy, "****")))) {
		return invalid("Use a complete valid proxy URL, or an empty string for direct connections.")
	}
	if (len(auth) > 0 || proxy != nil) && !current.CredentialsEditable {
		return values, nil, nil, vendorError(409, "ACCOUNT_CREDENTIALS_NOT_EDITABLE", "The account's current status does not allow credential or proxy changes.")
	}
	if values == current.AGYAccountEditValues && len(auth) == 0 && proxy == nil {
		return values, nil, nil, vendorError(400, "ACCOUNT_EDIT_NO_CHANGES", "There are no changes to save.")
	}
	return values, auth, proxy, nil
}

func (s *Store) BeginAGYAccountEdit(ctx context.Context, target AGYSyncedAccount, actor uint64, requestID string, input AGYAccountEditInput) (AGYAccountEditOperation, error) {
	return s.beginAGYAccountEdit(ctx, target, actor, requestID, input, nil, nil, nil)
}

func (s *Store) BeginAGYAccountEditAPI(ctx context.Context, target AGYSyncedAccount, actor, tokenID, tokenRevision uint64, requestID string, patch AGYAccountEditPatch) (AGYAccountEditOperation, error) {
	if tokenID == 0 || tokenRevision == 0 || actor != target.UserID {
		return AGYAccountEditOperation{}, ErrInvalidAPIToken
	}
	if patch.Plan == nil && patch.RegisterTime == nil && patch.PlanStartTime == nil && patch.PlanEndTime == nil && patch.Remark == nil && patch.AuthJSON == nil && patch.ProxyURL == nil {
		return AGYAccountEditOperation{}, vendorError(400, "INVALID_REQUEST", "Provide at least one editable field.")
	}
	if patch.AuthJSON != nil {
		if _, err := ValidateAGYAccountAuthJSON(string(patch.AuthJSON), target.Account); err != nil {
			return AGYAccountEditOperation{}, err
		}
	}
	return s.beginAGYAccountEdit(ctx, target, actor, requestID, AGYAccountEditInput{}, &patch, &tokenID, &tokenRevision)
}

func checkAGYAccountEditActor(tx *gorm.DB, audit AGYAccountEditAudit) error {
	if audit.Source == "web" {
		return checkAGYAuthJSONToken(tx, AGYAccountAuthJSONAudit{Source: "web", ActorID: audit.ActorID, OwnerID: audit.OwnerID})
	}
	if audit.Source != "api" || audit.APITokenID == nil || audit.APITokenRevision == nil || audit.ActorID != audit.OwnerID {
		return ErrInvalidAPIToken
	}
	var actor User
	if err := tx.First(&actor, audit.ActorID).Error; err != nil {
		return err
	}
	if actor.Status != "active" {
		return ErrInvalidAPIToken
	}
	var token UserAPIToken
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND user_id = ? AND revision = ?", *audit.APITokenID, audit.ActorID, *audit.APITokenRevision).First(&token).Error; err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrInvalidAPIToken
		}
		return err
	}
	if token.RevokedAt != nil || token.ExpiresAt != nil && !token.ExpiresAt.After(time.Now().UTC()) {
		return ErrInvalidAPIToken
	}
	if !apiTokenHasScope(token.Scope, AGYAccountEditScope) {
		return ErrAPITokenScope
	}
	return nil
}

func (s *Store) beginAGYAccountEdit(ctx context.Context, target AGYSyncedAccount, actor uint64, requestID string, input AGYAccountEditInput, patch *AGYAccountEditPatch, tokenID, tokenRevision *uint64) (AGYAccountEditOperation, error) {
	var operation AGYAccountEditOperation
	if actor == 0 || requestID == "" || len(requestID) > 64 || patch == nil && len(input.Revision) != 64 {
		return operation, vendorError(400, "INVALID_REQUEST", "Reload the account and provide a valid revision.")
	}
	source := "web"
	if patch != nil {
		source = "api"
	}
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current AGYSyncedAccount
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, target.ID).Error; err != nil {
			return err
		}
		if !sameAGYCredentialTarget(current, target) {
			return ErrAccountIdentityChanged
		}
		if err := checkAGYUnresolvedEdit(tx, current); err != nil {
			return err
		}
		form, err := s.agyEditLocalDataTx(tx, current, patch != nil)
		if err != nil {
			return err
		}
		if patch != nil {
			input = AGYAccountEditInput{Revision: form.Revision, Plan: form.Plan, PlanStartTime: form.PlanStartTime, PlanEndTime: form.PlanEndTime, Remark: form.Remark, AuthJSON: patch.AuthJSON, ProxyURL: patch.ProxyURL}
			if patch.Plan != nil {
				input.Plan = *patch.Plan
			}
			input.RegisterTime = patch.RegisterTime
			if patch.PlanStartTime != nil {
				input.PlanStartTime = *patch.PlanStartTime
			}
			if patch.PlanEndTime != nil {
				input.PlanEndTime = *patch.PlanEndTime
			}
			if patch.Remark != nil {
				input.Remark = *patch.Remark
			}
		}
		if input.Revision != form.Revision {
			return vendorError(409, "ACCOUNT_CHANGED", "Account details changed. Reload the editor before saving.")
		}
		values, auth, proxy, err := validateAGYEditInput(input, form)
		if err != nil {
			return err
		}
		before := form.AGYAccountEditValues
		if patch == nil {
			// The UI intentionally displays the last observation. Leaving that
			// selector untouched must not undo a confirmed edit awaiting sync.
			effective, err := s.agyEditLocalDataTx(tx, current, true)
			if err != nil {
				return err
			}
			before = effective.AGYAccountEditValues
			if input.Plan == form.Plan {
				values.Plan = effective.Plan
			}
		}
		at := time.Now().UTC()
		audit := AGYAccountEditAudit{AccountID: current.ID, SubmissionID: *current.CurrentSubmissionID, OwnerID: current.UserID, ActorID: actor, VendorID: current.VendorID, IdentityKey: current.IdentityKey, RemoteID: *current.RemoteID, RequestID: requestID, Source: source, APITokenID: tokenID, APITokenRevision: tokenRevision, Revision: form.Revision, AfterPlan: values.Plan, Status: "pending", CreatedAt: at}
		if err := checkAGYAccountEditActor(tx, audit); err != nil {
			return err
		}
		audit.BeforeJSON, err = jsonText(before)
		if err != nil {
			return err
		}
		audit.AfterJSON, err = jsonText(values)
		if err != nil {
			return err
		}
		if len(auth) > 0 {
			child := AGYAccountAuthJSONAudit{AccountID: current.ID, SubmissionID: *current.CurrentSubmissionID, OwnerID: current.UserID, ActorID: actor, VendorID: current.VendorID, IdentityKey: current.IdentityKey, RequestID: requestID, Source: source, APITokenID: tokenID, APITokenRevision: tokenRevision, CredentialSource: "json", Operation: "update", Status: "pending", RemoteID: *current.RemoteID, CreatedAt: at}
			child.AuthJSONCiphertext, err = s.encrypt(agyAuthJSONAuditEncryptionKey(child), string(auth))
			if err != nil {
				return err
			}
			if err := tx.Create(&child).Error; err != nil {
				return err
			}
			audit.AuthJSONAuditID = &child.ID
		}
		if proxy != nil {
			child := AGYAccountProxyURLAudit{AccountID: current.ID, SubmissionID: *current.CurrentSubmissionID, OwnerID: current.UserID, ActorID: actor, VendorID: current.VendorID, IdentityKey: current.IdentityKey, RequestID: requestID, Source: source, APITokenID: tokenID, CredentialSource: "json", Operation: "update", Status: "pending", RemoteID: *current.RemoteID, CreatedAt: at}
			payload, err := jsonText(map[string]string{"proxy_url": *proxy})
			if err != nil {
				return err
			}
			child.ProxyURLCiphertext, err = s.encrypt(agyProxyURLAuditEncryptionKey(child), payload)
			if err != nil {
				return err
			}
			if err := tx.Create(&child).Error; err != nil {
				return err
			}
			audit.ProxyURLAuditID = &child.ID
		}
		if err := tx.Create(&audit).Error; err != nil {
			return err
		}
		operation = AGYAccountEditOperation{Audit: audit, Values: values, AuthJSON: auth, ProxyURL: proxy}
		return nil
	})
	return operation, err
}

// The request holds the shared AGY write/collection leases. Recheck durable
// authorization and the exact local revision immediately before sending PUT.
func (s *Store) CheckAGYAccountEdit(ctx context.Context, target AGYSyncedAccount, auditID uint64) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current AGYSyncedAccount
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, target.ID).Error; err != nil {
			return err
		}
		if !sameAGYCredentialTarget(current, target) {
			return ErrAccountIdentityChanged
		}
		var audit AGYAccountEditAudit
		if err := agyEditScope(tx.Clauses(clause.Locking{Strength: "UPDATE"}), current).Order("id DESC").First(&audit).Error; err != nil {
			return err
		}
		if audit.ID != auditID || audit.Status != "pending" {
			return ErrAccountIdentityChanged
		}
		form, err := s.agyEditLocalDataTx(tx, current, audit.Source == "api")
		if err != nil {
			return err
		}
		if form.Revision != audit.Revision {
			return ErrAccountIdentityChanged
		}
		return checkAGYAccountEditActor(tx, audit)
	})
}

// Finish records the one attempted operation's outcome atomically with any child
// credential audits and its sync job. Only observations update the account projection.
func (s *Store) FinishAGYAccountEdit(ctx context.Context, operation AGYAccountEditOperation, status, recordID, code string, at time.Time) (bool, error) {
	if !enumValue(status, "updated", "rejected", "unknown", "failed") || at.IsZero() || len(code) > 80 || strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-") != "" || ((recordID != "" || status == "updated") && !validSupplierRecordID(recordID)) {
		return false, validationErrorf("invalid AGY edit outcome")
	}
	currentIdentity := false
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current AGYSyncedAccount
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, operation.Audit.AccountID).Error; err != nil {
			return err
		}
		var audit AGYAccountEditAudit
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND account_id = ?", operation.Audit.ID, current.ID).First(&audit).Error; err != nil {
			return err
		}
		if audit.Status != "pending" {
			return nil
		}
		if recordID != "" && recordID != audit.RemoteID {
			return ErrAccountIdentityChanged
		}
		currentIdentity = current.IdentityKey == audit.IdentityKey && current.UserID == audit.OwnerID && current.VendorID == audit.VendorID && current.CurrentSubmissionID != nil && *current.CurrentSubmissionID == audit.SubmissionID && current.RemoteID != nil && *current.RemoteID == audit.RemoteID
		if currentIdentity {
			var newer int64
			if err := tx.Model(&AGYAccountEditAudit{}).Where("account_id = ? AND identity_key = ? AND id > ?", current.ID, audit.IdentityKey, audit.ID).Count(&newer).Error; err != nil {
				return err
			}
			currentIdentity = newer == 0
		}
		finish := at.UTC()
		if err := tx.Model(&audit).Updates(map[string]any{"status": status, "error_code": code, "finished_at": finish}).Error; err != nil {
			return err
		}
		if audit.AuthJSONAuditID != nil {
			refresh := ""
			if status == "updated" && currentIdentity {
				refresh = "queued"
			}
			result := tx.Model(&AGYAccountAuthJSONAudit{}).Where("id = ? AND account_id = ? AND request_id = ? AND status = ?", *audit.AuthJSONAuditID, audit.AccountID, audit.RequestID, "pending").Updates(map[string]any{"status": status, "error_code": code, "supplier_record_id": recordID, "finished_at": finish, "refresh_status": refresh})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return errors.New("AGY edit credential audit changed")
			}
		}
		if audit.ProxyURLAuditID != nil {
			result := tx.Model(&AGYAccountProxyURLAudit{}).Where("id = ? AND account_id = ? AND request_id = ? AND status = ?", *audit.ProxyURLAuditID, audit.AccountID, audit.RequestID, "pending").Updates(map[string]any{"status": status, "error_code": code, "finished_at": finish})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return errors.New("AGY edit proxy audit changed")
			}
		}
		if status == "updated" && currentIdentity {
			audit.Status, audit.FinishedAt = status, &finish
			_, err := enqueueAGYPostEditSyncTx(tx, audit, current, finish)
			return err
		}
		return nil
	})
	return currentIdentity, err
}
