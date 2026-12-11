package core

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm/clause"
)

func TestAGYAccountEditTokenMigrationPreservesExistingCredentials(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agy-edit-permissions.sqlite")
	s, err := Open("sqlite", path, testKey)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ctx := context.Background()
	raw := map[string]string{}
	past := time.Now().UTC().Add(-time.Hour)
	for _, kind := range []string{"active", "revoked", "expired", "disabled"} {
		user := tokenUser(t, s, kind+"-agy-edit@example.com")
		result, err := s.GenerateAPIToken(ctx, user.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(result.Token.Scopes, " "), AGYAccountEditScope) {
			t.Fatal("new token does not grant AGY edit")
		}
		raw[kind] = result.PlaintextToken
		updates := map[string]any{"scope": allAPITokenScopesV1 + " future:read", "revision": 7, "use_count": 12, "updated_at": past, "last_used_at": past}
		if kind == "revoked" {
			updates["revoked_at"] = past
		}
		if kind == "expired" {
			updates["expires_at"] = past
		}
		if err := s.DB.Model(&UserAPIToken{}).Where("user_id = ?", user.ID).UpdateColumns(updates).Error; err != nil {
			t.Fatal(err)
		}
		if kind == "disabled" {
			if err := s.DB.Model(&User{}).Where("id = ?", user.ID).UpdateColumn("status", "disabled").Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	before := allAPITokenScopeRows(t, s)
	if err := s.DB.Where(clause.Eq{Column: "key", Value: agyAccountEditTokenScopeMigration}).Delete(&dataMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open("sqlite", path, testKey)
	if err != nil {
		t.Fatal(err)
	}
	after := allAPITokenScopeRows(t, s)
	for i, token := range after {
		if token.Scope != before[i].Scope+" "+AGYAccountEditScope {
			t.Fatal("migration dropped old permissions or added unrelated scopes")
		}
		token.Scope = before[i].Scope
		if !reflect.DeepEqual(token, before[i]) {
			t.Fatal("migration changed token identity, revision, validity or timestamps")
		}
	}
	for kind, credential := range raw {
		_, _, err := s.AuthenticateAPITokenForScope(ctx, credential, AGYAccountEditScope)
		if kind == "active" && err != nil {
			t.Fatal("existing active token cannot edit", err)
		}
		if kind != "active" && !errors.Is(err, ErrInvalidAPIToken) {
			t.Fatal("migration revived an invalid token", kind, err)
		}
	}
	// Later restrictions are not silently overwritten by a process restart.
	if err := s.DB.Model(&UserAPIToken{}).Where("id = ?", before[0].ID).UpdateColumn("scope", AccountsReadScope).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.migrateAGYAccountEditTokenScope(); err != nil {
		t.Fatal(err)
	}
	var unchanged UserAPIToken
	if err := s.DB.First(&unchanged, before[0].ID).Error; err != nil || unchanged.Scope != AccountsReadScope {
		t.Fatal("completed migration reran", err)
	}
}

func TestAGYAccountEditTokenMigrationRollsBackOnOversizedScope(t *testing.T) {
	s := testStore(t)
	for i, scope := range []string{allAPITokenScopesV1, strings.Repeat("x", 128)} {
		user := tokenUser(t, s, []string{"first-edit@example.com", "second-edit@example.com"}[i])
		if _, err := s.GenerateAPIToken(context.Background(), user.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.DB.Model(&UserAPIToken{}).Where("user_id = ?", user.ID).UpdateColumn("scope", scope).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DB.Where(clause.Eq{Column: "key", Value: agyAccountEditTokenScopeMigration}).Delete(&dataMigration{}).Error; err != nil {
		t.Fatal(err)
	}
	before := allAPITokenScopeRows(t, s)
	if err := s.migrateAGYAccountEditTokenScope(); err == nil {
		t.Fatal("oversized scope was silently truncated")
	}
	if !reflect.DeepEqual(before, allAPITokenScopeRows(t, s)) {
		t.Fatal("failed migration committed a partial token update")
	}
	var count int64
	if err := s.DB.Model(&dataMigration{}).Where(clause.Eq{Column: "key", Value: agyAccountEditTokenScopeMigration}).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("failed migration committed its marker", err)
	}
}
