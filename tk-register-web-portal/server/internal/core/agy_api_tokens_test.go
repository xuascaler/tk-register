package core

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm/clause"
)

func TestAGYAuthJSONScopeMigrationPreservesTokensAndRestrictions(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	past := time.Now().UTC().Add(-time.Hour)
	var before []UserAPIToken
	for name, scope := range map[string]string{
		"agy": AGYSubmitScope, "combined": AGYSubmitScope + " " + AccountsReadScope,
		"claude": ClaudeSubmitScope + " " + ClaudeAuthJSONUpdateScope, "read": AccountsReadScope,
		"empty": "", "already": DefaultAPITokenScope, "revoked": AGYSubmitScope, "expired": AGYSubmitScope,
	} {
		user := tokenUser(t, s, name+"-agy-scope@example.com")
		result, err := s.GenerateAPIToken(ctx, user.ID)
		if err != nil {
			t.Fatal(err)
		}
		updates := map[string]any{"scope": scope, "revision": 8, "use_count": 9, "last_used_at": past}
		if name == "revoked" {
			updates["revoked_at"] = past
		}
		if name == "expired" {
			updates["expires_at"] = past
		}
		if err := s.DB.Model(&UserAPIToken{}).Where("id = ?", result.Token.ID).UpdateColumns(updates).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DB.Order("id").Find(&before).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Where(clause.Eq{Column: "key", Value: agyAuthJSONScopeMigration}).Delete(&dataMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.migrateAGYAuthJSONScope(); err != nil {
			t.Fatal(err)
		}
		var after []UserAPIToken
		if err := s.DB.Order("id").Find(&after).Error; err != nil {
			t.Fatal(err)
		}
		if len(after) != len(before) {
			t.Fatal("changed token count")
		}
		for j, old := range before {
			if apiTokenHasScope(old.Scope, AGYSubmitScope) && !apiTokenHasScope(old.Scope, AGYAuthJSONUpdateScope) {
				old.Scope = strings.TrimSpace(old.Scope) + " " + AGYAuthJSONUpdateScope
			}
			if !reflect.DeepEqual(after[j], old) {
				t.Fatal("migration changed token validity or unrelated permission")
			}
		}
	}
	if err := s.DB.Model(&UserAPIToken{}).Where("id = ?", before[0].ID).UpdateColumn("scope", AGYSubmitScope).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.migrateAGYAuthJSONScope(); err != nil {
		t.Fatal(err)
	}
	var restricted UserAPIToken
	if err := s.DB.First(&restricted, before[0].ID).Error; err != nil || restricted.Scope != AGYSubmitScope {
		t.Fatal("migration overwrote a later permission reduction", err)
	}
}

func TestAGYAuthJSONScopeMigrationRollsBackClaimAndTokenChanges(t *testing.T) {
	s := testStore(t)
	user := tokenUser(t, s, "agy-scope-rollback@example.com")
	if _, err := s.GenerateAPIToken(context.Background(), user.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Model(&UserAPIToken{}).Where("user_id = ?", user.ID).UpdateColumn("scope", AGYSubmitScope).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Where(clause.Eq{Column: "key", Value: agyAuthJSONScopeMigration}).Delete(&dataMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Exec("CREATE TRIGGER reject_agy_scope BEFORE UPDATE OF scope ON user_api_tokens BEGIN SELECT RAISE(ABORT, 'scope write blocked'); END").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.migrateAGYAuthJSONScope(); err == nil {
		t.Fatal("migration ignored token write failure")
	}
	var marker dataMigration
	if err := s.DB.Where(clause.Eq{Column: "key", Value: agyAuthJSONScopeMigration}).First(&marker).Error; !errors.Is(err, ErrNotFound) {
		t.Fatal("failed migration committed claim", err)
	}
	if err := s.DB.Exec("DROP TRIGGER reject_agy_scope").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.migrateAGYAuthJSONScope(); err != nil {
		t.Fatal("failed migration cannot retry", err)
	}
	var token UserAPIToken
	if err := s.DB.Where("user_id = ?", user.ID).First(&token).Error; err != nil || !apiTokenHasScope(token.Scope, AGYAuthJSONUpdateScope) {
		t.Fatal("retry did not grant scope", err)
	}
}
