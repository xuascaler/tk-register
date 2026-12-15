package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"goapi-tk-register/server/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const AGYSubmitScope = "agy:submit"

// AGY submissions and their projections are isolated from Claude account,
// credential, billing and synchronization tables.
type AGYSubmission struct {
	ID               uint64  `gorm:"primaryKey"`
	UserID           uint64  `gorm:"not null;uniqueIndex:idx_agy_user_request;index"`
	VendorID         uint64  `gorm:"not null;index"`
	CredentialID     uint64  `gorm:"not null"`
	ContractVersion  int     `gorm:"not null"`
	ClientRequestKey string  `gorm:"size:80;not null;uniqueIndex:idx_agy_user_request"`
	RequestHash      string  `gorm:"size:64;not null"`
	Source           string  `gorm:"size:16;not null"`
	CredentialSource string  `gorm:"size:16;not null"`
	APITokenID       *uint64 `gorm:"index"`
	// Unknown outcomes retain this key: a new request key must not resend them.
	ActiveAccountKey           *string   `gorm:"size:64;uniqueIndex:idx_agy_active_account"`
	Account                    string    `gorm:"size:254;not null;index"`
	Plan                       string    `gorm:"size:64;not null"`
	ParametersJSON             string    `gorm:"type:text;not null"`
	SecretParametersCiphertext string    `gorm:"size:4194304;not null" json:"-"`
	Status                     string    `gorm:"size:24;not null;index"`
	RemoteID                   *string   `gorm:"size:32"`
	RemoteAlias                *string   `gorm:"size:160"`
	CreatedAt                  time.Time `gorm:"index"`
	UpdatedAt                  time.Time
	FinishedAt                 *time.Time
}

func (AGYSubmission) TableName() string { return "agy_submissions" }

type AGYProtocolExecution struct {
	ID                     uint64 `gorm:"primaryKey"`
	SubmissionID           uint64 `gorm:"not null;uniqueIndex:idx_agy_submission_execution"`
	RequestID              string `gorm:"size:64;not null;uniqueIndex:idx_agy_execution_request"`
	Operation              string `gorm:"size:24;not null"`
	Status                 string `gorm:"size:24;not null;index"`
	RequestJSON            string `gorm:"type:text;not null"`
	ResultJSON             string `gorm:"type:text"`
	ErrorBodyCiphertext    string `gorm:"type:mediumtext" json:"-"`
	ErrorBody              string `gorm:"type:text"`
	ErrorBodyTruncated     bool
	ErrorBodyIncomplete    bool
	ErrorBodyOmittedReason string `gorm:"size:80"`
	HTTPStatus             *int
	ErrorCode              *string `gorm:"size:80"`
	Message                *string `gorm:"size:255"`
	CreatedAt              time.Time
	FinishedAt             *time.Time
}

func (AGYProtocolExecution) TableName() string { return "agy_protocol_executions" }

// Keep startup migration separate from legacy vendor migrations. These models
// contain scalar references so AutoMigrate cannot modify the shared tables.
func (s *Store) EnsureAGYSchema(ctx context.Context) error {
	if err := s.migrateAGYAuthJSONUpdateAudit(ctx); err != nil {
		return err
	}
	if err := s.migrateAGYProxyURLUpdateAudit(ctx); err != nil {
		return err
	}
	if err := s.migrateAGYEditSyncJob(ctx); err != nil {
		return err
	}
	if err := s.DB.WithContext(ctx).AutoMigrate(&AGYSubmission{}, &AGYProtocolExecution{}, &AGYSyncedAccount{}, &AGYAccountSnapshot{}, &AGYAccountPostSubmitSyncJob{}, &AGYAccountSyncState{}, &AGYAccountAuthJSONAudit{}, &AGYAccountProxyURLAudit{}, &AGYAccountEditAudit{}, &AGYAccountUsageDay{}, &AGYAccountDailyUsage{}, &AGYDailyUsageJob{}, &AGYOverviewSummary{}, &AGYOverviewDailySummary{}, &AGYOverviewRefreshRequest{}, &AGYBillExportJob{}, &AGYBillExportUser{}, &AGYBillExportAccount{}); err != nil {
		return err
	}
	if err := s.initializeAGYOverviewJobs(ctx); err != nil {
		return err
	}
	if err := s.DB.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&AGYAccountSyncState{AccountSyncState: AccountSyncState{ID: 1, Status: "idle"}}).Error; err != nil {
		return err
	}
	return s.EnsureAGYSyncedAccounts(ctx)
}

