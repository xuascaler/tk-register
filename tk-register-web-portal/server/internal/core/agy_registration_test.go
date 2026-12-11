package core

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestAGYLegacyRegistrationDateCanBeReadAndFilledWithoutRewritingSubmission(t *testing.T) {
	s, owner, target, _, _ := agyAuthUpdateFixture(t)
	var submission AGYSubmission
	if err := s.DB.First(&submission, *target.CurrentSubmissionID).Error; err != nil {
		t.Fatal(err)
	}
	params, err := agyBackfillObject(submission.ParametersJSON)
	if err != nil {
		t.Fatal(err)
	}
	delete(params, "register_time")
	metadata, err := jsonText(params)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Model(&submission).Update("parameters_json", metadata).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	form := agyEditForm(t, s, target)
	if form.RegisterTime != "" {
		t.Fatal("a legacy account was assigned an invented registration date")
	}
	input := agyEditInput(form)
	input.Remark += " update"
	_, err = s.BeginAGYAccountEdit(ctx, target, owner.ID, "legacy-missing-registration", input)
	agyRequireCode(t, err, "REGISTRATION_DATE_REQUIRED")
	var count int64
	if err := s.DB.Model(&AGYAccountEditAudit{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("invalid edit created an audit", err)
	}
	date := "2026-11-15"
	input.RegisterTime = &date
	op, err := s.BeginAGYAccountEdit(ctx, target, owner.ID, "legacy-fill-registration", input)
	if err != nil {
		t.Fatal(err)
	}
	var before, after AGYAccountEditValues
	if json.Unmarshal([]byte(op.Audit.BeforeJSON), &before) != nil || json.Unmarshal([]byte(op.Audit.AfterJSON), &after) != nil || before.RegisterTime != "" || after.RegisterTime != date {
		t.Fatal("registration fill did not preserve before/after audit metadata")
	}
	if _, err := s.FinishAGYAccountEdit(ctx, op, "updated", *target.RemoteID, "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	updated := agyEditForm(t, s, target)
	if updated.RegisterTime != date {
		t.Fatal("fresh GET did not use the successful edit's registration date")
	}
	var saved AGYSubmission
	if err := s.DB.First(&saved, submission.ID).Error; err != nil || saved.ParametersJSON != metadata {
		t.Fatal("filling a missing registration date rewrote the historical submission", err)
	}
	input = agyEditInput(updated)
	input.Remark += " again"
	op, err = s.BeginAGYAccountEdit(ctx, target, owner.ID, "legacy-preserve-registration", input)
	if err != nil || op.Values.RegisterTime != date {
		t.Fatal("omitting register_time failed to preserve the filled date", err)
	}
}

func TestAGYRegistrationDateEditValidation(t *testing.T) {
	current := AGYAccountEditForm{Account: "agy@example.com", AGYAccountEditValues: AGYAccountEditValues{Plan: "agy/pro", RegisterLocation: "JP", RegisterTime: "2026-11-30", PlanStartTime: "2026-12-01", PlanEndTime: "2027-01-01"}}
	for _, tc := range []struct {
		name, stored, provided, start, code string
		omit                                bool
	}{
		{name: "keep omitted", stored: "2026-11-30", omit: true},
		{name: "same date", stored: "2026-11-30", provided: "2026-11-30"},
		{name: "cannot change existing", stored: "2026-11-30", provided: "2026-11-29", code: "INVALID_PARAMETERS"},
		{name: "cannot clear existing", stored: "2026-11-30", code: "INVALID_PARAMETERS"},
		{name: "legacy missing", omit: true, code: "REGISTRATION_DATE_REQUIRED"},
		{name: "legacy empty", code: "REGISTRATION_DATE_REQUIRED"},
		{name: "legacy malformed", provided: "2026-02-30", code: "INVALID_PARAMETERS"},
		{name: "legacy after plan", provided: "2026-12-02", code: "INVALID_PARAMETERS"},
		{name: "legacy equal plan", provided: "2026-12-01"},
		{name: "moved plan before registration", stored: "2026-11-30", omit: true, start: "2026-11-29", code: "INVALID_PARAMETERS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			form := current
			form.RegisterTime = tc.stored
			input := agyEditInput(form)
			input.Remark = "changed"
			if !tc.omit {
				input.RegisterTime = &tc.provided
			}
			if tc.start != "" {
				input.PlanStartTime = tc.start
			}
			values, _, _, err := validateAGYEditInput(input, form)
			if tc.code != "" {
				agyRequireCode(t, err, tc.code)
			} else if err != nil || values.RegisterTime == "" {
				t.Fatal("valid date was rejected or lost", err)
			}
		})
	}
}

func TestAGYLegacyAuditBackfillDoesNotRequireNewSubmissionFields(t *testing.T) {
	service, owner, params, _ := agyBackfillFixture(t)
	sub := agyBackfillSubmit(t, service, owner, params, "legacy-registration-backfill")
	delete(params, "register_time")
	encoded, err := jsonText(params)
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := service.Store.encrypt(agySubmissionSecretKey(sub.UserID, sub.ClientRequestKey), encoded)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Store.DB.Model(&sub).Update("secret_parameters_ciphertext", cipher).Error; err != nil {
		t.Fatal(err)
	}
	agyBackfillDeleteAudits(t, service.Store)
	result, err := service.Store.BackfillAGYSubmissionAudits(context.Background(), false)
	if err != nil || result.AuthJSONInserted != 1 || result.ProxyURLInserted != 1 {
		t.Fatal("historical credentials were rejected by the new submission requirement", err)
	}
}
