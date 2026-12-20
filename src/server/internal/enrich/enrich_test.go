package enrich

import (
	"net"
	"strings"
	"testing"
)

func TestParseHeadPrefersOpenGraph(t *testing.T) {
	doc := `<!doctype html><html><head>
	  <title>Plain title</title>
	  <meta name="description" content="Plain description">
	  <meta property="og:title" content="Social title">
	  <meta property="og:description" content="Social   description">
	</head><body><title>ignored</title></body></html>`

	info, err := parseHead(strings.NewReader(doc))
	if err != nil {
		t.Fatalf("parsing: %v", err)
	}
	if info.Title != "Social title" {
		t.Errorf("title = %q, want the og:title", info.Title)
	}
	if info.Description != "Social description" {
		t.Errorf("description = %q, want the collapsed og:description", info.Description)
	}
}

func TestParseHeadFallsBackToPlainTags(t *testing.T) {
	doc := `<html><head><title>  Just a title  </title>
	  <meta name="description" content="Just a description"></head><body></body></html>`

	info, err := parseHead(strings.NewReader(doc))
	if err != nil {
		t.Fatalf("parsing: %v", err)
	}
	if info.Title != "Just a title" {
		t.Errorf("title = %q, want it trimmed", info.Title)
	}
	if info.Description != "Just a description" {
		t.Errorf("description = %q", info.Description)
	}
}

func TestParseHeadHandlesNothingUseful(t *testing.T) {
	info, err := parseHead(strings.NewReader(`<html><body><p>hello</p></body></html>`))
	if err != nil {
		t.Fatalf("parsing: %v", err)
	}
	if info.Title != "" || info.Description != "" {
		t.Errorf("got %+v, want empty fields", info)
	}
}

func TestParseHeadTruncatesVeryLongText(t *testing.T) {
	long := strings.Repeat("a", 2000)
	info, err := parseHead(strings.NewReader(`<html><head><title>` + long + `</title></head>`))
	if err != nil {
		t.Fatalf("parsing: %v", err)
	}
	if len([]rune(info.Title)) > 310 {
		t.Errorf("title is %d runes, want it truncated", len([]rune(info.Title)))
	}
}

func TestExpandProviderURL(t *testing.T) {
	cases := []struct{ template, want string }{
		{"https://shots.example/get?url={url}", "https://shots.example/get?url=https%3A%2F%2Fexample.com%2Fa"},
		{"https://shots.example/get/{url_raw}", "https://shots.example/get/https://example.com/a"},
		{"https://shots.example/get?url={url}&key={key}", "https://shots.example/get?url=https%3A%2F%2Fexample.com%2Fa&key=secret"},
		{"https://image.thum.io/get/width/1200", "https://image.thum.io/get/width/1200/https://example.com/a"},
	}
	for _, c := range cases {
		if got := expandProviderURL(c.template, "https://example.com/a", "secret"); got != c.want {
			t.Errorf("expandProviderURL(%q) = %q, want %q", c.template, got, c.want)
		}
	}
}

func TestIsPublicRejectsInternalAddresses(t *testing.T) {
	private := []string{
		"127.0.0.1", "10.0.0.1", "192.168.1.1", "172.16.0.1",
		"169.254.169.254", "0.0.0.0", "::1", "fe80::1", "100.64.0.1",
	}
	for _, addr := range private {
		if isPublic(mustIP(t, addr)) {
			t.Errorf("%s was treated as a public address", addr)
		}
	}

	for _, addr := range []string{"93.184.216.34", "1.1.1.1", "2606:4700:4700::1111"} {
		if !isPublic(mustIP(t, addr)) {
			t.Errorf("%s was treated as internal", addr)
		}
	}
}

func TestCheckURL(t *testing.T) {
	for _, ok := range []string{"https://example.com/a", "http://example.com"} {
		if err := checkURL(ok); err != nil {
			t.Errorf("checkURL(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"ftp://example.com", "file:///etc/passwd", "https://", "nonsense"} {
		if err := checkURL(bad); err == nil {
			t.Errorf("checkURL(%q) was accepted", bad)
		}
	}
}

func TestEmptyField(t *testing.T) {
	meta := map[string]any{"title": "set", "blank": "   ", "nil": nil, "number": 1}
	cases := map[string]bool{"title": false, "blank": true, "nil": true, "missing": true, "number": false}
	for key, want := range cases {
		if got := emptyField(meta, key); got != want {
			t.Errorf("emptyField(%q) = %v, want %v", key, got, want)
		}
	}
}

func mustIP(t *testing.T, s string) net.IP {
	t.Helper()
	ip := net.ParseIP(s)
	if ip == nil {
		t.Fatalf("%q is not an IP address", s)
	}
	return ip
}
