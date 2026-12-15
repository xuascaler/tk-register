// Package agybilling parses AGY supplier bills for daily collection and exports.
// Supplier amounts are already CNY yuan; cumulative usage is never a fallback.
package agybilling

import (
	"archive/zip"
	"bytes"
	"errors"
	"math/big"
	"regexp"
	"sort"
	"strings"

	"github.com/xuri/excelize/v2"
)

const MaxRows = 50000
const maxInputBytes = 16 << 20
const maxUnzippedBytes = 64 << 20

var ErrFormat = errors.New("The AGY supplier bill export has an unsupported format. Saved daily data is retained.")
var sourceColumns = []string{"邮箱", "平台账号ID", "模型", "输入Token", "输出Token", "缓存读Token", "缓存写Token", "消费(人民币/元)", "备注"}
var idPattern = regexp.MustCompile(`^[0-9]{1,18}$`)
var integerPattern = regexp.MustCompile(`^[0-9]{1,30}$`)
var decimalPattern = regexp.MustCompile(`^[0-9]{1,22}(\.[0-9]{1,8})?$`)

type Account struct {
	LocalAccountID, Account, Plan, IdentityKey, PlatformAccountID string
}

type DailyRow struct {
	Model            string `json:"model"`
	InputTokens      string `json:"input_tokens"`
	OutputTokens     string `json:"output_tokens"`
	CacheReadTokens  string `json:"cache_read_tokens"`
	CacheWriteTokens string `json:"cache_write_tokens"`
	CostCNY          string `json:"cost_cny"`
}

// Account and platform ID capture the input mapping for a second identity check
// when the collection result is committed. A changed mapping cannot receive it.
type DailyAccount struct {
	LocalAccountID, IdentityKey, Account, PlatformAccountID, Error string
	EmailMismatch                                                  bool
	Rows                                                           []DailyRow
}

func normalized(value string) string { return strings.ToLower(strings.TrimSpace(value)) }
func validID(value string) bool {
	return idPattern.MatchString(value) && strings.TrimLeft(value, "0") != ""
}

func amount(value *big.Rat) string {
	s := strings.TrimRight(value.FloatString(8), "0")
	if strings.HasSuffix(s, ".") {
		return s + "00"
	}
	if len(s)-strings.LastIndex(s, ".") == 2 {
		return s + "0"
	}
	return s
}

func (row *DailyRow) add(other DailyRow) error {
	for _, counter := range []struct {
		dst *string
		src string
	}{
		{&row.InputTokens, other.InputTokens}, {&row.OutputTokens, other.OutputTokens},
		{&row.CacheReadTokens, other.CacheReadTokens}, {&row.CacheWriteTokens, other.CacheWriteTokens},
	} {
		value, ok := new(big.Int).SetString(counter.src, 10)
		if !ok || value.Sign() < 0 {
			return ErrFormat
		}
		total, _ := new(big.Int).SetString(*counter.dst, 10)
		*counter.dst = total.Add(total, value).String()
		if len(*counter.dst) > 30 {
			return ErrFormat
		}
	}
	value, ok := new(big.Rat).SetString(other.CostCNY)
	if !ok || value.Sign() < 0 {
		return ErrFormat
	}
	total, _ := new(big.Rat).SetString(row.CostCNY)
	row.CostCNY = amount(total.Add(total, value))
	if !decimalPattern.MatchString(row.CostCNY) {
		return ErrFormat
	}
	return nil
}

// Daily accepts a complete single-day workbook. Only a unique platform ID
// assigns usage. A differing email flags the account without losing its rows.
// A verified target absent from a valid workbook has a known empty bill.
func Daily(data []byte, accounts []Account) ([]DailyAccount, error) {
	grouped := make([]map[string]*DailyRow, len(accounts))
	matches, err := readBills(data, accounts, func(i int, line DailyRow) error {
		if grouped[i] == nil {
			grouped[i] = map[string]*DailyRow{}
		}
		row := grouped[i][line.Model]
		if row == nil {
			row = &DailyRow{Model: line.Model, InputTokens: "0", OutputTokens: "0", CacheReadTokens: "0", CacheWriteTokens: "0", CostCNY: "0"}
			grouped[i][line.Model] = row
		}
		return row.add(line)
	})
	if err != nil {
		return nil, err
	}
	out := make([]DailyAccount, 0, len(matches))
	for _, match := range matches {
		result := DailyAccount{
			LocalAccountID: match.target.LocalAccountID, IdentityKey: match.target.IdentityKey,
			Account: match.target.Account, PlatformAccountID: match.target.PlatformAccountID,
			Error: match.issue, EmailMismatch: match.emailMismatch, Rows: []DailyRow{},
		}
		for _, row := range grouped[match.input] {
			result.Rows = append(result.Rows, *row)
		}
		sort.Slice(result.Rows, func(a, b int) bool { return result.Rows[a].Model < result.Rows[b].Model })
		out = append(out, result)
	}
	return out, nil
}

