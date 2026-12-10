package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"testing"

	"goapi-tk-register/server/common"
)

func TestSubmissionPlansPersistAndForwardUnchanged(t *testing.T) {
	plans := []string{"claude/cc-enterprise", "claude/cc-max", "claude/cc-pro", "claude/cc-team-premium", "claude/cc-team-standard", "claude/cc-ultra"}
	for _, entry := range []string{"web", "api"} {
		for _, plan := range plans {
			t.Run(entry+"/"+plan, func(t *testing.T) {
				service, user, tokenID, params := apiExecutionFixture(t)
				params["plan"] = plan
				_, version, err := service.currentVersion(context.Background(), 1, "submit_account")
				if err != nil {
					t.Fatal(err)
				}
				var parameter ProtocolParameter
				if err = service.Store.DB.Where("version_id = ? AND name = ?", version.ID, "plan").First(&parameter).Error; err != nil {
					t.Fatal(err)
				}
				var metadata struct {
					Enum []string `json:"enum"`
				}
				if common.Unmarshal([]byte(parameter.Format), &metadata) != nil || !reflect.DeepEqual(metadata.Enum, plans) {
					t.Fatal("published plan metadata differs from the upstream options")
				}
				calls := 0
				service.Transport = storageTransport(func(r *http.Request) (*http.Response, error) {
					calls++
					var body map[string]any
					raw, err := io.ReadAll(r.Body)
					if err != nil || common.Unmarshal(raw, &body) != nil || body["plan"] != plan {
						t.Error("selected plan was changed before reaching the supplier")
					}
					return apiRemoteResponse(http.StatusOK, `{"id":13152,"alias":"fixture-account"}`), nil
				})
				var submissionID string
				if entry == "api" {
					result, createErr := service.CreateAPI(context.Background(), user.ID, tokenID, params)
					if createErr != nil || result.HTTPStatus != http.StatusOK {
						t.Fatal("API submission did not succeed", createErr)
					}
					submissionID = result.SubmissionID
				} else {
					result, createErr := service.Create(context.Background(), user.ID, CreateSubmissionInput{
						VendorID: "1", ProtocolVersionID: idString(version.ID), ClientRequestKey: "supported-plan-request-001", Parameters: params,
					})
					if createErr != nil {
						t.Fatal("web submission did not succeed", createErr)
					}
					submissionID = result.Submission.ID
				}
				var saved Submission
				if err = service.Store.DB.First(&saved, submissionID).Error; err != nil || saved.Status != "accepted" || saved.Plan != plan || calls != 1 {
					t.Fatal("selected plan was not accepted and persisted unchanged", err)
				}
			})
		}
	}
}

func TestLegacySubmissionPlansRejectedBeforePersistenceAndSending(t *testing.T) {
	for _, entry := range []string{"web", "api"} {
		for _, plan := range []string{"claude/cc-max-20x", "claude/cc-max-5x", "claude/cc-Pro", "claude/cc-Team Premium", "claude/cc-Team Standard"} {
			t.Run(entry+"/"+plan, func(t *testing.T) {
				service, user, tokenID, params := apiExecutionFixture(t)
				params["plan"] = plan
				service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
					t.Fatal("legacy plan was sent or silently mapped to a new plan")
					return nil, nil
				})
				var err error
				if entry == "api" {
					_, err = service.CreateAPI(context.Background(), user.ID, tokenID, params)
				} else {
					_, version, versionErr := service.currentVersion(context.Background(), 1, "submit_account")
					if versionErr != nil {
						t.Fatal(versionErr)
					}
					_, err = service.Create(context.Background(), user.ID, CreateSubmissionInput{VendorID: "1", ProtocolVersionID: idString(version.ID), ClientRequestKey: "unsupported-plan-request-001", Parameters: params})
				}
				var invalid *VendorError
				if !errors.As(err, &invalid) || invalid.Code != "INVALID_PARAMETERS" || invalid.Message != "Choose a supported Claude plan." {
					t.Fatalf("expected unsupported plan rejection, got %v", err)
				}
				for _, model := range []any{&Submission{}, &ProtocolExecution{}} {
					var count int64
					if err := service.Store.DB.Model(model).Count(&count).Error; err != nil || count != 0 {
						t.Fatalf("legacy plan created a submission or execution: count=%d, error=%v", count, err)
					}
				}
			})
		}
	}
}
