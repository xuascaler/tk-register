package core

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"errors"
)

// OpenAGYWorker attaches to an already migrated TK database. The web process is
// the only schema owner: starting the independent AGY worker must not migrate,
// seed or reconcile the Claude data model, vendor configuration or membership.
func OpenAGYWorker(driver, dsn, encryptionKey string) (*Store, error) {
	if len(encryptionKey) < 32 {
		return nil, errors.New("TK encryption key must contain at least 32 characters")
	}
	key := sha256.Sum256([]byte(encryptionKey))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	db, err := openDB(driver, dsn)
	if err != nil {
		return nil, err
	}
	store := &Store{DB: db, aead: aead, macKey: key[:]}
	for _, model := range []any{&Setting{}, &AGYSyncedAccount{}, &AGYAccountSnapshot{}, &AGYAccountPostSubmitSyncJob{}, &AGYAccountSyncState{}, &AGYOverviewSummary{}, &AGYOverviewDailySummary{}, &AGYOverviewRefreshRequest{}, &AGYBillExportJob{}, &AGYBillExportUser{}, &AGYBillExportAccount{}} {
		if !db.Migrator().HasTable(model) {
			store.Close()
			return nil, errors.New("AGY account schema is not ready; start the web process first")
		}
	}
	return store, nil
}
