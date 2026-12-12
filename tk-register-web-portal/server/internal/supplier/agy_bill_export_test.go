package supplier

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
)

func TestAGYBillExportUsesSingleDayWebsiteWorkbookAndReadRetry(t *testing.T) {
	f := &supplierFixture{t: t}
	base := f.client()
	original := base.transport
	calls := 0
	base.transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == apiPrefix+"/bill/claude-export" {
			calls++
			if r.Method != http.MethodGet || r.URL.Query().Get("start_ds") != "20261211" || r.URL.Query().Get("end_ds") != "20261211" || r.Header.Get("Authorization") == "" {
				t.Fatal("wrong AGY export request")
			}
			if calls == 1 {
				return jsonResponse(401, nil), nil
			}
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("PK\x03\x04test"))}, nil
		}
		return original.RoundTrip(r)
	})
	b, err := base.ExportAGYBills(context.Background(), "supplier-user", "private-password-中文", "2026-12-11", "2026-12-11")
	if err != nil || len(b) != 8 || calls != 2 || f.logins != 2 {
		t.Fatalf("read retry failed err=%v calls=%d logins=%d", err, calls, f.logins)
	}
	for _, dates := range [][2]string{{"2026-12-10", "2026-12-11"}, {"2026-13-11", "2026-13-11"}} {
		_, err = base.ExportAGYBills(context.Background(), "supplier-user", "private-password-中文", dates[0], dates[1])
		if err == nil || calls != 2 || f.logins != 2 {
			t.Fatal("invalid daily request reached supplier")
		}
	}
}

func TestAGYBillExportSharesCooldownWithoutInvalidatingLogin(t *testing.T) {
	mr := miniredis.RunT(t)
	r := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer r.Close()
	base, err := NewCachedClient(r, strings.Repeat("x", 32))
	if err != nil {
		t.Fatal(err)
	}
	f := &supplierFixture{t: t}
	original := f.client().transport
	calls := 0
	base.transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == apiPrefix+"/bill/claude-export" {
			calls++
			res := jsonResponse(429, nil)
			res.Header.Set("Retry-After", "120")
			return res, nil
		}
		return original.RoundTrip(req)
	})
	_, err = base.ExportAGYBills(context.Background(), "supplier-user", "private-password-中文", "2026-12-11", "2026-12-11")
	if err == nil {
		t.Fatal("expected cooldown")
	}
	// The supplier applies one export quota; a Claude export sees the same gate.
	_, err = base.ExportClaudeBills(context.Background(), "supplier-user", "private-password-中文", "2026-12-11", "2026-12-11")
	if err == nil || f.logins != 1 || calls != 1 {
		t.Fatalf("export cooldown was not shared: %v %d %d", err, f.logins, calls)
	}
	for _, key := range mr.Keys() {
		if strings.Contains(key, "cooldown:login") {
			t.Fatal("AGY export rate limit poisoned login")
		}
	}
}