type AGYCreateSubmissionInput struct {
	VendorID         string         `json:"vendor_id"`
	ClientRequestKey string         `json:"client_request_key"`
	Parameters       map[string]any `json:"parameters"`
	CredentialSource string         `json:"-"`
}

// The HTTP boundary must authorize this scope. An empty scope is never global.
type AGYSubmissionScope struct {
	OwnerIDs []uint64
	All      bool
}

type AGYListInput struct {
	Page           int
	Search, Status string
}

type AGYSubmissionDTO struct {
	ID               string         `json:"id"`
	UserID           string         `json:"user_id"`
	UserEmail        string         `json:"user_email"`
	Source           string         `json:"source"`
	CredentialSource string         `json:"credential_source"`
	VendorID         string         `json:"vendor_id"`
	VendorCode       string         `json:"vendor_code"`
	VendorName       string         `json:"vendor_name"`
	Account          string         `json:"account"`
	Plan             string         `json:"plan"`
	Status           string         `json:"status"`
	RemoteID         *string        `json:"remote_id"`
	RemoteAlias      *string        `json:"remote_alias"`
	Parameters       map[string]any `json:"parameters"`
	CreatedAt        time.Time      `json:"created_at"`
	UpdatedAt        time.Time      `json:"updated_at"`
	FinishedAt       *time.Time     `json:"finished_at"`
}

type AGYSubmissionDetail struct {
	Submission AGYSubmissionDTO `json:"submission"`
	Executions []ExecutionDTO   `json:"executions"`
}

type AGYSubmissionPage struct {
	Items    []AGYSubmissionDTO `json:"items"`
	Total    int64              `json:"total"`
	Page     int                `json:"page"`
	PageSize int                `json:"page_size"`
}

func agyScopeQuery(q *gorm.DB, scope AGYSubmissionScope) *gorm.DB {
	if scope.All {
		return q
	}
	if len(scope.OwnerIDs) == 0 {
		return q.Where("1 = 0")
	}
	return q.Where("user_id IN ?", scope.OwnerIDs)
}

func (s *Store) agySubmissionDTO(ctx context.Context, record AGYSubmission) (AGYSubmissionDTO, error) {
	var vendor Vendor
	if err := s.DB.WithContext(ctx).First(&vendor, record.VendorID).Error; err != nil {
		return AGYSubmissionDTO{}, err
	}
	var owner User
	if err := s.DB.WithContext(ctx).Select("id", "email").First(&owner, record.UserID).Error; err != nil {
		return AGYSubmissionDTO{}, err
	}
	params := map[string]any{}
	if err := common.Unmarshal([]byte(record.ParametersJSON), &params); err != nil {
		return AGYSubmissionDTO{}, err
	}
	// Also mask on read to keep older or accidentally populated safe snapshots
	// from ever exposing credential fields through history.
	for _, key := range []string{"auth_json", "proxy_url"} {
		if _, exists := params[key]; exists {
			params[key] = "[REDACTED]"
		}
	}
	return AGYSubmissionDTO{ID: idString(record.ID), UserID: idString(record.UserID), UserEmail: owner.Email, Source: record.Source, CredentialSource: record.CredentialSource,
		VendorID: idString(vendor.ID), VendorCode: vendor.Code, VendorName: AGYDisplayText(vendor.Name), Account: record.Account, Plan: record.Plan,
		Status: record.Status, RemoteID: record.RemoteID, RemoteAlias: agyDisplayTextPointer(record.RemoteAlias), Parameters: agyDisplayValue(params).(map[string]any),
		CreatedAt: record.CreatedAt.UTC(), UpdatedAt: record.UpdatedAt.UTC(), FinishedAt: record.FinishedAt}, nil
}

