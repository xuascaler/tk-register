package agy

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func TestImportRefreshTokenWithPlanAutoDefaultsAndDetects(t *testing.T) {
	for _, selection := range []string{"", "auto"} {
		t.Run(selection, func(t *testing.T) {
			calls := 0
			c := testClient(func(r *http.Request) (*http.Response, error) {
				calls++
				switch r.URL.String() {
				case TokenURL:
					return reply(200, `{"access_token":"test-access","expires_in":3600}`), nil
				case UserInfoURL:
					return reply(200, `{"email":"person@example.com"}`), nil
				case loadCodeAssistURL:
					return reply(200, `{"paidTier":{"id":"g1-ultra-tier"}}`), nil
				default:
					t.Fatal("unexpected request")
					return nil, errors.New("unreachable")
				}
			})
			got, err := c.ImportRefreshTokenWithPlan(context.Background(), "test-refresh", selection)
			if err != nil || calls != 3 || got.Plan != "agy/ultra-20x" || got.Email != "person@example.com" {
				t.Fatalf("automatic selection did not detect the plan: calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestImportRefreshTokenWithManualPlanSkipsDetection(t *testing.T) {
	for _, selection := range []string{"agy/pro", "agy/ultra-5x", "agy/ultra-20x"} {
		t.Run(selection, func(t *testing.T) {
			calls := 0
			c := testClient(func(r *http.Request) (*http.Response, error) {
				calls++
				switch calls {
				case 1:
					if r.URL.String() != TokenURL || r.Method != http.MethodPost {
						t.Fatal("manual selection skipped RT verification")
					}
					return reply(200, `{"access_token":"test-access","expires_in":3600}`), nil
				case 2:
					if r.URL.String() != UserInfoURL || r.Header.Get("Authorization") != "Bearer test-access" {
						t.Fatal("manual selection skipped identity verification")
					}
					return reply(200, `{"email":"person@example.com"}`), nil
				default:
					t.Fatal("manual selection must not detect, override, or modify the Google plan")
					return nil, errors.New("unreachable")
				}
			})
			got, err := c.ImportRefreshTokenWithPlan(context.Background(), "test-refresh", selection)
			if err != nil || calls != 2 || got.Plan != selection || got.Email != "person@example.com" {
				t.Fatalf("manual selection was not preserved: calls=%d err=%v", calls, err)
			}
			if got.AuthJSON["token"].(map[string]any)["refresh_token"] != "test-refresh" {
				t.Fatal("manual selection lost the refresh token")
			}
		})
	}
}

func TestImportRefreshTokenWithPlanRejectsUnsupportedSelectionBeforeNetwork(t *testing.T) {
	c := testClient(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid selection reached Google")
		return nil, errors.New("unreachable")
	})
	for _, selection := range []string{"Auto", " auto ", "pro", "agy/free", "agy/ultra", "agy/pro\nagy/ultra", "unknown"} {
		got, err := c.ImportRefreshTokenWithPlan(context.Background(), "test-refresh", selection)
		var safe *Error
		if !errors.As(err, &safe) || safe.Code != "INVALID_PLAN_SELECTION" || got.AuthJSON != nil || err.Error() != "Choose Auto, Pro, Ultra 5x, or Ultra 20x." {
			t.Fatal("invalid selection was not rejected safely")
		}
	}
}

func TestImportRefreshTokenWithManualPlanStillRequiresCredentials(t *testing.T) {
	for _, failedStage := range []string{"refresh", "userinfo"} {
		t.Run(failedStage, func(t *testing.T) {
			calls := 0
			c := testClient(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.String() == TokenURL && failedStage != "refresh" {
					return reply(200, `{"access_token":"test-access","expires_in":3600}`), nil
				}
				return reply(403, `{"error":"private-credentials"}`), nil
			})
			got, err := c.ImportRefreshTokenWithPlan(context.Background(), "test-refresh", "agy/ultra-20x")
			var safe *Error
			if !errors.As(err, &safe) || safe.Stage != failedStage || got.AuthJSON != nil || got.Plan != "" {
				t.Fatal("manual selection bypassed credential or identity validation")
			}
			wantCalls := 1
			if failedStage == "userinfo" {
				wantCalls = 2
			}
			if calls != wantCalls {
				t.Fatal("failed manual import was retried or queried the plan")
			}
		})
	}
}

func TestImportRefreshTokenWithManualPlanDoesNotRetryUncertainRefresh(t *testing.T) {
	for _, selection := range []string{"agy/pro", "agy/ultra-5x", "agy/ultra-20x"} {
		calls := 0
		c := testClient(func(*http.Request) (*http.Response, error) {
			calls++
			return nil, context.DeadlineExceeded
		})
		got, err := c.ImportRefreshTokenWithPlan(context.Background(), "test-refresh", selection)
		var safe *Error
		if !errors.As(err, &safe) || safe.Code != "REQUEST_TIMEOUT" || calls != 1 || got.AuthJSON != nil {
			t.Fatal("uncertain refresh must fail without retrying or returning credentials")
		}
	}
}
