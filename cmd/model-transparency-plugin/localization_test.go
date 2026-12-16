package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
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

func TestDashboardAuthGenerationDelayedResponses(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed; browser-generation regression harness skipped")
	}
	cmd := exec.Command("node", filepath.Join("testdata", "dashboard_auth_test.js"))
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "DASHBOARD_AUTH_GENERATION_OK") {
		t.Fatalf("dashboard auth-generation harness failed: %v\n%s", err, out)
	}
}

func TestDashboardUsesEnglishDescriptionAndShowsReports(t *testing.T) {
	page := string(changelogPage)
	for _, needle := range []string{
		`data-i18n="overviewTitle"`,
		`data-i18n="configTitle"`,
		`data-i18n="preview"`,
		`data-i18n="syncNow"`,
		`id="last-run"`,
		`id="config-view"`,
		`lang="en"`,
		`id="remember" type="checkbox" data-i18n="rememberKey"`,
		`--bg:#0b0d11`,
		`font-size:14px`,
	} {
		if !strings.Contains(page, needle) {
			t.Errorf("dashboard is %q", needle)
		}
	}
	if strings.ContainsAny(page, "模型元数据") {
		t.Error("dashboard static page must not be Chinese-first")
	}
	if hi, ci := strings.Index(page, `id="history-section"`), strings.Index(page, `id="config"`); hi < 0 || ci < 0 || hi > ci {
		t.Error("Sync history must appear above Effective configuration")
	}
	if !strings.Contains(page, `id="config-save"`) {
		t.Error("Effective configuration must expose a save action")
	}
	script := string(changelogScript)
	for _, needle := range []string{
		"model-transparency/status",
		"model-transparency/config",
		"model-transparency/preview",
		"model-transparency/sync",
		"renderOverview",
		"renderConfig",
		"renderLastRun",
		"localStorage.setItem(storageKey, JSON.stringify(record))",
		"localStorage.getItem(storageKey)",
		"navigator.locks",
		"forgetKeyUI",
		"authGeneration",
		"detectTheme",
		"applyTheme",
		"data-theme",
	} {
		if !strings.Contains(script, needle) {
			t.Errorf("dashboard script is %q", needle)
		}
	}
	p := &pluginState{}
	resp, err := p.RegisterManagement(context.Background(), pluginapi.ManagementRegistrationRequest{})
	mustNoErr(t, err)
	found := false
	for _, r := range resp.Resources {
		if r.Path == changePath {
			found = true
			if r.Description != "Status, effective configuration, and model metadata sync history for the Model Transparency plugin." {
				t.Errorf("resource description = %q", r.Description)
			}
			for _, ch := range r.Description {
				if ch > 127 {
					t.Errorf("resource description must be plain English, got %q", r.Description)
				}
			}
		}
	}
	if !found {
		t.Fatal("changelog resource route missing")
	}
}
