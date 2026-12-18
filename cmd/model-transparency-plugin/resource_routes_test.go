package main

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"golang.org/x/net/html"
)

func TestDashboardResourceRoutesServeNoStore(t *testing.T) {
	p := &pluginState{}
	ctx := context.Background()

	htmlPath := changelogResBase + changePath
	htmlRes, err := p.HandleManagement(ctx, pluginapi.ManagementRequest{
		Method: "GET",
		Path:   htmlPath,
	})
	if err != nil {
		t.Fatalf("HTML resource route returned error: %v", err)
	}
	if htmlRes.StatusCode != 200 {
		t.Fatalf("HTML status = %d, want 200", htmlRes.StatusCode)
	}
	if ct := htmlRes.Headers["Content-Type"]; len(ct) == 0 || !strings.Contains(ct[0], "text/html") {
		t.Fatalf("HTML Content-Type = %v, want text/html", ct)
	}
	if cc := htmlRes.Headers["Cache-Control"]; len(cc) == 0 || cc[0] != "no-store" {
		t.Fatalf("HTML Cache-Control = %v, want no-store", cc)
	}
	html := string(htmlRes.Body)
	const expectedScriptRef = "./changelog.js?v=model-transparency-20261218"
	if !strings.Contains(html, expectedScriptRef) {
		t.Fatalf("HTML does not contain cache-busted relative script reference %q:\n%s", expectedScriptRef, html)
	}
	scriptRef := extractChangelogScriptSrc(html)
	if scriptRef == "" {
		t.Fatalf("no active changelog.js <script src> found in HTML:\n%s", html)
	}
	if scriptRef != expectedScriptRef {
		t.Fatalf("served script src = %q, want %q", scriptRef, expectedScriptRef)
	}

	baseURL, err := url.Parse("http://cpa.local" + htmlPath)
	if err != nil {
		t.Fatal(err)
	}
	refURL, err := url.Parse(scriptRef)
	if err != nil {
		t.Fatal(err)
	}
	resolved := baseURL.ResolveReference(refURL)
	wantScriptPath := changelogResBase + changelogScriptPath
	if resolved.Path != wantScriptPath {
		t.Fatalf("resolved script path = %q, want %q", resolved.Path, wantScriptPath)
	}
	if v := resolved.Query().Get("v"); v != "model-transparency-20261218" {
		t.Fatalf("resolved script version = %q, want model-transparency-20261218", v)
	}

	jsRes, err := p.HandleManagement(ctx, pluginapi.ManagementRequest{
		Method: "GET",
		Path:   resolved.Path,
		Query:  resolved.Query(),
	})
	if err != nil {
		t.Fatalf("script resource route returned error: %v", err)
	}
	if jsRes.StatusCode != 200 {
		t.Fatalf("script status = %d, want 200", jsRes.StatusCode)
	}
	if ct := jsRes.Headers["Content-Type"]; len(ct) == 0 || !strings.Contains(ct[0], "javascript") {
		t.Fatalf("script Content-Type = %v, want javascript", ct)
	}
	if cc := jsRes.Headers["Cache-Control"]; len(cc) == 0 || cc[0] != "no-store" {
		t.Fatalf("script Cache-Control = %v, want no-store", cc)
	}
	if len(jsRes.Body) == 0 {
		t.Fatal("script resource body is empty")
	}
	if string(jsRes.Body) != string(changelogScript) {
		t.Fatal("script route did not serve the embedded changelog.js body")
	}
}

func extractChangelogScriptSrc(htmlText string) string {
	doc, err := html.Parse(strings.NewReader(htmlText))
	if err != nil {
		return ""
	}
	found := ""
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if found != "" {
			return
		}
		if n.Type == html.ElementNode && n.Data == "script" {
			for _, attr := range n.Attr {
				if attr.Key == "src" && strings.Contains(attr.Val, "changelog.js") {
					found = attr.Val
					return
				}
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(doc)
	return found
}

func TestExtractChangelogScriptSrcRejectsInertMarkup(t *testing.T) {
	const src = "./changelog.js?v=model-transparency-20261218"
	commented := `<!-- <script src="` + src + `" defer></script> -->`
	dataSrc := `<script data-src="` + src + `" defer></script>`
	active := `<script src="` + src + `" defer></script>`

	if got := extractChangelogScriptSrc(commented); got != "" {
		t.Fatalf("commented script must not be parsed as active, got %q", got)
	}
	if got := extractChangelogScriptSrc(dataSrc); got != "" {
		t.Fatalf("data-src script must not be parsed as active, got %q", got)
	}
	if got := extractChangelogScriptSrc(active); got != src {
		t.Fatalf("active script src = %q, want %q", got, src)
	}
}
