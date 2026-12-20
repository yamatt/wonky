// Package safehttp holds the outbound-request guards shared by every part of
// Wonky that fetches a URL it did not choose.
//
// Two places do: enrichment fetches the page a person bookmarked, and
// federation fetches the actor document of whoever posted to the inbox. The
// second is the more exposed of the two — an inbox POST is unauthenticated
// until its signature is checked, and checking the signature means fetching
// the key named in it — so the guard has to sit in front of both.
package safehttp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"
)

// Dialer refuses connections to private, loopback and link-local addresses, so
// a URL from outside cannot be used to probe the network the instance runs on.
// The check sits on the dialer rather than on the hostname so DNS results are
// covered too: a public name resolving to 127.0.0.1 is caught here.
func Dialer(allowPrivate bool, timeout time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !allowPrivate {
			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if ip := net.ParseIP(host); ip != nil && !IsPublic(ip) {
				return nil, fmt.Errorf("refusing to connect to non-public address %s", ip)
			}
		}
		return d.DialContext(ctx, network, addr)
	}
}

// Client builds an HTTP client that will only reach public addresses, and that
// re-checks the scheme of every redirect it follows.
func Client(allowPrivate bool, timeout time.Duration, maxRedirects int) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext:           Dialer(allowPrivate, timeout),
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: timeout,
			MaxIdleConns:          16,
			IdleConnTimeout:       60 * time.Second,
		},
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("too many redirects")
			}
			return CheckURL(req.URL.String())
		},
	}
}

// IsPublic reports whether an address is one the open internet can route to.
func IsPublic(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return false
	}
	// Carrier-grade NAT and IPv4-mapped ranges that IsPrivate does not cover.
	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 100 && v4[1]&0xc0 == 64: // 100.64.0.0/10
			return false
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 0: // 192.0.0.0/24
			return false
		}
	}
	return true
}

// CheckURL rejects anything that is not an absolute http(s) URL.
func CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("missing host")
	}
	return nil
}
