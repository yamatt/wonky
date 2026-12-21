package safehttp

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// clientThrough builds an http.Client that routes every request through the
// given proxy, the way a browser configured with --proxy-server would.
func clientThrough(p *Proxy) *http.Client {
	proxyURL, _ := url.Parse("http://" + p.Addr())
	return &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   2 * time.Second,
	}
}

func TestProxyForwardsPlainHTTP(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("hello"))
	}))
	defer origin.Close()

	// httptest.NewServer binds to loopback, so the guard needs allowPrivate on
	// to let this through — the point of this test is the tunnelling, not the
	// guard itself.
	p, err := NewProxy(true, 2*time.Second)
	if err != nil {
		t.Fatalf("starting proxy: %v", err)
	}
	defer p.Close()

	resp, err := clientThrough(p).Get(origin.URL)
	if err != nil {
		t.Fatalf("request through proxy: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

func TestProxyForwardsHTTPS(t *testing.T) {
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("hello"))
	}))
	defer origin.Close()

	p, err := NewProxy(true, 2*time.Second)
	if err != nil {
		t.Fatalf("starting proxy: %v", err)
	}
	defer p.Close()

	client := clientThrough(p)
	// The CONNECT tunnel is opaque to the proxy, so the TLS trust decision is
	// still the client's own — httptest's self-signed cert needs its own pool,
	// exactly as it would calling origin.URL with no proxy at all.
	client.Transport.(*http.Transport).TLSClientConfig = origin.Client().Transport.(*http.Transport).TLSClientConfig

	resp, err := client.Get(origin.URL)
	if err != nil {
		t.Fatalf("request through proxy: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

func TestProxyRefusesPrivateHTTP(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer origin.Close()

	p, err := NewProxy(false, 2*time.Second)
	if err != nil {
		t.Fatalf("starting proxy: %v", err)
	}
	defer p.Close()

	resp, err := clientThrough(p).Get(origin.URL)
	if err != nil {
		t.Fatalf("request to the proxy itself failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 (the origin is a loopback address)", resp.StatusCode)
	}
}

func TestProxyRefusesPrivateHTTPS(t *testing.T) {
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer origin.Close()

	p, err := NewProxy(false, 2*time.Second)
	if err != nil {
		t.Fatalf("starting proxy: %v", err)
	}
	defer p.Close()

	// The CONNECT itself is refused before any TLS happens, so this needs no
	// certificate trust setup: the tunnel never opens.
	if _, err := clientThrough(p).Get(origin.URL); err == nil {
		t.Fatal("a loopback address was reachable over a tunnelled CONNECT")
	}
}

func TestProxyRejectsNonAbsoluteRequest(t *testing.T) {
	p, err := NewProxy(true, 2*time.Second)
	if err != nil {
		t.Fatalf("starting proxy: %v", err)
	}
	defer p.Close()

	resp, err := http.Get("http://" + p.Addr() + "/no-host-here")
	if err != nil {
		t.Fatalf("request to the proxy itself failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for a request with no target host", resp.StatusCode)
	}
}
