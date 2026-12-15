package billing

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

func TestWorkbookPreservesLargeUserSelections(t *testing.T) {
	for _, count := range []int{21, 132, 2000} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			users := make([]string, count)
			for i := range users {
				users[i] = fmt.Sprintf("user-%04d@example.com", i)
			}
			users[count-1] = "=literal@example.com"
			report := emptyReport()
			report.UserEmails = users
			data, err := Workbook(report)
			if err != nil {
				t.Fatal(err)
			}
			f, err := excelize.OpenReader(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			for _, sheet := range f.GetSheetList() {
				label, _ := f.GetCellValue(sheet, "A2")
				header, _ := f.GetCellValue(sheet, "B2")
				height, _ := f.GetRowHeight(sheet, 2)
				if label != fmt.Sprintf("Users (%d)", count) || header != "See Selected users sheet." || height > 120 {
					t.Fatalf("invalid large-selection header: %s %q %q height=%v", sheet, label, header, height)
				}
			}
			rows, err := f.GetRows("Selected users")
			if err != nil || len(rows) != count+6 {
				t.Fatalf("lost selected users: rows=%d err=%v", len(rows), err)
			}
			for i, email := range users {
				if len(rows[i+6]) != 1 || rows[i+6][0] != email {
					t.Fatalf("selected user %d not preserved: %v", i, rows[i+6])
				}
			}
			formula, _ := f.GetCellFormula("Selected users", fmt.Sprintf("A%d", count+6))
			if formula != "" {
				t.Fatal("user email became a formula", formula)
			}
		})
	}
}

func TestExportCountsInheritedAccountOnceWithAllModelRows(t *testing.T) {
	account := Account{LocalAccountID: "10", IdentityKey: "same-lifetime", Username: "child@example.com", Account: "claude@example.com", PlatformAccountID: "32501"}
	second := bill(account.Account, account.PlatformAccountID, "2.20")
	second[2] = "second-model"
	report, err := Filter(source(t,
		bill(account.Account, account.PlatformAccountID, "1.10"), second,
		bill(account.Account, account.PlatformAccountID, "3.30"),
	), []Account{account, account})
	if err != nil || len(report.Summary) != 1 || len(report.Details) != 3 || report.TotalCNY != "6.60" {
		t.Fatalf("inherited visibility duplicated or dropped bill rows: %+v, %v", report, err)
	}
	if report.Summary[0].Username != account.Username || report.Columns[0] != "Username" {
		t.Fatal("missing actual owner")
	}
	for _, row := range report.Details {
		if row[0] != account.Username || row[1] != account.Account {
			t.Fatal("username confused with Claude account email", row)
		}
	}
	report.UserEmail, report.IncludeSubUsers = "parent@example.com", true
	data, err := Workbook(report)
	if err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, sheet := range []string{"Account summary", "Bill details", "Needs review"} {
		header, _ := f.GetCellValue(sheet, "A6")
		scope, _ := f.GetCellValue(sheet, "B4")
		if header != "Username" || !strings.Contains(scope, "all levels of sub-users") {
			t.Fatalf("missing scope/owner header in %s: %q, %q", sheet, header, scope)
		}
	}
	for _, sheet := range []string{"Account summary", "Bill details"} {
		username, _ := f.GetCellValue(sheet, "A7")
		if username != account.Username {
			t.Fatalf("%s owner = %q", sheet, username)
		}
	}
}

