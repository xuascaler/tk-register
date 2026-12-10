package core

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func resetAllAPITokenScopeMigration(t *testing.T, s *Store) {
	t.Helper()
	if err := s.DB.Where(clause.Eq{Column: "key", Value: apiTokenAllScopesMigration}).Delete(&dataMigration{}).Error; err != nil {
		t.Fatal(err)
	}
}

func allAPITokenScopeRows(t *testing.T, s *Store) []UserAPIToken {
	t.Helper()
	var rows []UserAPIToken
	if err := s.DB.Order("id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestAllAPITokenScopeMigrationUpgradesExistingCredentialsOnOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "all-token-scopes.sqlite")
	s, err := Open("sqlite", path, testKey)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if s != nil {
			s.Close()
		}
	})
	ctx := context.Background()
	raw := map[string]string{}
	owners := map[string]uint64{}
	past := time.Now().UTC().Add(-time.Hour)
	for name, scope := range map[string]string{
		"empty": "", "read": AccountsReadScope, "claude": ClaudeSubmitScope,
		"agy": AGYSubmitScope, "unknown": "future:read", "complete": allAPITokenScopesV1,
		"revoked": ClaudeSubmitScope, "expired": AccountsReadScope, "inactive": "",
	} {
		user := tokenUser(t, s, name+"-all-scopes@example.com")
		result, err := s.GenerateAPIToken(ctx, user.ID)
		if err != nil {
			t.Fatal(err)
		}
		raw[name], owners[name] = result.PlaintextToken, user.ID
		updates := map[string]any{"scope": scope, "revision": 8, "use_count": 9, "created_at": past, "updated_at": past, "last_used_at": past}
		if name == "revoked" {
			updates["revoked_at"] = past
		}
		if name == "expired" {
			updates["expires_at"] = past
		}
		if err := s.DB.Model(&UserAPIToken{}).Where("id = ?", result.Token.ID).UpdateColumns(updates).Error; err != nil {
			t.Fatal(err)
		}
		if name == "inactive" {
			if err := s.DB.Model(&User{}).Where("id = ?", user.ID).UpdateColumn("status", "disabled").Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	before := allAPITokenScopeRows(t, s)
	resetAllAPITokenScopeMigration(t, s)
	for i := 0; i < 2; i++ {
		s.Close()
		s, err = Open("sqlite", path, testKey)
		if err != nil {
			t.Fatal(err)
		}
		after := allAPITokenScopeRows(t, s)
		if len(after) != len(before) {
			t.Fatal("migration changed token count")
		}
		for j, token := range after {
			for _, required := range strings.Fields(allAPITokenScopesV1) {
				if !apiTokenHasScope(token.Scope, required) {
					t.Fatal("existing token missing permission", required)
				}
			}
			if before[j].Scope == "future:read" && !strings.Contains(token.Scope, "future:read") {
				t.Fatal("migration dropped an unknown scope")
			}
			token.Scope = before[j].Scope
			if !reflect.DeepEqual(token, before[j]) {
				t.Fatal("migration changed token credentials, validity or metadata")
			}
		}
	}
	for name, credential := range raw {
		for _, required := range strings.Fields(allAPITokenScopesV1) {
			user, token, err := s.AuthenticateAPITokenForScope(ctx, credential, required)
			if name == "revoked" || name == "expired" || name == "inactive" {
				if !errors.Is(err, ErrInvalidAPIToken) {
					t.Fatal("migration revived invalid credential", name, err)
				}
			} else if err != nil || user.ID != owners[name] || token.UserID != owners[name] {
				t.Fatal("old credential failed or changed owner", name, required, err)
			}
		}
	}
	// A durable marker makes the upgrade one-time, even after a later explicit restriction.
	if err := s.DB.Model(&UserAPIToken{}).Where("user_id = ?", owners["read"]).UpdateColumn("scope", AccountsReadScope).Error; err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open("sqlite", path, testKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AuthenticateAPITokenForScope(ctx, raw["read"], AGYSubmitScope); !errors.Is(err, ErrAPITokenScope) {
		t.Fatal("restart reran a completed migration", err)
	}
}

func TestAllAPITokenScopeMigrationRollsBackPartialWritesAndRetries(t *testing.T) {
	s := testStore(t)
	for _, name := range []string{"first", "second"} {
		user := tokenUser(t, s, name+"-all-scopes-rollback@example.com")
		if _, err := s.GenerateAPIToken(context.Background(), user.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.DB.Model(&UserAPIToken{}).Where("user_id = ?", user.ID).UpdateColumn("scope", "").Error; err != nil {
			t.Fatal(err)
		}
	}
	before := allAPITokenScopeRows(t, s)
	resetAllAPITokenScopeMigration(t, s)
	var writes int
	const callback = "test:fail_second_all_scope_write"
	if err := s.DB.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "user_api_tokens" {
			writes++
			if writes == 2 {
				tx.AddError(errors.New("simulated second token write failure"))
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	err := s.migrateAPITokenAllScopes()
	if removeErr := s.DB.Callback().Update().Remove(callback); removeErr != nil {
		t.Fatal(removeErr)
	}
	if err == nil || writes != 2 {
		t.Fatal("expected failure after a partial write", err, writes)
	}
	if !reflect.DeepEqual(allAPITokenScopeRows(t, s), before) {
		t.Fatal("failed migration partially changed tokens")
	}
	var count int64
	if err := s.DB.Model(&dataMigration{}).Where(clause.Eq{Column: "key", Value: apiTokenAllScopesMigration}).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("failed migration committed its claim", err, count)
	}
	if err := s.migrateAPITokenAllScopes(); err != nil {
		t.Fatal("migration could not retry", err)
	}
	for _, token := range allAPITokenScopeRows(t, s) {
		if token.Scope != allAPITokenScopesV1 {
			t.Fatal("retry left permissions incomplete")
		}
	}
}

func TestAllAPITokenScopeMigrationPreservesUnknownScopesWithinLimit(t *testing.T) {
	s := testStore(t)
	user := tokenUser(t, s, "all-scopes-limit@example.com")
	if _, err := s.GenerateAPIToken(context.Background(), user.ID); err != nil {
		t.Fatal(err)
	}
	unknown := strings.Repeat("x", 128-len(allAPITokenScopesV1))
	if err := s.DB.Model(&UserAPIToken{}).Where("user_id = ?", user.ID).UpdateColumn("scope", unknown).Error; err != nil {
		t.Fatal(err)
	}
	resetAllAPITokenScopeMigration(t, s)
	if err := s.migrateAPITokenAllScopes(); err == nil {
		t.Fatal("migration accepted oversized permissions")
	}
	rows := allAPITokenScopeRows(t, s)
	if rows[0].Scope != unknown {
		t.Fatal("oversized scopes were truncated")
	}
	var count int64
	if err := s.DB.Model(&dataMigration{}).Where(clause.Eq{Column: "key", Value: apiTokenAllScopesMigration}).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("oversized permissions committed migration marker", err, count)
	}
	unknown = unknown[:len(unknown)-1]
	if err := s.DB.Model(&UserAPIToken{}).Where("user_id = ?", user.ID).UpdateColumn("scope", unknown).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.migrateAPITokenAllScopes(); err != nil {
		t.Fatal("valid boundary could not retry", err)
	}
	rows = allAPITokenScopeRows(t, s)
	if rows[0].Scope != unknown+" "+allAPITokenScopesV1 || len(rows[0].Scope) != 128 {
		t.Fatal("migration did not preserve unknown permission at column boundary")
	}
}

func TestAllAPITokenScopeMigrationConcurrentStartsUpdateOnce(t *testing.T) {
	s := testStore(t)
	user := tokenUser(t, s, "all-scopes-concurrent@example.com")
	if _, err := s.GenerateAPIToken(context.Background(), user.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Model(&UserAPIToken{}).Where("user_id = ?", user.ID).UpdateColumn("scope", "").Error; err != nil {
		t.Fatal(err)
	}
	resetAllAPITokenScopeMigration(t, s)
	var updates atomic.Int32
	const callback = "test:count_all_scope_writes"
	if err := s.DB.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "user_api_tokens" {
			updates.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer s.DB.Callback().Update().Remove(callback)
	var wg sync.WaitGroup
	failures := make(chan error, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); failures <- s.migrateAPITokenAllScopes() }()
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	if updates.Load() != 1 {
		t.Fatal("concurrent startup repeated the migration", updates.Load())
	}
	rows := allAPITokenScopeRows(t, s)
	if rows[0].Scope != allAPITokenScopesV1 {
		t.Fatal("concurrent migration lost permissions")
	}
}
