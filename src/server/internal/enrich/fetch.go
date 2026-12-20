// Package enrich fills in a bookmark's metadata after it has been saved:
// the page title, its description, and optionally a screenshot from an
// external provider.
//
// Everything here runs in the background. A bookmark is saved and returned
// before any of it happens, so a slow or hostile site never holds up a write.
package enrich

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// maxHTMLBytes caps how much of a page is read while looking for its <head>.
const maxHTMLBytes = 1 << 20 // 1 MiB

// maxImageBytes caps a screenshot download.
const maxImageBytes = 8 << 20 // 8 MiB

// PageInfo is what could be read from a page.
type PageInfo struct {
	Title       string
	Description string
}

// FetchPageInfo retrieves a URL and extracts its title and description,
// preferring Open Graph metadata.
func (e *Enricher) FetchPageInfo(ctx context.Context, rawURL string) (PageInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return PageInfo{}, err
	}
	req.Header.Set("User-Agent", e.userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml;q=0.9,*/*;q=0.1")

	resp, err := e.client.Do(req)
	if err != nil {
		return PageInfo{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return PageInfo{}, fmt.Errorf("fetching %s: unexpected status %s", rawURL, resp.Status)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" && !strings.Contains(strings.ToLower(ct), "html") {
		return PageInfo{}, fmt.Errorf("fetching %s: not an HTML document (%s)", rawURL, ct)
	}

	return parseHead(io.LimitReader(resp.Body, maxHTMLBytes))
}

// parseHead pulls <title>, og:title, og:description and meta description out
// of a document, stopping once the head is behind us.
func parseHead(r io.Reader) (PageInfo, error) {
	var (
		info     PageInfo
		ogTitle  string
		ogDesc   string
		metaDesc string
	)

	z := html.NewTokenizer(r)
	for {
		switch z.Next() {
		case html.ErrorToken:
			err := z.Err()
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				err = nil
			}
			return finish(info, ogTitle, ogDesc, metaDesc), err

		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			switch string(name) {
			case "title":
				if z.Next() == html.TextToken {
					info.Title = strings.TrimSpace(string(z.Text()))
				}
			case "meta":
				if !hasAttr {
					continue
				}
				var key, content string
				for {
					k, v, more := z.TagAttr()
					switch strings.ToLower(string(k)) {
					case "property", "name":
						key = strings.ToLower(string(v))
					case "content":
						content = string(v)
					}
					if !more {
						break
					}
				}
				switch key {
				case "og:title":
					ogTitle = strings.TrimSpace(content)
				case "og:description":
					ogDesc = strings.TrimSpace(content)
				case "description":
					metaDesc = strings.TrimSpace(content)
				}
			case "body":
				// Past the head; nothing useful follows.
				return finish(info, ogTitle, ogDesc, metaDesc), nil
			}
		}
	}
}

func finish(info PageInfo, ogTitle, ogDesc, metaDesc string) PageInfo {
	if ogTitle != "" {
		info.Title = ogTitle
	}
	switch {
	case ogDesc != "":
		info.Description = ogDesc
	case metaDesc != "":
		info.Description = metaDesc
	}
	info.Title = collapse(info.Title, 300)
	info.Description = collapse(info.Description, 1000)
	return info
}

func collapse(s string, max int) string {
	s = strings.TrimSpace(strings.Join(strings.Fields(s), " "))
	if len(s) > max {
		s = strings.TrimSpace(s[:max]) + "…"
	}
	return s
}

// guardedDialer refuses connections to private, loopback and link-local
// addresses, so a bookmark URL cannot be used to probe the network the
// instance runs on. The check sits on the dialer rather than on the hostname
// so DNS results are covered too.
func guardedDialer(allowPrivate bool, timeout time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !allowPrivate {
			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if ip := net.ParseIP(host); ip != nil && !isPublic(ip) {
				return nil, fmt.Errorf("refusing to connect to non-public address %s", ip)
			}
		}
		return d.DialContext(ctx, network, addr)
	}
}

func isPublic(ip net.IP) bool {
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

// checkURL rejects anything that is not an absolute http(s) URL.
func checkURL(raw string) error {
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
