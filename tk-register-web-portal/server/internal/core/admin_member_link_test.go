package core

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
)

func TestAdminLinkParentSubtreeAuditAndRollback(t *testing.T) {
	s, root, v, protocol := syncFixture(t)
	ctx := context.Background()
	parent := hierarchyChild(t, s, root, "link-parent@example.com")
	child := linkRoot(t, s, "link-child@example.com")
	leaf := hierarchyChild(t, s, child, "link-leaf@example.com")
	operator := linkRoot(t, s, "link-admin@example.com")
	s.DB.Model(&operator).Update("role", "admin")
	sub := syncSubmission(t, s, leaf.ID, v.ID, protocol.ID, "leaf-account@example.com", "claude/cc-pro", "accepted", "123", time.Now())
	beforeParent, _ := s.GetUserByID(ctx, parent.ID)
	beforeRoot, _ := s.GetUserByID(ctx, root.ID)
	beforeChild, _ := s.GetUserByID(ctx, child.ID)
	s.DB.Where("1 = 1").Delete(&OverviewRefreshRequest{})
	if err := s.DB.Callback().Create().Before("gorm:create").Register("test:link_queue_failure", func(tx *gorm.DB) {
		if tx.Statement.Table == "overview_refresh_requests" {
			tx.AddError(errors.New("queue unavailable"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	_, err := s.AdminLinkUserParent(ctx, operator.ID, operator.AuthVersion, child.ID, parent.ID, child.MembershipVersion, parent.MembershipVersion)
	s.DB.Callback().Create().Remove("test:link_queue_failure")
	if err == nil {
		t.Fatal("queue failure ignored")
	}
	saved, _ := s.GetUserByID(ctx, child.ID)
	var audits, links int64
	s.DB.Model(&MemberLinkAudit{}).Where("target_id = ?", child.ID).Count(&audits)
	s.DB.Model(&UserHierarchy{}).Where("ancestor_user_id = ? AND descendant_user_id = ?", parent.ID, child.ID).Count(&links)
	if saved.ParentUserID != nil || saved.MembershipVersion != child.MembershipVersion || audits != 0 || links != 0 {
		t.Fatal("partial relationship persisted")
	}
	result, err := s.AdminLinkUserParent(ctx, operator.ID, operator.AuthVersion, child.ID, parent.ID, child.MembershipVersion, parent.MembershipVersion)
	if err != nil || result.Parent == nil || result.Parent.ID != idString(parent.ID) || result.MembershipVersion != idString(child.MembershipVersion+1) {
		t.Fatal(result, err)
	}
	for _, entry := range []struct {
		viewer, source uint64
		depth          int
	}{{parent.ID, child.ID, 2}, {root.ID, parent.ID, 3}, {child.ID, leaf.ID, 1}} {
		var path UserHierarchy
		if err := s.DB.Where("ancestor_user_id = ? AND descendant_user_id = ?", entry.viewer, leaf.ID).First(&path).Error; err != nil || path.SourceUserID == nil || *path.SourceUserID != entry.source || path.Depth != entry.depth {
			t.Fatal(path, err)
		}
	}
	account, err := s.ListSyncedAccounts(ctx, leaf.ID, 1, "", "")
	if err != nil || account.Total != 1 {
		t.Fatal(account, err)
	}
	aid, _ := ParseBusinessID(account.Items[0].ID)
	visible, err := s.VisibleAccount(ctx, parent.ID, aid)
	if err != nil || visible.CanManage == nil || *visible.CanManage {
		t.Fatal("incorrect view/manage permissions", err)
	}
	saved, _ = s.GetUserByID(ctx, child.ID)
	if saved.PasswordHash != child.PasswordHash || saved.Role != child.Role || saved.AuthVersion != child.AuthVersion || saved.VisibilityVersion != beforeChild.VisibilityVersion {
		t.Fatal("child identity or own scope changed")
	}
	var original Submission
	s.DB.First(&original, sub.ID)
	if original.UserID != leaf.ID {
		t.Fatal("account ownership changed")
	}
	var audit MemberLinkAudit
	s.DB.Where("target_id = ?", child.ID).First(&audit)
	if audit.Action != "link" || audit.ActorID != operator.ID || audit.ParentUserID == nil || *audit.ParentUserID != parent.ID {
		t.Fatal("incorrect actor/parent audit", audit)
	}
	var queue []OverviewRefreshRequest
	s.DB.Order("user_id").Find(&queue)
	if len(queue) != 2 || queue[0].UserID != root.ID || queue[1].UserID != parent.ID || queue[0].VisibilityVersion != beforeRoot.VisibilityVersion+1 || queue[1].VisibilityVersion != beforeParent.VisibilityVersion+1 {
		t.Fatal("incorrect viewer invalidation", queue)
	}
	if _, err := s.AdminUnlinkUserParent(ctx, operator.ID, operator.AuthVersion, child.ID, parent.ID, saved.MembershipVersion); err != nil {
		t.Fatal(err)
	}
	saved, _ = s.GetUserByID(ctx, child.ID)
	if _, err := s.AdminLinkUserParent(ctx, operator.ID, operator.AuthVersion, child.ID, parent.ID, saved.MembershipVersion, parent.MembershipVersion); err != nil {
		t.Fatal("relink failed", err)
	}
	s.DB.Model(&MemberLinkAudit{}).Where("target_id = ?", child.ID).Count(&audits)
	if audits != 3 {
		t.Fatal("repeated link history lost", audits)
	}
}

func TestAdminLinkParentValidationAndConcurrentChanges(t *testing.T) {
	s, parent, _, _ := syncFixture(t)
	ctx := context.Background()
	child := linkRoot(t, s, "candidate@example.com")
	admin := linkRoot(t, s, "link-operator@example.com")
	s.DB.Model(&admin).Update("role", "admin")
	reject := func(actor User, auth, childID, parentID, version, parentVersion uint64, code string) {
		t.Helper()
		_, err := s.AdminLinkUserParent(ctx, actor.ID, auth, childID, parentID, version, parentVersion)
		var ve *VendorError
		if !errors.As(err, &ve) || ve.Code != code {
			t.Fatalf("expected %s: %v", code, err)
		}
	}
	reject(parent, parent.AuthVersion, child.ID, parent.ID, 0, 0, "FORBIDDEN")
	reject(admin, admin.AuthVersion+1, child.ID, parent.ID, 0, 0, "FORBIDDEN")
	reject(admin, admin.AuthVersion, child.ID, child.ID, 0, 0, "USER_PARENT_SELF")
	reject(admin, admin.AuthVersion, child.ID, parent.ID, 1, 0, "USER_RELATION_CHANGED")
	reject(admin, admin.AuthVersion, child.ID, parent.ID, 0, 1, "USER_RELATION_CHANGED")
	leaf := hierarchyChild(t, s, child, "candidate-leaf@example.com")
	reject(admin, admin.AuthVersion, child.ID, leaf.ID, 0, leaf.MembershipVersion, "USER_PARENT_CYCLE")
	reject(admin, admin.AuthVersion, leaf.ID, parent.ID, leaf.MembershipVersion, 0, "USER_PARENT_EXISTS")
	reject(admin, admin.AuthVersion, leaf.ID, child.ID, leaf.MembershipVersion, 0, "USER_PARENT_ALREADY_LINKED")
	s.DB.Model(&child).Update("role", "admin")
	reject(admin, admin.AuthVersion, child.ID, parent.ID, 0, 0, "FORBIDDEN")
	s.DB.Model(&admin).Update("is_super_admin", true)
	s.DB.Model(&parent).Update("status", "disabled")
	reject(admin, admin.AuthVersion, child.ID, parent.ID, 0, 0, "USER_PARENT_NOT_ELIGIBLE")
	s.DB.Model(&parent).Update("status", "active")
	// Two old dialogs race for the same root. Only one parent and one audit survive.
	other := linkRoot(t, s, "other-parent@example.com")
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, pid := range []uint64{parent.ID, other.ID} {
		wg.Add(1)
		go func(id uint64) {
			defer wg.Done()
			_, err := s.AdminLinkUserParent(ctx, admin.ID, admin.AuthVersion, child.ID, id, 0, 0)
			results <- err
		}(pid)
	}
	wg.Wait()
	close(results)
	success := 0
	for err := range results {
		if err == nil {
			success++
		}
	}
	if success != 1 {
		t.Fatal("concurrent attachment count", success)
	}
	var audits int64
	s.DB.Model(&MemberLinkAudit{}).Where("target_id = ? AND action = ?", child.ID, "link").Count(&audits)
	if audits != 1 {
		t.Fatal("duplicate attachment audit", audits)
	}
	reject(admin, admin.AuthVersion, child.ID, parent.ID, 0, 0, "USER_RELATION_CHANGED")
}

func TestAdminLinkOverviewRejectsLateBuildAndCoalesces(t *testing.T) {
	s, users, _, now, _ := overviewSummaryFixture(t)
	ctx := context.Background()
	root, parent, child := users[0], users[1], users[3]
	operator, _ := s.GetUserByID(ctx, root.ID)
	for _, viewer := range []User{root, parent, child} {
		if err := s.BuildOverviewSummaries(ctx, viewer.ID, false, "2026-11-15", "before", now); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.BuildOverviewSummaries(ctx, root.ID, true, "2026-11-15", "admin-before", now); err != nil {
		t.Fatal(err)
	}
	var billsBefore []AccountDailyUsage
	s.DB.Order("id").Find(&billsBefore)
	db, _ := s.DB.DB()
	db.SetMaxOpenConns(2)
	triggered := false
	var linkErr error
	s.DB.Callback().Query().Before("gorm:query").Register("test:link_before_publish", func(tx *gorm.DB) {
		if _, locking := tx.Statement.Clauses["FOR"]; !locking || tx.Statement.Table != "users" || triggered {
			return
		}
		triggered = true
		_, linkErr = s.AdminLinkUserParent(ctx, operator.ID, operator.AuthVersion, child.ID, parent.ID, child.MembershipVersion, parent.MembershipVersion)
	})
	err := s.BuildOverviewSummaries(ctx, root.ID, false, "2026-11-15", "late", now)
	s.DB.Callback().Query().Remove("test:link_before_publish")
	if !triggered || linkErr != nil || !errors.Is(err, ErrOverviewVisibilityChanged) {
		t.Fatal("late build was not fenced", triggered, linkErr, err)
	}
	for _, source := range []string{"raw", "modified"} {
		out, err := s.ReadOverviewSummary(WithModelUsageSource(ctx, source), root.ID, false, "all_time", now)
		if err != nil || out.SummaryAvailable == nil || *out.SummaryAvailable || !out.SummaryRefreshing {
			t.Fatal("stale summary returned", out, err)
		}
	}
	readSummary(t, s, root.ID, true, "all_time", now)
	childSummary, err := s.ReadOverviewSummary(WithModelUsageSource(ctx, "modified"), child.ID, false, "all_time", now)
	if err != nil || childSummary.SummaryAvailable == nil || !*childSummary.SummaryAvailable {
		t.Fatal("child's own overview invalidated", err)
	}
	second := linkRoot(t, s, "next-child@example.com")
	if _, err := s.AdminLinkUserParent(ctx, operator.ID, operator.AuthVersion, second.ID, parent.ID, second.MembershipVersion, parent.MembershipVersion); err != nil {
		t.Fatal(err)
	}
	var queue []OverviewRefreshRequest
	s.DB.Order("user_id").Find(&queue)
	if len(queue) != 2 {
		t.Fatal("refresh tasks piled up", queue)
	}
	for _, viewer := range []User{root, parent} {
		fresh, _ := s.GetUserByID(ctx, viewer.ID)
		var pending OverviewRefreshRequest
		s.DB.First(&pending, viewer.ID)
		if pending.VisibilityVersion != fresh.VisibilityVersion {
			t.Fatal("stale task version")
		}
		if err := s.BuildOverviewSummaries(ctx, viewer.ID, false, "2026-11-15", "after", now); err != nil {
			t.Fatal(err)
		}
	}
	if summarySource(t, readSummary(t, s, root.ID, false, "all_time", now), idString(parent.ID)).Total != 3 {
		t.Fatal("new child missing from rebuilt summary")
	}
	var pending int64
	s.DB.Model(&OverviewRefreshRequest{}).Count(&pending)
	if pending != 0 {
		t.Fatal("refresh was not acknowledged")
	}
	var billsAfter []AccountDailyUsage
	s.DB.Order("id").Find(&billsAfter)
	if !reflect.DeepEqual(billsBefore, billsAfter) {
		t.Fatal("daily billing changed")
	}
}
