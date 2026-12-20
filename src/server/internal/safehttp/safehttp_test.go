package safehttp

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestIsPublicRejectsInternalAddresses(t *testing.T) {
	private := []string{
		"127.0.0.1", "10.0.0.1", "192.168.1.1", "172.16.0.1",
		"169.254.169.254", "0.0.0.0", "::1", "fe80::1", "100.64.0.1",
	}
	for _, addr := range private {
		if IsPublic(mustIP(t, addr)) {
			t.Errorf("%s was treated as a public address", addr)
		}
	}

	for _, addr := range []string{"93.184.216.34", "1.1.1.1", "2606:4700:4700::1111"} {
		if !IsPublic(mustIP(t, addr)) {
			t.Errorf("%s was treated as internal", addr)
		}
	}
}

func TestCheckURL(t *testing.T) {
	for _, ok := range []string{"https://example.com/a", "http://example.com"} {
		if err := CheckURL(ok); err != nil {
			t.Errorf("CheckURL(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"ftp://example.com", "file:///etc/passwd", "https://", "nonsense"} {
		if err := CheckURL(bad); err == nil {
			t.Errorf("CheckURL(%q) was accepted", bad)
		}
	}
}

// TestClientRefusesLoopback is the guard that matters most: an actor URL from
// an inbox POST must not be able to reach the instance's own network.
func TestClientRefusesLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	if _, err := Client(false, 2*time.Second, 3).Get(srv.URL); err == nil {
		t.Fatal("a loopback address was reachable with the guard on")
	}
	resp, err := Client(true, 2*time.Second, 3).Get(srv.URL)
	if err != nil {
		t.Fatalf("loopback was refused even with the guard off: %v", err)
	}
	resp.Body.Close()
}

func mustIP(t *testing.T, s string) net.IP {
	t.Helper()
	ip := net.ParseIP(s)
	if ip == nil {
		t.Fatalf("%q is not an IP address", s)
	}
	return ip
}
