package main

import "goapi-tk-register/server/internal/core"

// Keep AGY's day availability and totals while omitting model rows when the
// independent website setting is disabled.
type agyPersonalDailyUsageResponse struct {
	core.AGYDailyUsageDTO
	ModelCostsEnabled bool                        `json:"model_costs_enabled"`
	Rows              *[]core.AGYDailyUsageRowDTO `json:"rows,omitempty"`
	DailyTotals       *[]dailyUsageTotal          `json:"daily_totals,omitempty"`
}

func agyPersonalDailyUsage(out core.AGYDailyUsageDTO, enabled bool) (agyPersonalDailyUsageResponse, error) {
	response := agyPersonalDailyUsageResponse{AGYDailyUsageDTO: out, ModelCostsEnabled: enabled}
	if enabled {
		response.Rows = &out.Rows
		return response, nil
	}
	rows := make([]core.DailyUsageRowDTO, 0, len(out.Rows))
	for _, row := range out.Rows {
		rows = append(rows, core.DailyUsageRowDTO{
			UsageDate: row.UsageDate, CostUSD: row.CostUSD,
			AccountDailyUsage: core.AccountDailyUsage{
				InputTokens: row.InputTokens, OutputTokens: row.OutputTokens,
				CacheReadTokens: row.CacheReadTokens, CacheWriteTokens: row.CacheWriteTokens,
				CostCNY: row.CostCNY,
			},
		})
	}
	totals, err := aggregateDailyTotals(rows)
	if err != nil {
		return response, err
	}
	response.DailyTotals = &totals
	return response, nil
}