func (s *Store) AGYSubmissionDetail(ctx context.Context, scope AGYSubmissionScope, id uint64) (AGYSubmissionDetail, error) {
	var record AGYSubmission
	if err := agyScopeQuery(s.DB.WithContext(ctx), scope).Where("id = ?", id).First(&record).Error; err != nil {
		return AGYSubmissionDetail{}, err
	}
	dto, err := s.agySubmissionDTO(ctx, record)
	if err != nil {
		return AGYSubmissionDetail{}, err
	}
	out := AGYSubmissionDetail{Submission: dto, Executions: []ExecutionDTO{}}
	var executions []AGYProtocolExecution
	if err := s.DB.WithContext(ctx).Where("submission_id = ?", record.ID).Order("id DESC").Find(&executions).Error; err != nil {
		return out, err
	}
	for _, x := range executions {
		var result any
		if x.ResultJSON != "" {
			if !json.Valid([]byte(x.ResultJSON)) {
				return out, errors.New("invalid saved AGY result")
			}
			decoder := json.NewDecoder(strings.NewReader(x.ResultJSON))
			decoder.UseNumber()
			if err := decoder.Decode(&result); err != nil {
				return out, err
			}
		}
		out.Executions = append(out.Executions, ExecutionDTO{ID: idString(x.ID), RequestID: x.RequestID, Operation: x.Operation,
			ProtocolName: "Submit AGY account", ProtocolVersion: record.ContractVersion, Status: x.Status, HTTPStatus: x.HTTPStatus,
			ErrorCode: agyDisplayTextPointer(x.ErrorCode), Message: agyDisplayTextPointer(x.Message), Result: agyDisplayValue(result), ErrorBody: AGYDisplayText(x.ErrorBody), ErrorBodyTruncated: x.ErrorBodyTruncated,
			ErrorBodyIncomplete: x.ErrorBodyIncomplete, ErrorBodyOmittedReason: AGYDisplayText(x.ErrorBodyOmittedReason), CreatedAt: x.CreatedAt.UTC(), FinishedAt: x.FinishedAt})
	}
	return out, nil
}

func (s *Store) ListAGYSubmissions(ctx context.Context, scope AGYSubmissionScope, input AGYListInput) (AGYSubmissionPage, error) {
	out := AGYSubmissionPage{Items: []AGYSubmissionDTO{}, Page: input.Page, PageSize: 20}
	if input.Page < 1 || input.Page > 100000 || len(input.Search) > 254 || !enumValue(input.Status, "", "running", "accepted", "failed", "unknown") {
		return out, vendorError(400, "INVALID_FILTER", "Invalid AGY history filter.")
	}
	q := agyScopeQuery(s.DB.WithContext(ctx).Model(&AGYSubmission{}), scope)
	if input.Status != "" {
		q = q.Where("status = ?", input.Status)
	}
	if search := strings.TrimSpace(input.Search); search != "" {
		search = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(search)
		q = q.Where("(account LIKE ? ESCAPE '!' OR REPLACE(remote_alias, ?, ?) LIKE ? ESCAPE '!' OR remote_id = ?)", "%"+search+"%", agyAliasSupplierName, agyAliasSupplierMask, "%"+search+"%", search)
	}
	if err := q.Count(&out.Total).Error; err != nil {
		return out, err
	}
	var records []AGYSubmission
	if err := q.Order("id DESC").Limit(out.PageSize).Offset((input.Page - 1) * out.PageSize).Find(&records).Error; err != nil {
		return out, err
	}
	for _, record := range records {
		dto, err := s.agySubmissionDTO(ctx, record)
		if err != nil {
			return out, err
		}
		out.Items = append(out.Items, dto)
	}
	return out, nil
}

// An interrupted submit is never queued for another outbound attempt. Both
// records change together, while its active account key remains occupied.
func (s *Store) RecoverAGYExecutions(ctx context.Context) error {
	return s.recoverAGYExecutions(ctx, 0)
}

func (s *Store) recoverAGYExecutions(ctx context.Context, userID uint64) error {
	now := time.Now().UTC()
	cutoff := now.Add(-2 * time.Minute)
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ids []uint64
		q := tx.Model(&AGYSubmission{}).Where("status = ? AND created_at < ?", "running", cutoff)
		if userID != 0 {
			q = q.Where("user_id = ?", userID)
		}
		if err := q.Pluck("id", &ids).Error; err != nil || len(ids) == 0 {
			return err
		}
		if err := tx.Model(&AGYProtocolExecution{}).Where("submission_id IN ? AND status = ?", ids, "running").Updates(map[string]any{
			"status": "unknown", "error_code": "UPSTREAM_UNCONFIRMED", "message": "The submission was interrupted and its result is unconfirmed. Do not resubmit.", "finished_at": now,
		}).Error; err != nil {
			return err
		}
		if err := tx.Model(&AGYSubmission{}).Where("id IN ? AND status = ?", ids, "running").Updates(map[string]any{"status": "unknown", "finished_at": now}).Error; err != nil {
			return err
		}
		var records []AGYSubmission
		if err := tx.Where("id IN ?", ids).Find(&records).Error; err != nil {
			return err
		}
		for _, record := range records {
			if _, err := ensureAGYSyncedAccountTx(tx, record); err != nil {
				return err
			}
		}
		return nil
	})
}
