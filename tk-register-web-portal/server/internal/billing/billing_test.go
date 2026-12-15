package billing

import (
	"bytes"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
)

func source(t *testing.T, rows ...[]string) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer f.Close()
	all := append([][]string{sourceColumns}, rows...)
	for i, row := range all {
		for j, v := range row {
			cell, _ := excelize.CoordinatesToCellName(j+1, i+1)
			if e := f.SetCellStr("Sheet1", cell, v); e != nil {
				t.Fatal(e)
			}
		}
	}
	b, e := f.WriteToBuffer()
	if e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}
func bill(email, id, cost string) []string {
	return []string{email, id, "claude-test", "10", "20", "30", "40", cost, "private remark"}
}
func TestFilterExcludesOtherUsersAndGrandTotals(t *testing.T) {
	b, e := os.ReadFile("testdata/claude-bills.xlsx")
	if e != nil {
		t.Fatal(e)
	}
	r, e := Filter(b, []Account{{LocalAccountID: "1", Account: "one@example.com", PlatformAccountID: "15001"}})
	if e != nil {
		t.Fatal(e)
	}
	if r.TotalCNY != "12.34" || len(r.Details) != 1 || len(r.Columns) != 10 || r.Summary[0].Status != "matched" {
		t.Fatalf("unexpected report %+v", r)
	}
	for _, row := range r.Details {
		if strings.Contains(strings.Join(row, ","), "other@example") {
			t.Fatal("cross-owner leak")
		}
	}
}
func TestInvalidIDsAreBlockedAndSameEmailCannotClaimAnotherID(t *testing.T) {
	r, e := Filter(source(t, bill("changed@example.com", "15003", "6")), []Account{
		{Account: "missing@example.com"},
		{Account: "invalid@example.com", PlatformAccountID: "0"},
		{Account: "changed@example.com", PlatformAccountID: "15002"},
		{Account: "empty@example.com", PlatformAccountID: "999"},
	})
	if e != nil {
		t.Fatal(e)
	}
	if len(r.Review) != 2 || len(r.Details) != 0 || r.TotalCNY != "0.00" {
		t.Fatalf("bad conflicts %+v", r)
	}
	for _, s := range r.Summary[:2] {
		if s.AmountCNY != nil || s.Status != "needs_review" {
			t.Fatal("conflict became zero")
		}
	}
	for _, s := range r.Summary[2:] {
		if s.Status != "no_bills" || s.AmountCNY == nil || *s.AmountCNY != "0.00" {
			t.Fatal("no bills not distinguished", s)
		}
	}
}

func TestFilterUsesOnlyPlatformIDAndIncludesMismatchedEmailsOnce(t *testing.T) {
	const email = "shared@example.com"
	const other = "private@example.com"
	a := Account{LocalAccountID: "1", Username: "alice", Account: email, PlatformAccountID: "15001"}
	b := Account{LocalAccountID: "2", Username: "bob", Account: email, PlatformAccountID: "15002"}
	r, err := Filter(source(t,
		bill(email, "15001", "1.25"),
		bill(email, "999", "1000"),
		bill(" SHARED@example.com ", "15002", "3.50"),
		bill(other, "15001", "2.75"),
		bill("", "15001", "0.25"),
	), []Account{a, b, a})
	if err != nil || len(r.Review) != 1 || len(r.Summary) != 2 || len(r.Details) != 4 || r.TotalCNY != "7.75" {
		t.Fatalf("incorrect matching or total: %+v, %v", r, err)
	}
	s := r.Summary[0]
	if s.Status != "needs_review" || s.RowCount != 3 || s.AmountCNY == nil || *s.AmountCNY != "4.25" || s.Reason != EmailMismatchReason ||
		r.Review[0].Reason != EmailMismatchReason || r.Review[0].Username != a.Username || r.Review[0].Account != email ||
		r.Summary[1].Status != "matched" || r.Details[1][0] != b.Username || r.Details[2][0] != a.Username || r.Details[3][1] != email {
		t.Fatalf("wrong warning or local identity: %+v", r)
	}
	if data, err := json.Marshal(r); err != nil || bytes.Contains(data, []byte(other)) || bytes.Contains(data, []byte("private remark")) {
		t.Fatal("unexpected supplier content in report", err)
	}
	data, err := Workbook(r)
	if err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, check := range []struct{ sheet, cell, want string }{
		{"Account summary", "G7", "4.25"}, {"Account summary", "H7", "needs_review"}, {"Account summary", "G10", "7.75"},
		{"Bill details", "B9", email}, {"Bill details", "J9", "2.75"},
		{"Needs review", "B7", email}, {"Needs review", "D7", EmailMismatchReason}, {"Needs review", "B8", ""},
	} {
		if got, err := f.GetCellValue(check.sheet, check.cell); err != nil || got != check.want {
			t.Errorf("%s!%s = %q, want %q, err=%v", check.sheet, check.cell, got, check.want, err)
		}
	}
}

