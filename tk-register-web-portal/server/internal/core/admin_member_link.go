package core

import (
	"context"
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Administrators explicitly select both users. Personal member linking continues
// to require its separate email-code flow. Neither flow changes user roles.
func (s *Store) AdminLinkUserParent(ctx context.Context, actorID, actorVersion, targetID, parentID, membershipVersion, parentMembershipVersion uint64) (AdminUser, error) {
	var out AdminUser
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockUserAccess(tx); err != nil {
			return err
		}
		var actor, parent, child User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&actor, actorID).Error; err != nil {
			return err
		}
		if actor.Status != "active" || actor.Role != "admin" || actor.AuthVersion != actorVersion {
			return vendorError(403, "FORBIDDEN", "Administrator access is required.")
		}
		if targetID == parentID {
			return vendorError(409, "USER_PARENT_SELF", "The parent and child must be different users.")
		}
		for _, item := range []struct {
			id   uint64
			user *User
		}{{parentID, &parent}, {targetID, &child}} {
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(item.user, item.id).Error; err != nil {
				if errors.Is(err, ErrNotFound) {
					return userRelationshipChanged()
				}
				return err
			}
		}
		if child.MembershipVersion != membershipVersion || parent.MembershipVersion != parentMembershipVersion {
			return userRelationshipChanged()
		}
		if (child.Role == "admin" || child.IsSuperAdmin) && !actor.IsSuperAdmin {
			return vendorError(403, "FORBIDDEN", "Only super admins can assign a parent to an administrator.")
		}
		if parent.Status != "active" || child.Status != "active" || parent.EmailVerifiedAt.IsZero() || child.EmailVerifiedAt.IsZero() {
			return vendorError(409, "USER_PARENT_NOT_ELIGIBLE", "Choose two active users with verified email addresses.")
		}
		if child.ParentUserID != nil {
			if *child.ParentUserID == parentID {
				return vendorError(409, "USER_PARENT_ALREADY_LINKED", "This user is already a direct child of the selected parent.")
			}
			return vendorError(409, "USER_PARENT_EXISTS", "This user already has a direct parent. Unlink the existing relationship before creating a new one.")
		}
		var cycles int64
		if err := tx.Model(&UserHierarchy{}).Where("ancestor_user_id = ? AND descendant_user_id = ?", child.ID, parent.ID).Count(&cycles).Error; err != nil {
			return err
		}
		if cycles != 0 {
			return vendorError(409, "USER_PARENT_CYCLE", "This relationship would create a cycle. A parent’s ancestor cannot become its child.")
		}
		if err := attachMemberSubtree(tx, actor.ID, parent.ID, &child); err != nil {
			return err
		}
		out = adminUser(child)
		out.Parent = &AdminOwner{ID: idString(parent.ID), Email: parent.Email}
		return nil
	})
	return out, err
}

func userRelationshipChanged() error {
	return vendorError(409, "USER_RELATION_CHANGED", "The selected users’ relationships have changed. Select both users again.")
}
