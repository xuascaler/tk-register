package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"goapi-tk-register/server/common"
	"goapi-tk-register/server/internal/core"
	"goapi-tk-register/server/internal/supplier"
)

func TestAGYManualSyncReasonWarningDoesNotFailObservation(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprintf("lookup-failed-%t", failed), func(t *testing.T) {
			a, _, cookie, csrf, account, fake := setupAGYAccountSync(t)
			fake.run = func(_ context.Context, targets []supplier.Target) ([]supplier.AccountResult, error) {
				result := agySyncRecord(targets[0])
				status, reason := "login_failed", "Authorization expired"
				result.Account.Status, result.Account.UpstreamStatusRaw = &status, &status
				if failed {
					result.ReasonError = errors.New("private supplier failure")
				} else {
					result.Account.UpstreamErrorMessage = &reason
				}
				return []supplier.AccountResult{result}, nil
			}
			w := request(t, a, "POST", fmt.Sprintf("agy/accounts/%d/sync", account.ID), nil, cookie, csrf)
			requireStatus(t, w, 200)
			var response struct {
				Data struct {
					Account core.AccountDTO `json:"account"`
					Message string          `json:"message"`
				} `json:"data"`
			}
			if err := common.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			dto := response.Data.Account
			if dto.LastError != "" || dto.LastSuccessAt == nil || dto.Snapshot == nil || dto.Snapshot.InputTokensTotal == nil || *dto.Snapshot.InputTokensTotal != 12345 {
				t.Fatal("failed to save account data independently of reason lookup")
			}
			reason := dto.Snapshot.UpstreamErrorMessage
			if failed {
				if response.Data.Message == "" || reason != nil || strings.Contains(w.Body.String(), "private supplier failure") {
					t.Fatal("expected a safe response-only warning without a persisted reason")
				}
			} else if response.Data.Message != "" || reason == nil || *reason != "Authorization expired" {
				t.Fatal("manual reason did not reach the updated account")
			}
		})
	}
}
