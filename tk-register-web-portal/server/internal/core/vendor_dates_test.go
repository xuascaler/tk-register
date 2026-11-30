package core

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func TestSubmissionDateOrderPreventsWebAndAPIRequests(t *testing.T) {
	service, user, tokenID, params := apiExecutionFixture(t)
	service.Transport = storageTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid submission dates reached the supplier")
		return nil, nil
	})
	_, version, err := service.currentVersion(context.Background(), 1, "submit_account")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, registered, start, end, message string
	}{
		{"registration after start", "2026-12-30", "2026-12-29", "2026-12-31", "Registration date must be on or before the plan start date."},
		{"end equals start", "2026-11-29", "2026-12-29", "2026-12-29", "Plan end date must be after the plan start date."},
		{"end before start", "2026-11-29", "2026-12-29", "2026-12-28", "Plan end date must be after the plan start date."},
	}
	for _, entry := range []string{"web", "api"} {
		for _, tc := range cases {
			t.Run(entry+"/"+tc.name, func(t *testing.T) {
				params["register_time"], params["plan_start_time"], params["plan_end_time"] = tc.registered, tc.start, tc.end
				var err error
				if entry == "api" {
					_, err = service.CreateAPI(context.Background(), user.ID, tokenID, params)
				} else {
					_, err = service.Create(context.Background(), user.ID, CreateSubmissionInput{
						VendorID: "1", ProtocolVersionID: idString(version.ID), ClientRequestKey: "invalid-date-request-001", Parameters: params,
					})
				}
				var invalid *VendorError
				if !errors.As(err, &invalid) || invalid.Status != http.StatusBadRequest || invalid.Code != "INVALID_PARAMETERS" || invalid.Message != tc.message {
					t.Fatalf("expected date validation rejection, got %v", err)
				}
			})
		}
	}
	for _, model := range []any{&Submission{}, &ProtocolExecution{}} {
		var count int64
		if err := service.Store.DB.Model(model).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("invalid dates created a %T record: count=%d, err=%v", model, count, err)
		}
	}
	for _, dates := range [][3]string{
		{"2026-12-28", "2026-12-29", "2026-12-30"},
		{"2026-12-29", "2026-12-29", "2026-12-30"},
		{"2024-02-28", "2024-02-29", "2024-03-01"},
		{"2026-12-31", "2027-01-01", "2027-01-02"},
	} {
		params["register_time"], params["plan_start_time"], params["plan_end_time"] = dates[0], dates[1], dates[2]
		if _, _, err := ValidateSubmissionInput(params); err != nil {
			t.Fatalf("valid ordered dates %v rejected: %v", dates, err)
		}
	}
}
