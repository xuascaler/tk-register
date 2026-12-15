package agybilling

import (
	"math/big"
	"strings"

	"goapi-tk-register/server/internal/billing"
)

// Filter keeps the individual supplier lines for the selected AGY accounts.
// Only frozen local identity fields and verified usage enter the report.
func Filter(data []byte, accounts []billing.Account) (billing.Report, error) {
	targets := make([]Account, len(accounts))
	for i, a := range accounts {
		targets[i] = Account{LocalAccountID: a.LocalAccountID, IdentityKey: a.IdentityKey, Account: a.Account, PlatformAccountID: a.PlatformAccountID}
	}
	report := billing.NewReport()
	totals := make([]big.Rat, len(accounts))
	counts := make([]int, len(accounts))
	total := new(big.Rat)
	matches, err := readBills(data, targets, func(i int, line DailyRow) error {
		cost, ok := new(big.Rat).SetString(line.CostCNY)
		if !ok {
			return ErrFormat
		}
		totals[i].Add(&totals[i], cost)
		total.Add(total, cost)
		counts[i]++
		a := accounts[i]
		report.Details = append(report.Details, []string{
			a.Username, a.Account, strings.TrimSpace(a.PlatformAccountID), a.SubmittedTime(), exportModel(line.Model),
			line.InputTokens, line.OutputTokens, line.CacheReadTokens, line.CacheWriteTokens, amount(cost),
		})
		return nil
	})
	if err != nil {
		return billing.Report{}, err
	}
	for _, match := range matches {
		i := match.input
		a := accounts[i]
		s := billing.Summary{
			Username: a.Username, Account: a.Account, PlatformAccountID: match.target.PlatformAccountID,
			LatestSubmittedAt: a.LatestSubmittedAt, Plan: a.Plan, RowCount: counts[i],
		}
		if match.issue != "" {
			s.Status, s.Reason = "needs_review", match.issue
		} else {
			sum := amount(&totals[i])
			s.AmountCNY, s.Status = &sum, "matched"
			if counts[i] == 0 {
				s.Status, s.Reason = "no_bills", "No bill rows were returned for this account in the selected dates."
			} else if match.emailMismatch {
				s.Status, s.Reason = "needs_review", billing.EmailMismatchReason
			}
		}
		if s.Status == "needs_review" {
			report.Review = append(report.Review, billing.Review{Username: s.Username, Account: s.Account, PlatformAccountID: s.PlatformAccountID, Reason: s.Reason})
		}
		report.Summary = append(report.Summary, s)
	}
	report.TotalCNY = amount(total)
	return report, nil
}

func exportModel(name string) string { return strings.ReplaceAll(name, "温州润晨", "xxxxx") }

// StoredUsageReport masks supplier labels after grouping so distinct model
// names never merge and the saved daily usage remains unchanged.
func StoredUsageReport(accounts []billing.Account, rows []billing.StoredUsageRow) (billing.Report, error) {
	report, err := billing.StoredUsageReport(accounts, rows)
	if err != nil {
		return billing.Report{}, err
	}
	for _, line := range report.Details {
		line[4] = exportModel(line[4])
	}
	return report, nil
}
