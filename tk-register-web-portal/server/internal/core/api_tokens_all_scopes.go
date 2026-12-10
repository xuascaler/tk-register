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

const apiTokenAllScopesMigration = "api_token_all_permissions_v1"

// Freeze this migration's permissions independently of future default changes.
const allAPITokenScopesV1 = ClaudeSubmitScope + " " + AccountsReadScope + " " + ClaudeAuthJSONUpdateScope + " " + AGYSubmitScope + " " + AGYAuthJSONUpdateScope

// Grant every existing personal token the same five permissions as new tokens,
// once. Only scope changes: revoked/expired tokens stay invalid and credentials,
// ownership, revisions and timestamps remain intact. Preserve unknown scopes;
// never truncate them to fit the column. The claim and all updates commit together.
func (s *Store) migrateAPITokenAllScopes() error {
	if err := s.DB.AutoMigrate(&dataMigration{}); err != nil {
		return err
	}
	claim := make([]byte, 16)
	if _, err := rand.Read(claim); err != nil {
		return err
	}
	marker := dataMigration{Key: apiTokenAllScopesMigration, ClaimID: hex.EncodeToString(claim), AppliedAt: time.Now().UTC()}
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
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "scope").Order("id").Find(&tokens).Error; err != nil {
			return err
		}
		for _, token := range tokens {
			scope := token.Scope
			for _, required := range strings.Fields(allAPITokenScopesV1) {
				if !apiTokenHasScope(scope, required) {
					scope = strings.TrimSpace(scope + " " + required)
				}
			}
			if len(scope) > 128 {
				return errors.New("API token permissions exceed stored column size")
			}
			if scope == token.Scope {
				continue
			}
			if err := tx.Model(&UserAPIToken{}).Where("id = ?", token.ID).UpdateColumn("scope", scope).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
