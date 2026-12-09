package core

import (
	"regexp"
	"strings"
)

const agyAliasSupplierName = "温州润晨"
const agyAliasSupplierMask = "xxxx"

var agyEscapedSupplierName = regexp.MustCompile(`(?i)(?:温|\\u6e29)(?:州|\\u5dde)(?:润|\\u6da6)(?:晨|\\u6668)`)

// AGYDisplayText masks supplier branding in AGY responses and diagnostics.
// History retains the upstream identity for reconciliation; browser and API
// callers receive the same masked representation, including for old records.
func AGYDisplayText(value string) string {
	value = strings.ReplaceAll(value, agyAliasSupplierName, agyAliasSupplierMask)
	return agyEscapedSupplierName.ReplaceAllString(value, agyAliasSupplierMask)
}

func agyDisplayTextPointer(value *string) *string {
	if value == nil {
		return nil
	}
	masked := AGYDisplayText(*value)
	return &masked
}

func agyDisplayValue(value any) any {
	switch item := value.(type) {
	case string:
		return AGYDisplayText(item)
	case map[string]any:
		masked := make(map[string]any, len(item))
		for key, value := range item {
			masked[AGYDisplayText(key)] = agyDisplayValue(value)
		}
		return masked
	case []any:
		masked := make([]any, len(item))
		for i, value := range item {
			masked[i] = agyDisplayValue(value)
		}
		return masked
	default:
		return value
	}
}
