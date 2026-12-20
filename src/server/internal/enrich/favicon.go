package enrich

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// maxIconBytes caps a favicon download. Icons are small; anything approaching
// this is either a mistake or someone being difficult.
const maxIconBytes = 512 << 10 // 512 KiB

// IconExt is the extension favicons are cached under on disk. As with
// screenshots the stored bytes may be PNG, ICO, SVG or anything else a site
// serves, so the name says nothing about the format and the content type is
// determined when it is served.
const IconExt = ".icon"

// IconDir is the subdirectory of MEDIA_DIR that favicons are cached in.
const IconDir = "icons"

// SiteKey identifies the site an icon belongs to.
//
// Favicons are a property of a site, not of a page: fifty bookmarks from one
// publication share one icon. Keying on the host means the file is fetched
// once however many bookmarks arrive, and a new bookmark from a site already
// seen gets its icon without touching the network at all.
//
// The scheme is deliberately not part of the key — a site that moves to HTTPS
// has not changed its icon — but the port is, since two services on one host
// are two sites.
func SiteKey(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.ToLower(u.Host)))
	return hex.EncodeToString(sum[:])[:12]
}

// IconPath is where a site's cached icon lives on disk.
func IconPath(mediaDir, key string) string {
	return filepath.Join(mediaDir, IconDir, key+IconExt)
}

// fetchIcon downloads a site's favicon unless it is already cached, and
// returns the path the API should serve it at.
func (e *Enricher) fetchIcon(ctx context.Context, pageURL, iconURL string) (string, error) {
	key := SiteKey(pageURL)
	if key == "" {
		return "", errors.New("no site to attribute an icon to")
	}
	served := "/media/" + IconDir + "/" + key + ".png"

	// Already have it: this is the common case once a site is known, and it
	// costs a stat rather than a request.
	path := IconPath(e.cfg.MediaDir, key)
	if info, err := os.Stat(path); err == nil && info.Size() > 0 {
		return served, nil
	}

	if iconURL == "" {
		return "", errors.New("the page declared no icon")
	}
	if err := checkIconURL(iconURL); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, iconURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", e.userAgent)
	req.Header.Set("Accept", "image/png,image/webp,image/svg+xml,image/*;q=0.8,*/*;q=0.5")

	// The same guarded client the page itself was fetched with: an icon
	// address comes from the page, so it is no more trustworthy than the page.
	resp, err := e.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", fmt.Errorf("fetching icon: unexpected status %s", resp.Status)
	}

	// A site with no icon at /favicon.ico very often answers with its HTML 404
	// page rather than a 404 status, so what came back has to look like an
	// image regardless of what the status said.
	if ct := strings.ToLower(resp.Header.Get("Content-Type")); ct != "" {
		if !strings.HasPrefix(ct, "image/") && !strings.Contains(ct, "icon") {
			return "", fmt.Errorf("icon is not an image (%s)", ct)
		}
	}

	dir := filepath.Join(e.cfg.MediaDir, IconDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("creating icon directory: %w", err)
	}

	tmp, err := os.CreateTemp(dir, key+".*.part")
	if err != nil {
		return "", fmt.Errorf("creating icon file: %w", err)
	}
	defer os.Remove(tmp.Name())

	n, err := io.Copy(tmp, io.LimitReader(resp.Body, maxIconBytes))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("saving icon: %w", err)
	}
	if n == 0 {
		return "", errors.New("the icon was empty")
	}

	// Sniffing the bytes catches the HTML-404-with-a-200 case above, and
	// anything else that is not actually an image.
	if !looksLikeIcon(tmp.Name()) {
		return "", errors.New("what came back was not an image")
	}

	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", fmt.Errorf("saving icon: %w", err)
	}
	return served, nil
}

// looksLikeIcon reports whether a file begins like an image. ICO is included
// by hand because http.DetectContentType does not recognise it.
func looksLikeIcon(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	buf := make([]byte, 512)
	n, _ := io.ReadFull(f, buf)
	if n == 0 {
		return false
	}
	buf = buf[:n]

	// The ICO and CUR container signatures.
	if n >= 4 && buf[0] == 0x00 && buf[1] == 0x00 && (buf[2] == 0x01 || buf[2] == 0x02) && buf[3] == 0x00 {
		return true
	}
	ct := http.DetectContentType(buf)
	if strings.HasPrefix(ct, "image/") {
		return true
	}
	// DetectContentType calls SVG "text/xml; charset=utf-8", so look for the
	// root element in what is otherwise plain XML.
	if strings.HasPrefix(ct, "text/xml") || strings.HasPrefix(ct, "text/plain") {
		return strings.Contains(strings.ToLower(string(buf)), "<svg")
	}
	return false
}

// checkIconURL rejects anything that is not an absolute http(s) address.
func checkIconURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("unsupported icon scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("icon address has no host")
	}
	return nil
}
