package agy

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestRefreshAuthJSONOnlyRefreshesTokenAndChecksIdentity(t *testing.T) {
	for _, rotated := range []string{"", "rotated-rt"} {
		calls := 0
		c := testClient(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				if r.URL.String() != TokenURL || r.Method != "POST" || r.GetBody != nil {
					t.Fatal("wrong or replayable token request")
				}
				if err := r.ParseForm(); err != nil {
					t.Fatal(err)
				}
				if r.PostForm.Get("grant_type") != "refresh_token" || r.PostForm.Get("refresh_token") != "input-rt" || len(r.PostForm) != 4 {
					t.Fatal("wrong refresh grant")
				}
				return reply(200, `{"access_token":"new-access","expires_in":3600,"refresh_token":"`+rotated+`"}`), nil
			}
			if calls != 2 || r.URL.String() != UserInfoURL || r.Method != "GET" || r.Header.Get("Authorization") != "Bearer new-access" {
				t.Fatal("unexpected plan lookup, submit, or retry")
			}
			return reply(200, `{"email":"PERSON@example.com"}`), nil
		})
		got, err := c.RefreshAuthJSON(context.Background(), " input-rt ")
		if err != nil {
			t.Fatal(err)
		}
		if calls != 2 || got.Email != "person@example.com" || got.Plan != "" || got.AuthJSON["auth_method"] != "consumer" {
			t.Fatal("wrong credential-only result")
		}
		token := got.AuthJSON["token"].(map[string]any)
		want := rotated
		if want == "" {
			want = "input-rt"
		}
		if token["refresh_token"] != want || token["expiry"] != "2026-12-10T04:00:00Z" {
			t.Fatal("rotation or expiry lost")
		}
	}
}

func TestRefreshAuthJSONRejectsMalformedAndAmbiguousResults(t *testing.T) {
	for _, input := range []string{"", "a\nb", "a\tb", "a\x00b", strings.Repeat("a", 8193)} {
		c := testClient(func(*http.Request) (*http.Response, error) { t.Fatal("invalid RT reached network"); return nil, nil })
		if _, err := c.RefreshAuthJSON(context.Background(), input); err == nil {
			t.Fatal("accepted invalid RT")
		}
	}
	for _, body := range []string{`{}`, `{"access_token":"a","expires_in":0}`, `{"access_token":"a","expires_in":3600,"token_type":"other"}`} {
		calls := 0
		c := testClient(func(*http.Request) (*http.Response, error) { calls++; return reply(200, body), nil })
		if _, err := c.RefreshAuthJSON(context.Background(), "input-rt"); err == nil || calls != 1 {
			t.Fatal("invalid token response was used")
		}
	}
	calls := 0
	c := testClient(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("private-refresh-token transport error")
	})
	if _, err := c.RefreshAuthJSON(context.Background(), "input-rt"); err == nil || calls != 1 || strings.Contains(err.Error(), "private") {
		t.Fatal("failed refresh retried or leaked")
	}
	calls = 0
	c = testClient(func(*http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return reply(200, `{"access_token":"a","expires_in":3600}`), nil
		}
		return reply(200, `{"email":"invalid"}`), nil
	})
	if _, err := c.RefreshAuthJSON(context.Background(), "input-rt"); err == nil || calls != 2 {
		t.Fatal("accepted unverified identity")
	}
}
