package core

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"errors"
)

// OpenAGYAuditMaintenance opens the configured store without running migrations,
// seeders, synchronization or any upstream calls. Operators must deploy the audit
// schema before applying a backfill; dry runs can inspect the previous schema.
func OpenAGYAuditMaintenance(driver, dsn, encryptionKey string) (*Store, error) {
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
	return &Store{DB: db, aead: aead, macKey: key[:]}, nil
}
