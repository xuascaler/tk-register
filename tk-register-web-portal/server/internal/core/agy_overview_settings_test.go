package core

import (
	"context"
	"testing"
)

func TestAGYOverviewSettingsIndependentFromClaudeAndEachOther(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	read := func(web, api bool) {
		t.Helper()
		w, err := s.AGYUserModelCostsEnabled(ctx)
		if err != nil || w != web {
			t.Fatalf("web=%t err=%v", w, err)
		}
		a, err := s.AGYAPIUserModelCostsEnabled(ctx)
		if err != nil || a != api {
			t.Fatalf("api=%t err=%v", a, err)
		}
	}
	patch := func(values map[string]string) {
		t.Helper()
		if err := s.PatchSettings(ctx, values, 0); err != nil {
			t.Fatal(err)
		}
	}
	read(false, false)
	patch(map[string]string{"user_overview_model_costs_enabled": "true", "api_user_overview_model_costs_enabled": "true"})
	read(false, false)
	patch(map[string]string{"agy_user_overview_model_costs_enabled": "true"})
	read(true, false)
	patch(map[string]string{"agy_api_user_overview_model_costs_enabled": "true", "agy_user_overview_model_costs_enabled": "false"})
	read(false, true)
	patch(map[string]string{"model_usage_source": "raw", "agy_user_overview_model_costs_enabled": "true"})
	read(true, true)
	source, claudeWeb, err := s.ModelUsageSettings(ctx)
	if err != nil || source != "raw" || claudeWeb {
		t.Fatalf("Claude source rule changed: %s %t %v", source, claudeWeb, err)
	}
	claudeAPI, err := s.APIUserModelCostsEnabled(ctx)
	if err != nil || !claudeAPI {
		t.Fatal("AGY modified Claude API switch", err)
	}
	if err := s.PatchSettings(ctx, map[string]string{"agy_api_user_overview_model_costs_enabled": "yes"}, 0); err == nil {
		t.Fatal("invalid boolean accepted")
	}
}
