package agy

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/proxy"
)

// This matches credential-helper's conservative public-address policy. Proxy
// DNS answers are validated in full and only the selected literal IP is dialed.
func publicAddress(value string) bool {
	a, err := netip.ParseAddr(value)
	if err != nil || a.Zone() != "" || a.Is4In6() {
		return false
	}
	denied := []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4"}
	if a.Is6() {
		if !netip.MustParsePrefix("2000::/3").Contains(a) {
			return false
		}
		denied = []string{"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20"}
	}
	for _, prefix := range denied {
		if netip.MustParsePrefix(prefix).Contains(a) {
			return false
		}
	}
	return true
}

func parseProxy(value string) (*url.URL, error) {
	if value == "" {
		return nil, nil
	}
	if len(value) > 4096 || strings.ContainsAny(value, "\r\n\x00\t ") {
		return nil, failure("proxy", "INVALID_PROXY", 0)
	}
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || u.Opaque != "" || strings.Contains(u.Hostname(), "%") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, failure("proxy", "INVALID_PROXY", 0)
	}
	port := u.Port()
	switch u.Scheme {
	case "http":
		if port == "" {
			port = "80"
		}
	case "https":
		if port == "" {
			port = "443"
		}
	case "socks5", "socks5h":
		if port == "" {
			port = "1080"
		}
	default:
		return nil, failure("proxy", "INVALID_PROXY", 0)
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return nil, failure("proxy", "INVALID_PROXY", 0)
	}
	username := u.User.Username()
	password, _ := u.User.Password()
	if (username == "" && password != "") || len(username) > 255 || len(password) > 255 || strings.ContainsAny(username+password, "\r\n\x00") {
		return nil, failure("proxy", "INVALID_PROXY", 0)
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && !publicAddress(u.Hostname()) {
		return nil, failure("proxy", "PROXY_FORBIDDEN", 0)
	}
	u.Host = net.JoinHostPort(u.Hostname(), port)
	u.Path = ""
	return u, nil
}

type netDependencies struct {
	lookup func(context.Context, string) ([]net.IPAddr, error)
	dial   func(context.Context, string, string) (net.Conn, error)
}

type publicDialer struct{ dependencies netDependencies }

func (d publicDialer) Dial(network, address string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	return d.DialContext(ctx, network, address)
}

func (d publicDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, failure("network", "INVALID_ADDRESS", 0)
	}
	var addresses []net.IPAddr
	if ip := net.ParseIP(host); ip != nil {
		addresses = []net.IPAddr{{IP: ip}}
	} else {
		addresses, err = d.dependencies.lookup(ctx, host)
		if err != nil {
			if ctx.Err() == context.DeadlineExceeded {
				return nil, failure("network", "REQUEST_TIMEOUT", 0)
			}
			return nil, failure("network", "DNS_FAILED", 0)
		}
	}
	if len(addresses) == 0 || len(addresses) > 16 {
		return nil, failure("network", "ADDRESS_FORBIDDEN", 0)
	}
	for _, address := range addresses {
		if address.Zone != "" || !publicAddress(address.IP.String()) {
			return nil, failure("network", "ADDRESS_FORBIDDEN", 0)
		}
	}
	// A single literal is used, never the original hostname. In particular, no
	// direct-target fallback is permitted when the configured proxy cannot connect.
	conn, err := d.dependencies.dial(ctx, network, net.JoinHostPort(addresses[0].IP.String(), port))
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, failure("network", "REQUEST_TIMEOUT", 0)
		}
		return nil, failure("network", "CONNECTION_FAILED", 0)
	}
	return conn, nil
}

func newTransport(proxyURL string, deps netDependencies) (*http.Transport, error) {
	u, err := parseProxy(proxyURL)
	if err != nil {
		return nil, err
	}
	if deps.lookup == nil {
		deps.lookup = net.DefaultResolver.LookupIPAddr
	}
	if deps.dial == nil {
		d := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
		deps.dial = d.DialContext
	}
	dialer := publicDialer{dependencies: deps}
	t := &http.Transport{
		Proxy: nil, DialContext: dialer.DialContext,
		ForceAttemptHTTP2: true, TLSHandshakeTimeout: 15 * time.Second,
		ResponseHeaderTimeout: requestTimeout, MaxResponseHeaderBytes: 32 << 10,
		MaxIdleConns: 4, IdleConnTimeout: 30 * time.Second,
	}
	if u == nil {
		return t, nil
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		t.Proxy = http.ProxyURL(u)
		return t, nil
	}
	var auth *proxy.Auth
	if u.User != nil {
		password, _ := u.User.Password()
		auth = &proxy.Auth{User: u.User.Username(), Password: password}
	}
	socks, err := proxy.SOCKS5("tcp", u.Host, auth, dialer)
	if err != nil {
		return nil, failure("proxy", "INVALID_PROXY", 0)
	}
	contextDialer, ok := socks.(proxy.ContextDialer)
	if !ok {
		return nil, failure("proxy", "INVALID_PROXY", 0)
	}
	// Both variants use remote DNS. Only the fixed allowlisted Google/IP-check
	// hosts can reach this dialer, and the proxy endpoint itself is public-pinned.
	t.DialContext = contextDialer.DialContext
	return t, nil
}

type allowedTransport struct{ next http.RoundTripper }

func (t allowedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL == nil || r.URL.User != nil || r.URL.Opaque != "" || r.URL.Fragment != "" || r.Host != "" && r.Host != r.URL.Host {
		return nil, failure("request", "TARGET_FORBIDDEN", 0)
	}
	valid := r.Method == http.MethodPost && (r.URL.String() == TokenURL || r.URL.String() == loadCodeAssistURL) || r.Method == http.MethodGet && (r.URL.String() == UserInfoURL || r.URL.String() == proxyCheckURL)
	if !valid {
		return nil, failure("request", "TARGET_FORBIDDEN", 0)
	}
	return t.next.RoundTrip(r)
}
