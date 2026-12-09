package core

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const agyAuthJSONScopeMigration = "api_token_agy_auth_json_update_v1"

// Existing AGY submit tokens gain own-account credential updates once. Tokens
// restricted to Claude or reads are unaffected, as are subsequent scope edits.
func (s *Store) migrateAGYAuthJSONScope() error {
	if err := s.DB.AutoMigrate(&dataMigration{}); err != nil {
		return err
	}
	claim := make([]byte, 16)
	if _, err := rand.Read(claim); err != nil {
		return err
	}
	marker := dataMigration{Key: agyAuthJSONScopeMigration, ClaimID: hex.EncodeToString(claim), AppliedAt: time.Now().UTC()}
	return s.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&marker).Error; err != nil {
			return err
		}
		var stored dataMigration
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where(clause.Eq{Column: "key", Value: marker.Key}).First(&stored).Error; err != nil {
			return err
		}
		if stored.ClaimID != marker.ClaimID {
			return nil
		}
		var tokens []UserAPIToken
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "scope").Find(&tokens).Error; err != nil {
			return err
		}
		for _, token := range tokens {
			if !apiTokenHasScope(token.Scope, AGYSubmitScope) || apiTokenHasScope(token.Scope, AGYAuthJSONUpdateScope) {
				continue
			}
			scope := strings.TrimSpace(token.Scope) + " " + AGYAuthJSONUpdateScope
			if len(scope) > 128 {
				return errors.New("API token permissions exceed stored column size")
			}
			if err := tx.Model(&UserAPIToken{}).Where("id = ?", token.ID).UpdateColumn("scope", scope).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
