package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"testing"
	"time"
)

// Opt-in browser fixture uses the real local handlers and encrypted audit store,
// with synthetic accounts and supplier writes. It never contacts production.
func TestAGYAccountEditBrowserFixture(t *testing.T) {
	address := os.Getenv("AGY_EDIT_BROWSER_ADDR")
	if address == "" {
		t.Skip("opt-in AGY edit browser fixture")
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("fixture must listen on loopback")
	}
	a, owner, _, _, target, _ := setupAGYAccountSync(t)
	a.origin, a.secure, a.assets = "http://"+address, false, "../dist"
	a.agyAccountEditor = &fakeAGYEditor{}
	stop := make(chan struct{}, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__test/owner":
			token, _, err := a.newSession(r.Context(), owner.ID, owner.Role, 28800, 1800)
			if err != nil {
				http.Error(w, "fixture session failed", 500)
				return
			}
			a.cookie(w, token, 28800)
			http.Redirect(w, r, fmt.Sprintf("/tk-register/#/accounts/%d?organization=agy", target.ID), http.StatusSeeOther)
		case "/__test/stop":
			w.WriteHeader(http.StatusOK)
			select {
			case stop <- struct{}{}:
			default:
			}
		default:
			a.Handler().ServeHTTP(w, r)
		}
	})
	listener, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	errs := make(chan error, 1)
	go func() { errs <- server.Serve(listener) }()
	t.Logf("AGY account edit fixture ready: %s/__test/owner", a.origin)
	select {
	case <-stop:
	case err := <-errs:
		if err != http.ErrServerClosed {
			t.Error(err)
		}
	case <-time.After(30 * time.Minute):
		t.Error("fixture timed out")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = server.Shutdown(ctx)
}