func TestStoredUsageDeduplicatesVisibilityButKeepsDatesAndModels(t *testing.T) {
	account := Account{LocalAccountID: "10", IdentityKey: "one", Username: "grandchild@example.com", Account: "claude@example.com"}
	rows := []StoredUsageRow{
		{LocalAccountID: "10", UsageDate: "2026-11-20", DailyRow: DailyRow{Model: "one", CostCNY: "1.10", InputTokens: "10", OutputTokens: "20", CacheReadTokens: "30", CacheWriteTokens: "40"}},
		{LocalAccountID: "10", UsageDate: "2026-11-21", DailyRow: DailyRow{Model: "one", CostCNY: "2.20", InputTokens: "10", OutputTokens: "20", CacheReadTokens: "30", CacheWriteTokens: "40"}},
		{LocalAccountID: "10", UsageDate: "2026-11-21", DailyRow: DailyRow{Model: "two", CostCNY: "3.30", InputTokens: "10", OutputTokens: "20", CacheReadTokens: "30", CacheWriteTokens: "40"}},
	}
	report, err := StoredUsageReport([]Account{account, account}, rows)
	if err != nil || report.TotalCNY != "6.60" || len(report.Summary) != 1 || len(report.Details) != 2 {
		t.Fatalf("wrong account/model period sums: %+v, %v", report, err)
	}
	if report.Details[0][0] != account.Username || report.Details[0][4] != "one" || report.Details[0][5] != "20" || report.Details[0][9] != "3.30" {
		t.Fatal("missing owner or daily contributions", report.Details)
	}
}

func TestStoredUsageExcludesAmbiguousOwnershipFromTotal(t *testing.T) {
	accounts := []Account{
		{LocalAccountID: "1", Username: "parent@example.com", Account: "shared@example.com", PlatformAccountID: "32501"},
		{LocalAccountID: "2", Username: "child@example.com", Account: "shared@example.com", PlatformAccountID: "32501"},
		{LocalAccountID: "3", Username: "grandchild@example.com", Account: "valid@example.com", PlatformAccountID: "32502"},
	}
	rows := []StoredUsageRow{}
	for _, account := range accounts {
		rows = append(rows, StoredUsageRow{LocalAccountID: account.LocalAccountID, UsageDate: "2026-11-21", DailyRow: DailyRow{Model: "one", CostCNY: "5", InputTokens: "1", OutputTokens: "2", CacheReadTokens: "3", CacheWriteTokens: "4"}})
	}
	report, err := StoredUsageReport(accounts, rows)
	if err != nil || report.TotalCNY != "5.00" || len(report.Details) != 1 || len(report.Review) != 2 || len(report.Summary) != 3 {
		t.Fatalf("ambiguous ownership counted: %+v, %v", report, err)
	}
	for i, review := range report.Review {
		if review.Username != accounts[i].Username || report.Summary[i].AmountCNY != nil {
			t.Fatal("review must preserve each recorded owner without assigning an amount", report)
		}
	}
}

func TestStoredUsageIncludesWarnedDaysAndReviewsOncePerAccount(t *testing.T) {
	a := Account{LocalAccountID: "1", Username: "parent", Account: "same@example.com", PlatformAccountID: "32501"}
	b := Account{LocalAccountID: "2", Username: "child", Account: a.Account, PlatformAccountID: "32502"}
	row := DailyRow{Model: "one", CostCNY: "1.15", InputTokens: "1", OutputTokens: "2", CacheReadTokens: "3", CacheWriteTokens: "4"}
	other := row
	other.Model = "two"
	report, err := StoredUsageReport([]Account{a, b, a}, []StoredUsageRow{
		{LocalAccountID: "1", UsageDate: "2026-11-20", EmailMismatch: true, DailyRow: row},
		{LocalAccountID: "1", UsageDate: "2026-11-20", EmailMismatch: true, DailyRow: other},
		{LocalAccountID: "1", UsageDate: "2026-11-21", DailyRow: row},
		{LocalAccountID: "2", UsageDate: "2026-11-21", DailyRow: row},
	})
	if err != nil || report.TotalCNY != "4.60" || len(report.Details) != 3 || len(report.Review) != 1 || len(report.Summary) != 2 {
		t.Fatalf("incorrect stored usage: %+v, %v", report, err)
	}
	s := report.Summary[0]
	if s.Status != "needs_review" || s.AmountCNY == nil || *s.AmountCNY != "3.45" || s.RowCount != 2 || s.Reason != EmailMismatchReason ||
		report.Details[0][5] != "2" || report.Details[0][9] != "2.30" || report.Review[0].Username != a.Username ||
		report.Review[0].Reason != EmailMismatchReason || report.Summary[1].Status != "matched" || report.Details[2][0] != b.Username {
		t.Fatalf("warning counted incorrectly: %+v", report)
	}
}
