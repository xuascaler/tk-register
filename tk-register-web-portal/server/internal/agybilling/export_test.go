package agybilling

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"goapi-tk-register/server/internal/billing"

	"github.com/xuri/excelize/v2"
)

func TestAGYBillExportKeepsMatchedLinesAndFrozenIdentity(t *testing.T) {
	submitted := time.Date(2026, 12, 10, 21, 14, 15, 0, time.UTC)
	first := billing.Account{LocalAccountID: "1", IdentityKey: "first", Username: "owner@example.com", Account: "one@example.com", Plan: "agy/pro", PlatformAccountID: " 11 ", LatestSubmittedAt: &submitted}
	accounts := []billing.Account{
		first, first,
		{LocalAccountID: "2", Username: "member@example.com", Account: "two@example.com", PlatformAccountID: "22"},
		{LocalAccountID: "3", Account: "empty@example.com", PlatformAccountID: "33"},
		{LocalAccountID: "4", Account: "missing@example.com"},
		{LocalAccountID: "5", Account: "conflict@example.com", PlatformAccountID: "55"},
		{LocalAccountID: "6", Account: "ambiguous@example.com", PlatformAccountID: "55"},
	}
	row := line(" ONE@example.com ", "11", "=温州润晨", "0.10000001")
	row[3], row[8] = "9007199254740993", "private remark"
	raw := workbook(t, row,
		line("conflict@example.com", "55", "other-model", "999.99"),
		line("other@example.com", "66", "private-model", "500.00"),
		line("two@example.com", "22", "gemini", "0"),
		line("one@example.com", "11", "=温州润晨", "0.20"),
		line("one@example.com", "77", "private-model", "500.00"),
		line("wrong@example.com", "55", "bad-model", "200.00"),
		[]string{"总计", "", "", "", "", "", "", "99999"})
	r, err := Filter(raw, accounts)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Summary) != 6 || len(r.Review) != 3 || len(r.Details) != 3 || r.TotalCNY != "0.30000001" || r.Currency != "CNY" {
		t.Fatal("unexpected counts or total", r)
	}
	if s := r.Summary[0]; s.Status != "matched" || s.RowCount != 2 || s.AmountCNY == nil || *s.AmountCNY != r.TotalCNY || s.Plan != "agy/pro" || s.PlatformAccountID != "11" {
		t.Fatal("incorrect matched account", s)
	}
	if r.Summary[1].Status != "matched" || r.Summary[2].Status != "no_bills" || r.Summary[2].AmountCNY == nil || *r.Summary[2].AmountCNY != "0.00" {
		t.Fatal("zero-valued and missing rows were conflated")
	}
	for _, s := range r.Summary[3:] {
		if s.Status != "needs_review" || s.AmountCNY != nil || s.RowCount != 0 || s.Reason == "" {
			t.Fatal("invalid identity contributed a charge", s)
		}
	}
	if d := r.Details[0]; len(d) != 10 || d[0] != first.Username || d[1] != first.Account || d[2] != "11" || d[3] != "2026-12-11 05:14:15" || d[4] != "=xxxxx" || d[5] != row[3] || d[9] != row[7] {
		t.Fatal("incorrect detail", d)
	}
	if r.Details[1][0] != accounts[2].Username || r.Details[1][3] != "—" || r.Details[2][9] != "0.20" {
		t.Fatal("supplier order or owner lost", r.Details)
	}
	payload, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"other@example.com", "wrong@example.com", "private", "other-model", "bad-model", "温州润晨", "99999"} {
		if strings.Contains(string(payload), forbidden) {
			t.Fatal("unexpected data in filtered result", forbidden)
		}
	}
	artifact, err := billing.AGYWorkbook(r)
	if err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(bytes.NewReader(artifact))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, sheet := range []string{"Account summary", "Bill details", "Needs review"} {
		if title, err := f.GetCellValue(sheet, "A1"); err != nil || title != "AGY bill export" {
			t.Fatal("incorrect AGY title", sheet, title, err)
		}
	}
	if formula, err := f.GetCellFormula("Bill details", "E7"); err != nil || formula != "" {
		t.Fatal("model name became a formula", formula, err)
	}
	if tokens, err := f.GetCellValue("Bill details", "F7"); err != nil || tokens != row[3] {
		t.Fatal("token precision lost in Excel", tokens, err)
	}
}

