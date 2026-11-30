package main

import (
	"context"
	"fmt"
	"testing"
)

func TestAdminLinkParentHTTPGuardsAndVersions(t *testing.T) {
	a, _, _ := fixture(t)
	ctx := context.Background()
	admin, cookie, csrf := vendorSession(t, a, "link-admin@example.com", "admin")
	parent, memberCookie, memberCSRF := vendorSession(t, a, "link-parent@example.com", "member")
	child, _, _ := vendorSession(t, a, "link-child@example.com", "member")
	a.store.DB.Model(&child).Update("membership_version", uint64(9007199254740993))
	body := map[string]string{"user_id": fmt.Sprint(child.ID), "parent_id": fmt.Sprint(parent.ID), "membership_version": "9007199254740993", "parent_membership_version": "0"}
	route := "admin/users/link-parent"
	requireStatus(t, request(t, a, "POST", route, body, nil, ""), 401)
	requireStatus(t, request(t, a, "POST", route, body, memberCookie, memberCSRF), 403)
	requireStatus(t, request(t, a, "POST", route, body, cookie, ""), 403)
	requireStatus(t, request(t, a, "GET", route, nil, cookie, ""), 405)
	for _, field := range []string{"user_id", "parent_id", "membership_version", "parent_membership_version"} {
		for _, invalid := range []string{"", "-1", "01", "18446744073709551616"} {
			input := map[string]string{}
			for k, v := range body {
				input[k] = v
			}
			input[field] = invalid
			requireStatus(t, request(t, a, "POST", route, input, cookie, csrf), 400)
		}
	}
	// Check the role again after opening a dialog; never trust browser eligibility.
	a.store.DB.Model(&child).Update("role", "admin")
	requireStatus(t, request(t, a, "POST", route, body, cookie, csrf), 403)
	a.store.DB.Model(&admin).Update("is_super_admin", true)
	response := request(t, a, "POST", route, body, cookie, csrf)
	requireStatus(t, response, 200)
	u := data(t, response)["user"].(map[string]any)
	if u["membership_version"] != "9007199254740994" || u["parent"].(map[string]any)["id"] != body["parent_id"] {
		t.Fatal(u)
	}
	requireStatus(t, request(t, a, "POST", route, body, cookie, csrf), 409)
	list, err := a.store.AdminUsers(ctx, 1, fmt.Sprint(child.ID))
	if err != nil || list.Total != 1 || list.Items[0].Parent == nil || list.Items[0].Parent.ID != body["parent_id"] {
		t.Fatal(list, err)
	}
	for i := 0; i < 7; i++ {
		requireStatus(t, request(t, a, "POST", route, body, cookie, csrf), 409)
	}
	requireStatus(t, request(t, a, "POST", route, body, cookie, csrf), 429)
}
