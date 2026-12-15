package agybilling

import (
	"errors"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

func workbook(t *testing.T, lines ...[]string) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer f.Close()
	all := append([][]string{sourceColumns}, lines...)
	for r, values := range all {
		for c, value := range values {
			cell, _ := excelize.CoordinatesToCellName(c+1, r+1)
			if err := f.SetCellStr("Sheet1", cell, value); err != nil {
				t.Fatal(err)
			}
		}
	}
	b, err := f.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func line(email, id, model, cost string) []string {
	return []string{email, id, model, "10", "20", "30", "40", cost, ""}
}

func TestAGYDailyGroupsExactTokensAndCNYWithoutConversion(t *testing.T) {
	a := line("  One@Example.COM ", "41169", "gemini-4-carbon", "0.10000001")
	a[3] = "9007199254740993"
	b := line("one@example.com", "41169", "gemini-4-carbon", "0.2")
	b[3] = "7"
	accounts := []Account{{LocalAccountID: "1", IdentityKey: "first", Account: "one@example.com", PlatformAccountID: "41169"}, {LocalAccountID: "2", IdentityKey: "second", Account: "empty@example.com", PlatformAccountID: "41200"}, {LocalAccountID: "3", IdentityKey: "third", Account: "missing@example.com"}}
	rows, err := Daily(workbook(t, a, b, line("one@example.com", "41169", "gemini-4-neon", "1500.25"), line("outsider@example.com", "999", "claude-model", "100000")), accounts)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || len(rows[0].Rows) != 2 {
		t.Fatalf("unexpected accounts: %+v", rows)
	}
	r := rows[0].Rows[0]
	if r.InputTokens != "9007199254741000" || r.CostCNY != "0.30000001" || r.CacheWriteTokens != "80" || rows[0].Rows[1].CostCNY != "1500.25" {
		t.Fatalf("lost precision or converted yuan: %+v", rows[0].Rows)
	}
	if rows[0].PlatformAccountID != "41169" || rows[0].Account != "one@example.com" || rows[0].EmailMismatch {
		t.Fatal("immutable mapping missing")
	}
	if rows[1].Error != "" || len(rows[1].Rows) != 0 || rows[2].Error == "" {
		t.Fatal("missing identity became a valid zero day")
	}
}

func TestAGYDailyIsolatesMappingConflicts(t *testing.T) {
	accounts := []Account{
		{LocalAccountID: "1", IdentityKey: "a", Account: "one@example.com", PlatformAccountID: "41169"},
		{LocalAccountID: "2", IdentityKey: "b", Account: "two@example.com", PlatformAccountID: "41200"},
		{LocalAccountID: "3", IdentityKey: "c", Account: "two@example.com", PlatformAccountID: "41300"},
	}
	rows, err := Daily(workbook(t,
		line("two@example.com", "41169", "gemini", "9"),
		line("one@example.com", "41169", "gemini", "0.00000001"),
		line("two@example.com", "41200", "gemini", "12.34"),
		line("two@example.com", "41400", "gemini", "999"),
	), accounts)
	if err != nil || len(rows) != 3 || rows[0].Error != "" || !rows[0].EmailMismatch || rows[0].Account != accounts[0].Account || len(rows[0].Rows) != 1 {
		t.Fatal("expected a non-blocking email warning", rows, err)
	}
	want := DailyRow{Model: "gemini", InputTokens: "20", OutputTokens: "40", CacheReadTokens: "60", CacheWriteTokens: "80", CostCNY: "9.00000001"}
	if rows[0].Rows[0] != want {
		t.Fatal("email warning changed usage", rows[0])
	}
	if rows[1].Error != "" || rows[1].EmailMismatch || len(rows[1].Rows) != 1 || rows[1].Rows[0].CostCNY != "12.34" || rows[2].Error != "" || rows[2].EmailMismatch || len(rows[2].Rows) != 0 {
		t.Fatal("same email with other IDs affected unrelated accounts", rows)
	}
	accounts = append(accounts, accounts[1])
	rows, err = Daily(workbook(t, line("two@example.com", "41200", "gemini", "12.34")), accounts)
	if err != nil || len(rows) != 3 || rows[1].Rows[0].CostCNY != "12.34" {
		t.Fatal("duplicate local target counted twice", rows, err)
	}
	accounts = append(accounts, Account{LocalAccountID: "4", IdentityKey: "d", Account: "other@example.com", PlatformAccountID: "41200"})
	rows, err = Daily(workbook(t, line("two@example.com", "41200", "gemini", "12.34")), accounts)
	if err != nil || len(rows) != 4 || rows[1].Error == "" || rows[3].Error == "" || len(rows[1].Rows) != 0 || len(rows[3].Rows) != 0 {
		t.Fatal("ambiguous local mapping accepted", rows, err)
	}
}

func TestAGYDailyMissingSupplierEmailIsWarning(t *testing.T) {
	accounts := []Account{{LocalAccountID: "1", Account: "one@example.com", PlatformAccountID: "41169"}}
	rows, err := Daily(workbook(t, line("", "41169", "gemini", "0.25")), accounts)
	if err != nil || len(rows) != 1 || rows[0].Error != "" || !rows[0].EmailMismatch || len(rows[0].Rows) != 1 || rows[0].Rows[0].CostCNY != "0.25" {
		t.Fatal("missing supplier email lost usage or warning", rows, err)
	}
}

func TestAGYDailyRejectsUnsupportedContract(t *testing.T) {
	accounts := []Account{{LocalAccountID: "1", IdentityKey: "a", Account: "one@example.com", PlatformAccountID: "41169"}}
	for _, raw := range [][]byte{[]byte("not a workbook"), workbook(t, []string{"one@example.com", "not-an-id"}), workbook(t, line("different@example.com", "41169", "gemini", "-1"))} {
		if _, err := Daily(raw, accounts); !errors.Is(err, ErrFormat) {
			t.Fatal("invalid workbook accepted", err)
		}
	}
	for _, tc := range []struct {
		col   int
		value string
	}{{3, "-1"}, {4, "1.2"}, {7, "1e6"}, {7, "0.123456789"}, {2, strings.Repeat("x", 255)}} {
		row := line("one@example.com", "41169", "gemini", "1")
		row[tc.col] = tc.value
		if _, err := Daily(workbook(t, row), accounts); !errors.Is(err, ErrFormat) {
			t.Fatal("invalid selected value accepted", tc, err)
		}
	}
	rows, err := Daily(workbook(t), accounts)
	if err != nil || len(rows) != 1 || len(rows[0].Rows) != 0 || rows[0].Error != "" {
		t.Fatal("valid empty workbook was not a known empty day", rows, err)
	}
}