func TestFilterValidatesRowsDespiteEmailMismatch(t *testing.T) {
	a := Account{Account: "one@example.com", PlatformAccountID: "15001"}
	for col, bad := range map[int]string{1: "0", 2: "", 3: "-1", 4: "NaN", 5: "0.5", 6: "-1", 7: "NaN"} {
		row := bill("other@example.com", "15001", "5")
		row[col] = bad
		r, err := Filter(source(t, bill(a.Account, a.PlatformAccountID, "1"), row), []Account{a})
		if err != ErrFormat || len(r.Details) != 0 {
			t.Fatalf("invalid column %d returned partial report: %+v, %v", col, r, err)
		}
	}
}
func TestMoneyExactAndWorkbookLiteralText(t *testing.T) {
	email := "=cmd@example.com"
	r, e := Filter(source(t, bill(email, "15001", "0.10000001"), bill(email, "15001", "0.2")), []Account{{Account: email, PlatformAccountID: "15001"}})
	if e != nil {
		t.Fatal(e)
	}
	if r.TotalCNY != "0.30000001" {
		t.Fatal(r.TotalCNY)
	}
	r.UserEmail = "owner@example.com"
	r.StartDate = "2026-11-01"
	r.EndDate = "2026-11-11"
	out, e := Workbook(r)
	if e != nil {
		t.Fatal(e)
	}
	f, e := excelize.OpenReader(bytes.NewReader(out))
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	formula, _ := f.GetCellFormula("Bill details", "B7")
	got, _ := f.GetCellValue("Bill details", "B7")
	amount, _ := f.GetCellValue("Account summary", "G7", excelize.Options{RawCellValue: true})
	if formula != "" || got != email || amount != "0.30000001" {
		t.Fatalf("literal/numeric mismatch %q %q %q", formula, got, amount)
	}
	if len(f.GetSheetList()) != 3 {
		t.Fatal("missing sheets")
	}
}
func TestUnsupportedOrInvalidSourceFails(t *testing.T) {
	bad := bill("one@example.com", "15001", "NaN")
	if _, e := Filter(source(t, bad), []Account{{Account: "one@example.com", PlatformAccountID: "15001"}}); e == nil {
		t.Fatal("invalid amount accepted")
	}
	if _, e := Filter([]byte("not xlsx"), nil); e == nil {
		t.Fatal("invalid file accepted")
	}
	f := excelize.NewFile()
	_ = f.SetCellStr("Sheet1", "B1", "Changed contract")
	b, _ := f.WriteToBuffer()
	_ = f.Close()
	if _, e := Filter(b.Bytes(), nil); e == nil {
		t.Fatal("unknown columns accepted")
	}
}
func TestDuplicatePlatformMappingExcluded(t *testing.T) {
	r, e := Filter(source(t, bill("one@example.com", "15001", "5")), []Account{{LocalAccountID: "1", Account: "one@example.com", PlatformAccountID: "15001"}, {LocalAccountID: "2", Account: "two@example.com", PlatformAccountID: "15001"}})
	if e != nil {
		t.Fatal(e)
	}
	if len(r.Review) != 2 || len(r.Details) != 0 {
		t.Fatal("ambiguous match")
	}
}