func TestAGYBillExportIncludesUsageAndFlagsEmailMismatchOnce(t *testing.T) {
	accounts := []billing.Account{
		{LocalAccountID: "1", Username: "owner@example.com", Account: "one@example.com", PlatformAccountID: "11"},
		{LocalAccountID: "2", Username: "member@example.com", Account: "one@example.com", PlatformAccountID: "22"},
	}
	raw := workbook(t,
		line("one@example.com", "11", "gemini", "1.00"),
		line("private@example.com", "11", "gemini", "0.125"),
		line("", "11", "second", "2.00"),
		line("one@example.com", "22", "gemini", "4.00"),
		line("one@example.com", "33", "unrelated", "999.00"),
	)
	r, err := Filter(raw, accounts)
	if err != nil || len(r.Summary) != 2 || len(r.Review) != 1 || len(r.Details) != 4 || r.TotalCNY != "7.125" {
		t.Fatal("unexpected counts or total", r, err)
	}
	s := r.Summary[0]
	if s.Status != "needs_review" || s.RowCount != 3 || s.AmountCNY == nil || *s.AmountCNY != "3.125" || s.Reason != billing.EmailMismatchReason || r.Review[0].Reason != s.Reason {
		t.Fatal("email discrepancy lost its warning or charges", s, r.Review)
	}
	if second := r.Summary[1]; second.Status != "matched" || second.RowCount != 1 || second.AmountCNY == nil || *second.AmountCNY != "4.00" {
		t.Fatal("other ID with same email was affected", second)
	}
	for _, d := range r.Details[:3] {
		if d[0] != accounts[0].Username || d[1] != accounts[0].Account || d[2] != "11" || d[5] != "10" || d[6] != "20" || d[7] != "30" || d[8] != "40" {
			t.Fatal("incorrect account or token counts", d)
		}
	}
	if payload, err := json.Marshal(r); err != nil || bytes.Contains(payload, []byte("private@example.com")) {
		t.Fatal("supplier email exposed in report", err)
	}
	artifact, err := billing.AGYWorkbook(r)
	if err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(bytes.NewReader(artifact), excelize.Options{RawCellValue: true})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, tc := range []struct{ sheet, cell, want string }{
		{"Account summary", "G7", "3.125"},
		{"Account summary", "H7", "needs_review"},
		{"Account summary", "G10", "7.125"},
		{"Bill details", "B8", accounts[0].Account},
		{"Needs review", "D7", billing.EmailMismatchReason},
	} {
		if got, err := f.GetCellValue(tc.sheet, tc.cell); err != nil || got != tc.want {
			t.Fatalf("%s %s: got %q, want %q, err %v", tc.sheet, tc.cell, got, tc.want, err)
		}
	}
}

func TestAGYBillExportIncludesZeroCostWithMissingSupplierEmail(t *testing.T) {
	accounts := []billing.Account{{LocalAccountID: "1", Account: "one@example.com", PlatformAccountID: "11"}}
	r, err := Filter(workbook(t, line("", "11", "gemini", "0")), accounts)
	if err != nil || len(r.Summary) != 1 || len(r.Review) != 1 || len(r.Details) != 1 || r.TotalCNY != "0.00" {
		t.Fatal("zero-cost usage lost its warning or detail", r, err)
	}
	s := r.Summary[0]
	if s.Status != "needs_review" || s.RowCount != 1 || s.AmountCNY == nil || *s.AmountCNY != "0.00" || s.Reason != billing.EmailMismatchReason || r.Details[0][5] != "10" {
		t.Fatal("zero-cost usage treated as a blocked account", r)
	}
}

func TestAGYBillExportRejectsInvalidRowsWithoutPartialResult(t *testing.T) {
	accounts := []billing.Account{{LocalAccountID: "1", Account: "one@example.com", PlatformAccountID: "11"}}
	data := workbook(t, line("one@example.com", "11", "gemini", "1.00"), line("private@example.com", "11", "gemini", "-1"))
	report, err := Filter(data, accounts)
	if !errors.Is(err, ErrFormat) || len(report.Details) != 0 || len(report.Summary) != 0 {
		t.Fatal("malformed bill produced a partial result", report, err)
	}
}

func TestAGYBillExportCacheMasksOnlyAfterGrouping(t *testing.T) {
	accounts := []billing.Account{{LocalAccountID: "1", Account: "one@example.com", Plan: "agy/pro"}}
	row := billing.StoredUsageRow{LocalAccountID: "1", DailyRow: billing.DailyRow{Model: "温州润晨-test", InputTokens: "9007199254740993", OutputTokens: "2", CacheReadTokens: "3", CacheWriteTokens: "4", CostCNY: "0.10000001"}}
	other := row
	other.Model = "xxxxx-test"
	rows := []billing.StoredUsageRow{row, row, other}
	rows[0].EmailMismatch = true
	rows[1].EmailMismatch = true
	report, err := StoredUsageReport(accounts, rows)
	if err != nil || len(report.Details) != 2 || report.TotalCNY != "0.30000003" {
		t.Fatal("incorrect cache report", report, err)
	}
	if len(report.Review) != 1 || report.Review[0].Reason != billing.EmailMismatchReason || len(report.Summary) != 1 || report.Summary[0].Status != "needs_review" || report.Summary[0].AmountCNY == nil || *report.Summary[0].AmountCNY != report.TotalCNY {
		t.Fatal("cached usage lost its warning or charges", report)
	}
	for _, d := range report.Details {
		if d[4] != "xxxxx-test" {
			t.Fatal("unexpected cached label", d)
		}
	}
	if rows[0].Model != row.Model || report.Details[1][5] != "18014398509481986" {
		t.Fatal("modified the saved input or lost token precision")
	}
}
