// Package agybilling parses AGY daily bills independently of Claude billing.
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

// Daily accepts a complete single-day workbook. Rows from unrelated accounts
// are ignored; conflicting IDs/emails invalidate only the affected targets.
// A verified target absent from a valid workbook has a known empty bill.
func Daily(data []byte, accounts []Account) ([]DailyAccount, error) {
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

	out := make([]DailyAccount, 0, len(accounts))
	idOwners, emailOwners, seen := map[string][]int{}, map[string][]int{}, map[string]bool{}
	for _, account := range accounts {
		key := account.LocalAccountID + ":" + account.IdentityKey
		if seen[key] {
			continue
		}
		seen[key] = true
		i := len(out)
		result := DailyAccount{LocalAccountID: account.LocalAccountID, IdentityKey: account.IdentityKey, Account: account.Account, PlatformAccountID: strings.TrimSpace(account.PlatformAccountID), Rows: []DailyRow{}}
		if !validID(result.PlatformAccountID) {
			result.Error = "Platform account ID is missing or invalid."
		}
		if normalized(account.Account) == "" {
			result.Error = "The saved account email is missing."
		}
		out = append(out, result)
		if validID(result.PlatformAccountID) {
			idOwners[result.PlatformAccountID] = append(idOwners[result.PlatformAccountID], i)
		}
		emailOwners[normalized(account.Account)] = append(emailOwners[normalized(account.Account)], i)
	}
	for _, indices := range idOwners {
		if len(indices) > 1 {
			for _, i := range indices {
				out[i].Error = "Multiple local accounts share this platform account ID."
			}
		}
	}
	for _, indices := range emailOwners {
		if len(indices) > 1 {
			for _, i := range indices {
				out[i].Error = "Multiple local account records share this email."
			}
		}
	}
	type entry struct {
		cells     []string
		id, email string
	}
	entries := []entry{}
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
		if !validID(id) || label == "" {
			return nil, ErrFormat
		}
		entries = append(entries, entry{row, id, label})
		for _, i := range idOwners[id] {
			if normalized(out[i].Account) != label {
				out[i].Error = "The supplier email does not match the saved platform account ID."
			}
		}
		for _, i := range emailOwners[label] {
			if out[i].PlatformAccountID != id {
				out[i].Error = "The supplier export contains a different platform account ID for this email."
			}
		}
	}
	if rows.Error() != nil {
		return nil, ErrFormat
	}
	grouped := make([]map[string]*DailyRow, len(out))
	for _, e := range entries {
		indices := idOwners[e.id]
		if len(indices) != 1 {
			continue
		}
		i := indices[0]
		if out[i].Error != "" {
			continue
		}
		model := strings.TrimSpace(e.cells[2])
		if model == "" || len(model) > 254 {
			return nil, ErrFormat
		}
		for c := 3; c <= 6; c++ {
			e.cells[c] = strings.TrimSpace(e.cells[c])
			if !integerPattern.MatchString(e.cells[c]) {
				return nil, ErrFormat
			}
		}
		cost := strings.TrimSpace(e.cells[7])
		if !decimalPattern.MatchString(cost) {
			return nil, ErrFormat
		}
		if grouped[i] == nil {
			grouped[i] = map[string]*DailyRow{}
		}
		row := grouped[i][model]
		if row == nil {
			row = &DailyRow{Model: model, InputTokens: "0", OutputTokens: "0", CacheReadTokens: "0", CacheWriteTokens: "0", CostCNY: "0"}
			grouped[i][model] = row
		}
		if err := row.add(DailyRow{InputTokens: e.cells[3], OutputTokens: e.cells[4], CacheReadTokens: e.cells[5], CacheWriteTokens: e.cells[6], CostCNY: cost}); err != nil {
			return nil, err
		}
	}
	for i, models := range grouped {
		if out[i].Error != "" {
			continue
		}
		for _, row := range models {
			out[i].Rows = append(out[i].Rows, *row)
		}
		sort.Slice(out[i].Rows, func(a, b int) bool { return out[i].Rows[a].Model < out[i].Rows[b].Model })
	}
	return out, nil
}
