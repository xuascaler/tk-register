package supplier

import (
	"encoding/json"
	"math"
	"strings"
)

// AGY uses its own parser and provider filter. Claude collection and mutation
// contracts remain unchanged; only authentication and safe scalar helpers are shared.
type agyRawAccount struct {
	rawAccount
	Provider    string          `json:"provider"`
	AccountType json.RawMessage `json:"account_type"`
}

func parseAGYAccount(raw agyRawAccount) (Account, error) {
	var a Account
	kind, err := optionalInt(raw.AccountType)
	if raw.Provider != "agy" || err != nil || kind == nil || *kind != 2 {
		return a, safeError(CodeContractMismatch)
	}
	a.ID = positiveID(raw.ID)
	a.PlatformAccountID = positiveID(raw.PlatformID)
	var config struct {
		Account string `json:"account"`
		Plan    string `json:"plan"`
	}
	if a.ID == "" || nestedObject(raw.AuthConfig, &config) != nil {
		return a, safeError(CodeContractMismatch)
	}
	a.Account, a.Plan = strings.TrimSpace(config.Account), strings.TrimSpace(config.Plan)
	if a.Account == "" || len(a.Account) > 512 || !strings.HasPrefix(a.Plan, "agy/") || len(a.Plan) > 256 {
		return a, safeError(CodeContractMismatch)
	}
	if status := strings.ToLower(strings.TrimSpace(raw.Status)); status != "" {
		if len(status) > 128 || strings.ContainsAny(status, "\r\n\x00") {
			return a, safeError(CodeContractMismatch)
		}
		rawStatus := strings.TrimSpace(raw.Status)
		a.UpstreamStatusRaw = &rawStatus
		status = canonicalStatus(status)
		a.Status = &status
	}
	var extra struct {
		Usage *struct {
			Input       json.RawMessage `json:"input_tokens"`
			Output      json.RawMessage `json:"output_tokens"`
			Cost        json.RawMessage `json:"cost"`
			Utilization *struct {
				FiveHour      json.RawMessage `json:"five_hour_used_percent"`
				Week          json.RawMessage `json:"week_used_percent"`
				FiveHourReset json.RawMessage `json:"five_hour_reset_at"`
				WeekReset     json.RawMessage `json:"week_reset_at"`
			} `json:"utilization"`
		} `json:"cpa_usage"`
	}
	if nestedObject(raw.Extra, &extra) != nil {
		return a, safeError(CodeContractMismatch)
	}
	if extra.Usage == nil {
		return a, nil
	}
	u := extra.Usage
	if a.InputTokensTotal, err = optionalInt(u.Input); err != nil {
		return a, err
	}
	if a.OutputTokensTotal, err = optionalInt(u.Output); err != nil {
		return a, err
	}
	if a.CostTotal, err = optionalNumber(u.Cost); err != nil {
		return a, err
	}
	if a.CostTotal != nil {
		// The site's ql formatter divides by 1e6 to display CNY. Preserve
		// that original currency here; account response DTOs derive USD.
		*a.CostTotal /= 1e6
		currency := "CNY"
		a.Currency = &currency
	}
	if u.Utilization != nil {
		v := u.Utilization
		if a.Usage5HPercent, err = optionalNumber(v.FiveHour); err != nil {
			return a, err
		}
		if a.Usage7DPercent, err = optionalNumber(v.Week); err != nil {
			return a, err
		}
		if a.Reset5HAt, err = optionalUnix(v.FiveHourReset); err != nil {
			return a, err
		}
		if a.Reset7DAt, err = optionalUnix(v.WeekReset); err != nil {
			return a, err
		}
		if a.Usage5HPercent != nil {
			if *a.Usage5HPercent > math.MaxFloat64/100 {
				return a, safeError(CodeContractMismatch)
			}
			*a.Usage5HPercent *= 100
		}
		if a.Usage7DPercent != nil {
			if *a.Usage7DPercent > math.MaxFloat64/100 {
				return a, safeError(CodeContractMismatch)
			}
			*a.Usage7DPercent *= 100
		}
		// The website treats an all-zero utilization block as unavailable.
		// Preserve real 0% when either window has an actual reset or usage.
		if zero(a.Usage5HPercent) && zero(a.Usage7DPercent) && a.Reset5HAt == nil && a.Reset7DAt == nil {
			a.Usage5HPercent, a.Usage7DPercent = nil, nil
		}
	}
	// row.updated_at is account metadata time, not a documented usage sample
	// time. Do not misrepresent it as SourceUpdatedAt.
	return a, nil
}
