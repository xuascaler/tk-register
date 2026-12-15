package main

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"goapi-tk-register/server/internal/core"
)

const agyAccountsAPIPath = basePath + "/api/v1/vendors/tk-register-0/agy/accounts"

func (a *app) agyService() *core.AGYService {
	return &core.AGYService{Store: a.store, Transport: a.vendorTransport}
}

func decodeAGY(w http.ResponseWriter, r *http.Request, value any) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		fail(w, 415, "INVALID_CONTENT_TYPE", "Use application/json.")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 3<<20))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		fail(w, 400, "INVALID_REQUEST", "Check the AGY request fields.")
		return false
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		fail(w, 400, "INVALID_REQUEST", "Send one JSON object.")
		return false
	}
	return true
}

func (a *app) agyScope(ctx context.Context, user *core.User, admin bool, sources string) (core.AGYSubmissionScope, error) {
	if admin {
		return core.AGYSubmissionScope{All: true}, nil
	}
	visibility, err := a.store.ResolveVisibility(ctx, user.ID, sources)
	if err != nil {
		return core.AGYSubmissionScope{}, err
	}
	var owners []uint64
	err = visibility.Owners(a.store.DB.WithContext(ctx)).Scan(&owners).Error
	return core.AGYSubmissionScope{OwnerIDs: owners}, err
}

func (a *app) agyRoutes(w http.ResponseWriter, r *http.Request, route string) bool {
	admin := strings.HasPrefix(route, "admin/agy/")
	if !admin && !strings.HasPrefix(route, "agy/") {
		return false
	}
	user, _, valid := a.authenticated(w, r, r.Method != http.MethodGet)
	if !valid {
		return true
	}
	if admin && user.Role != "admin" {
		fail(w, 403, "FORBIDDEN", "Administrator access is required.")
		return true
	}
	if admin {
		route = strings.TrimPrefix(route, "admin/")
	}
	if admin && (route == "agy/bill-exports" || strings.HasPrefix(route, "agy/bill-exports/")) {
		a.agyBillExportRoutes(w, r, user, route)
		return true
	}
	if route == "agy/accounts" || strings.HasPrefix(route, "agy/accounts/") {
		a.agyAccountRoutes(w, r, user, admin, route)
		return true
	}
	if !admin && (strings.HasPrefix(route, "agy/credential-flows") || route == "agy/proxy-test") {
		a.agyCredentialRoutes(w, r, user, route)
		return true
	}
	if route == "agy/vendors" && !admin && r.Method == http.MethodGet {
		vendors, err := a.store.Vendors(r.Context())
		if err != nil {
			vendorFailure(w, err)
			return true
		}
		items := make([]map[string]any, 0, len(vendors))
		for _, vendor := range vendors {
			items = append(items, map[string]any{"id": vendor.ID, "name": core.AGYDisplayText(vendor.Name), "enabled": vendor.Enabled, "configured": vendor.Configured, "timezone": vendor.Timezone})
		}
		ok(w, map[string]any{"vendors": items})
		return true
	}
	if route == "agy/submissions" && !admin && r.Method == http.MethodPost {
		if !a.limitVendorAction(w, r, user.ID, "agy-push", 100) {
			return true
		}
		a.createAGYSubmission(w, r, user)
		return true
	}
	if (route == "agy/submissions" || strings.HasPrefix(route, "agy/submissions/")) && r.Method == http.MethodGet {
		if err := a.store.RecoverAGYExecutions(r.Context()); err != nil {
			vendorFailure(w, err)
			return true
		}
		scope, err := a.agyScope(r.Context(), user, admin, r.URL.Query().Get("sources"))
		if err != nil {
			vendorFailure(w, err)
			return true
		}
		if route == "agy/submissions" {
			page := 1
			if raw := r.URL.Query().Get("page"); raw != "" {
				page, err = strconv.Atoi(raw)
			}
			if err != nil || page < 1 {
				fail(w, 400, "INVALID_FILTER", "Invalid page.")
				return true
			}
			result, err := a.store.ListAGYSubmissions(r.Context(), scope, core.AGYListInput{Page: page, Search: r.URL.Query().Get("search"), Status: r.URL.Query().Get("status")})
			if err != nil {
				vendorFailure(w, err)
			} else {
				ok(w, result)
			}
		} else {
			id, err := core.ParseBusinessID(strings.TrimPrefix(route, "agy/submissions/"))
			if err != nil {
				vendorFailure(w, err)
				return true
			}
			result, err := a.store.AGYSubmissionDetail(r.Context(), scope, id)
			if err != nil {
				vendorFailure(w, err)
			} else {
				ok(w, result)
			}
		}
		return true
	}
	fail(w, 404, "NOT_FOUND", "This AGY endpoint does not exist.")
	return true
}

type agySubmissionRequest struct {
	VendorID         string         `json:"vendor_id"`
	ClientRequestKey string         `json:"client_request_key"`
	CredentialFlowID string         `json:"credential_flow_id,omitempty"`
	Parameters       map[string]any `json:"parameters"`
}

func (a *app) createAGYSubmission(w http.ResponseWriter, r *http.Request, user *core.User) {
	var request agySubmissionRequest
	if !decodeAGY(w, r, &request) {
		return
	}
	input := core.AGYCreateSubmissionInput{VendorID: request.VendorID, ClientRequestKey: request.ClientRequestKey, Parameters: request.Parameters, CredentialSource: "json"}
	if request.CredentialFlowID != "" {
		a.submitAGYFlow(w, r, user, request.CredentialFlowID, input)
		return
	}
	result, err := a.agyService().Create(r.Context(), user.ID, input, "web", nil)
	if err != nil {
		vendorFailure(w, err)
		return
	}
	ok(w, result)
}

func (a *app) agyAccountsAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		fail(w, 405, "METHOD_NOT_ALLOWED", "Use POST to submit an AGY account.")
		return
	}
	user, token, valid := a.authenticateBearer(w, r, core.AGYSubmitScope)
	if !valid {
		return
	}
	if r.URL.RawQuery != "" {
		fail(w, 400, "INVALID_REQUEST", "Send account parameters in the JSON request body.")
		return
	}
	if !a.limitVendorAction(w, r, user.ID, "agy-push", 100) {
		return
	}
	var parameters map[string]any
	if !decodeAGY(w, r, &parameters) {
		return
	}
	// Match the Claude public API: request keys are generated by the server.
	result, err := a.agyService().Create(r.Context(), user.ID, core.AGYCreateSubmissionInput{ClientRequestKey: uuid.NewString(), Parameters: parameters, CredentialSource: "json"}, "api", &token.ID)
	if err != nil {
		vendorFailure(w, err)
		return
	}
	w.Header().Set("X-Submission-ID", result.Submission.ID)
	ok(w, result)
}
