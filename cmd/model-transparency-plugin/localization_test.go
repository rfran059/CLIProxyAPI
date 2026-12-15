package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestChangelogFollowsCPALanguage(t *testing.T) {
	page := string(changelogPage)
	for _, needle := range []string{
		`data-i18n="managementKey"`,
		`data-i18n="viewHistory"`,
		`data-i18n-aria-label="pagerLabel"`,
		`data-i18n-aria-label="historyLabel"`,
	} {
		if !strings.Contains(page, needle) {
			t.Errorf("changelog is %q", needle)
		}
	}
	script := string(changelogScript)
	for _, needle := range []string{
		"cli-proxy-language",
		"localStorage.getItem(cpaLanguageKey)",
		"parsed?.state?.language",
		"window.addEventListener('storage'",
		"'zh-CN'",
		"en:",
		"Intl.DateTimeFormat",
		"renderHistory(true)",
	} {
		if !strings.Contains(script, needle) {
			t.Errorf("changelog is %q", needle)
		}
	}
}
func TestStoreRegistryHasBilingualLocales(t *testing.T) {
	raw, err := os.ReadFile("../store/registry-entry.json")
	mustNoErr(t, err)
	var entry struct {
		Locales map[string]struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"locales"`
	}
	mustNoErr(t, json.Unmarshal(raw, &entry))
	for _, locale := range []string{"en", "zh-CN"} {
		item, ok := entry.Locales[locale]
		if !ok || strings.TrimSpace(item.Name) == "" || strings.TrimSpace(item.Description) == "" {
			t.Errorf("store locale %q", locale)
		}
	}
}
func TestChangelogLockClearsRenderedHistory(t *testing.T) {
	script := string(changelogScript)
	start := strings.Index(script, "function resetPager()")
	if start < 0 {
		t.Fatal("resetPager must reset the pager")
	}
	rest := script[start:]
	end := strings.Index(rest, "\n}")
	if end < 0 {
		t.Fatal("resetPager must reset the pager")
	}
	body := rest[:end]
	if !strings.Contains(body, "renderHistory()") {
		t.Fatalf("resetPager %s", body)
	}
	if !strings.Contains(script, "resetPager();") {
		t.Fatal("401/403 no pager reset")
	}
}