type billMatch struct {
	target        Account
	input         int
	issue         string
	emailMismatch bool
}

// readBills checks local ID ownership before passing matched rows in supplier
// order to the caller. Each match references the first occurrence in accounts.
func readBills(data []byte, accounts []Account, consume func(int, DailyRow) error) ([]billMatch, error) {
	if len(data) == 0 || len(data) > maxInputBytes {
		return nil, ErrFormat
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(z.File) > 1000 {
		return nil, ErrFormat
	}
	var size uint64
	for _, file := range z.File {
		if file.UncompressedSize64 > maxUnzippedBytes {
			return nil, ErrFormat
		}
		size += file.UncompressedSize64
		if size > maxUnzippedBytes {
			return nil, ErrFormat
		}
	}
	f, err := excelize.OpenReader(bytes.NewReader(data), excelize.Options{RawCellValue: true, UnzipSizeLimit: maxUnzippedBytes, UnzipXMLSizeLimit: maxUnzippedBytes})
	if err != nil {
		return nil, ErrFormat
	}
	defer f.Close()
	sheets := f.GetSheetList()
	if len(sheets) != 1 {
		return nil, ErrFormat
	}
	rows, err := f.Rows(sheets[0])
	if err != nil {
		return nil, ErrFormat
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, ErrFormat
	}
	headers, err := rows.Columns(excelize.Options{RawCellValue: true})
	if err != nil || len(headers) != len(sourceColumns) {
		return nil, ErrFormat
	}
	for i, header := range headers {
		if strings.TrimSpace(header) != sourceColumns[i] {
			return nil, ErrFormat
		}
	}

	out := make([]billMatch, 0, len(accounts))
	idOwners, seen := map[string][]int{}, map[string]bool{}
	for input, account := range accounts {
		key := account.LocalAccountID + ":" + account.IdentityKey
		if account.LocalAccountID != "" && seen[key] {
			continue
		}
		seen[key] = true
		i := len(out)
		account.PlatformAccountID = strings.TrimSpace(account.PlatformAccountID)
		result := billMatch{target: account, input: input}
		if !validID(account.PlatformAccountID) {
			result.issue = "Platform account ID is missing or invalid."
		} else {
			idOwners[account.PlatformAccountID] = append(idOwners[account.PlatformAccountID], i)
		}
		out = append(out, result)
	}
	for _, indices := range idOwners {
		if len(indices) > 1 {
			for _, i := range indices {
				out[i].issue = "Multiple local accounts share this platform account ID."
			}
		}
	}
	for n := 0; rows.Next(); n++ {
		if n >= MaxRows {
			return nil, ErrFormat
		}
		cells, err := rows.Columns(excelize.Options{RawCellValue: true})
		if err != nil || len(cells) > len(sourceColumns) {
			return nil, ErrFormat
		}
		row := make([]string, len(sourceColumns))
		copy(row, cells)
		empty := true
		for _, cell := range row {
			if len(cell) > 2048 {
				return nil, ErrFormat
			}
			if strings.TrimSpace(cell) != "" {
				empty = false
			}
		}
		if empty {
			continue
		}
		label, id := normalized(row[0]), strings.TrimSpace(row[1])
		if (label == "合计" || label == "总计" || label == "total" || label == "grand total") && id == "" {
			continue
		}
		if !validID(id) {
			return nil, ErrFormat
		}
		owners := idOwners[id]
		if len(owners) != 1 {
			continue
		}
		match := &out[owners[0]]
		if label == "" || normalized(match.target.Account) != label {
			match.emailMismatch = true
		}
		model := strings.TrimSpace(row[2])
		if model == "" || len(model) > 254 {
			return nil, ErrFormat
		}
		for c := 3; c <= 6; c++ {
			row[c] = strings.TrimSpace(row[c])
			if !integerPattern.MatchString(row[c]) {
				return nil, ErrFormat
			}
		}
		cost := strings.TrimSpace(row[7])
		if !decimalPattern.MatchString(cost) {
			return nil, ErrFormat
		}
		line := DailyRow{Model: model, InputTokens: row[3], OutputTokens: row[4], CacheReadTokens: row[5], CacheWriteTokens: row[6], CostCNY: cost}
		if err := consume(match.input, line); err != nil {
			return nil, err
		}
	}
	if rows.Error() != nil {
		return nil, ErrFormat
	}
	return out, nil
}