func TestLargeTokenCountersStayExactInWorkbook(t *testing.T) {
	row := bill("one@example.com", "15001", "12.34")
	row[3] = "123456789012345678"
	report, err := Filter(source(t, row), []Account{{Account: "one@example.com", PlatformAccountID: "15001"}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Workbook(report)
	if err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, err := f.GetCellValue("Bill details", "F7", excelize.Options{RawCellValue: true})
	if err != nil || got != row[3] {
		t.Fatalf("token precision lost: %q %v", got, err)
	}
}

func TestSubmissionTimesAreBeijingDatesInBothWorkbookSheets(t *testing.T) {
	submitted, err := time.Parse(time.RFC3339, "2026-11-13T23:15:29-07:00")
	if err != nil {
		t.Fatal(err)
	}
	zero := time.Time{}
	r, err := Filter(source(t,
		bill("one@example.com", "15001", "0.10"),
		bill("one@example.com", "15001", "0.20"),
		bill("legacy@example.com", "15002", "0.30"),
		bill("zero@example.com", "15003", "0.40"),
	), []Account{
		{Account: "one@example.com", PlatformAccountID: "15001", LatestSubmittedAt: &submitted},
		{Account: "legacy@example.com", PlatformAccountID: "15002"},
		{Account: "zero@example.com", PlatformAccountID: "15003", LatestSubmittedAt: &zero},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantTime := "2026-11-14 14:15:29"
	if r.Columns[3] != "Submitted" || r.Details[0][3] != wantTime || r.Details[1][3] != wantTime ||
		r.Details[2][3] != "—" || r.Details[3][3] != "—" || r.TotalCNY != "1.00" {
		t.Fatalf("incorrect timestamp propagation or totals: %+v", r)
	}
	b, err := Workbook(r)
	if err != nil {
		t.Fatal(err)
	}
	f, err := excelize.OpenReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, sheet := range []string{"Account summary", "Bill details"} {
		header, err := f.GetCellValue(sheet, "D6")
		if err != nil || header != "Submitted" {
			t.Fatalf("%s missing Submitted header: %q %v", sheet, header, err)
		}
		formatted, err := f.GetCellValue(sheet, "D7")
		if err != nil || formatted != wantTime {
			t.Fatalf("%s timestamp changed timezone: %q %v", sheet, formatted, err)
		}
		raw, err := f.GetCellValue(sheet, "D7", excelize.Options{RawCellValue: true})
		if err != nil {
			t.Fatal(err)
		}
		serial, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			t.Fatalf("%s should have a sortable Excel date, not text: %q", sheet, raw)
		}
		date, err := excelize.ExcelDateToTime(serial, false)
		if err != nil || date.Format(submittedLayout) != wantTime {
			t.Fatalf("%s wrong Excel date serial: %q %v", sheet, date, err)
		}
	}
	for _, check := range []struct{ sheet, cell, want string }{
		{"Account summary", "D8", "—"}, {"Account summary", "D9", "—"},
		{"Bill details", "D8", wantTime}, {"Bill details", "D9", "—"}, {"Bill details", "D10", "—"},
		{"Bill details", "E7", "claude-test"}, {"Bill details", "F7", "10"},
		{"Bill details", "G7", "20"}, {"Bill details", "H7", "30"}, {"Bill details", "I7", "40"},
		{"Bill details", "J7", "0.10"}, {"Account summary", "G7", "0.30"},
		{"Account summary", "G11", "1.00"},
	} {
		value, err := f.GetCellValue(check.sheet, check.cell)
		if err != nil || value != check.want {
			t.Errorf("%s!%s: got %q want %q: %v", check.sheet, check.cell, value, check.want, err)
		}
	}
}
