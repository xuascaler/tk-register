package core

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"
)

// LookupAGYSyncedAccountForUser reads the exact owner's saved AGY projection.
// Public API tokens do not inherit member visibility or administrator access.
// Reads never reconcile submissions, create accounts/jobs, or contact a supplier.
func (s *Store) LookupAGYSyncedAccountForUser(ctx context.Context, userID uint64, vendorCode, account string) (AccountDTO, error) {
	if userID == 0 {
		return AccountDTO{}, ErrNotFound
	}
	// Reject invalid UTF-8 before normalization can replace malformed bytes.
	if !utf8.ValidString(account) {
		return AccountDTO{}, validationErrorf("enter a valid account name")
	}
	account = NormalizeEmail(account)
	if account == "" || len(account) > 254 || strings.IndexFunc(account, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0 {
		return AccountDTO{}, validationErrorf("enter a valid account name")
	}
	var vendor Vendor
	if err := s.DB.WithContext(ctx).Where("code = ?", vendorCode).First(&vendor).Error; err != nil {
		return AccountDTO{}, err
	}
	key := accountDigest(idString(userID), idString(vendor.ID), account)
	var row AGYSyncedAccount
	if err := s.DB.WithContext(ctx).Where("account_key = ? AND user_id = ? AND vendor_id = ?", key, userID, vendor.ID).First(&row).Error; err != nil {
		return AccountDTO{}, err
	}
	if !strings.HasPrefix(row.Plan, "agy/") {
		return AccountDTO{}, ErrNotFound
	}
	return s.agyAccountDTO(ctx, row)
}
