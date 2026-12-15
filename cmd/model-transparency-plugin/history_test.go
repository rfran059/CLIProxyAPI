package main

import (
	"encoding/json"
	"fmt"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHistoryWritesOnly(t *testing.T) {
	var upstreamStatus atomic.Int32
	upstreamStatus.Store(http.StatusOK)
	server := nsrvT(t, func(w hw, _ *http.Request) {
		wdet(w, int(upstreamStatus.Load()), upBody)
	})
	p, path := newTestPlug(t, "always", server.URL)
	fixture := strings.Replace(testYAML("always"), "http://127.0.0.1:19001", server.URL, 1)
	mustNoErr(t, os.WriteFile(path, []byte(fixture), 0o644))
	ctx := ctxBG
	if report, err := p.runSync(ctx, syncOpts{DryRun: true}); err != nil || report.Written || report.ChangedFields == 0 {
		t.Fatalf("preview did %+v %v", report, err)
	}
	request := pluginapi.ManagementRequest{Method: "GET", Path: "/v0/management/model-transparency/changelog"}
	response, err := p.HandleManagement(ctx, request)
	var emptyRes struct {
		Runs       []histRun
		Page       int
		PageSize   int `json:"page_size"`
		TotalRuns  int `json:"total_runs"`
		TotalPages int `json:"total_pages"`
	}
	if err != nil || response.StatusCode != http.StatusOK || json.Unmarshal(response.Body, &emptyRes) != nil ||
		len(emptyRes.Runs) != 0 || emptyRes.Page != 1 || emptyRes.PageSize != histPage ||
		emptyRes.TotalRuns != 0 || emptyRes.TotalPages != 0 {
		t.Fatalf("history %s , %v", response.Body, err)
	}
	if _, err := os.Stat(path + histS); !os.IsNotExist(err) {
		t.Fatalf("preview or a %v", err)
	}
	if report, err := p.runSync(ctx, syncOpts{}); err != nil || !report.Written {
		t.Fatalf("sync did not %+v %v", report, err)
	}
	if report, err := p.runSync(ctx, syncOpts{}); err != nil || report.Written {
		t.Fatalf("second sync %+v %v", report, err)
	}
	upstreamStatus.Store(http.StatusInternalServerError)
	if _, err := p.runSync(ctx, syncOpts{}); err == nil {
		t.Fatal("sync must fail when the upstream returns an error")
	}
	reloaded, err := buildPlug([]byte(fmt.Sprintf("config_path: %q\nsync_on_start: false\n", path)), "")
	mustNoErr(t, err)
	response, err = reloaded.HandleManagement(ctx, request)
	if err != nil || response.StatusCode != 200 || response.Headers["Cache-Control"][0] != "no-store" {
		t.Fatalf("get history: %+v %v", response, err)
	}
	var result struct {
		Runs       []histRun
		Page       int
		PageSize   int `json:"page_size"`
		TotalRuns  int `json:"total_runs"`
		TotalPages int `json:"total_pages"`
	}
	if err := json.Unmarshal(response.Body, &result); err != nil || len(result.Runs) != 1 {
		t.Fatalf("want one in %s %v", response.Body, err)
	}
	if result.Page != 1 || result.PageSize != histPage || result.TotalRuns != 1 || result.TotalPages != 1 {
		t.Fatalf("unexp %+v", result)
	}
	providers := result.Runs[0].Providers
	if len(providers) != 1 || providers[0].Name != "Magpie" || len(providers[0].Changes) != 3 {
		t.Fatalf("unexp %+v", providers)
	}
	model := providers[0].Changes[1]
	if model.Name != "auto/model-b" || model.Alias != "model-b" || model.Fields[0] != (FieldChange{Field: "display-name", Before: "keep-me", After: "Model B"}) {
		t.Fatalf("unexp %+v", model)
	}
	if strings.Contains(string(response.Body), path) || strings.Contains(string(response.Body), "sk-test") {
		t.Fatalf("history %s", response.Body)
	}
	request.Method = "POST"
	if response, err := reloaded.HandleManagement(ctx, request); err != nil || response.StatusCode != 404 {
		t.Fatalf("history %+v , %v", response, err)
	}
}
func TestChangeHistoryPaginatesTenRuns(t *testing.T) {
	p, path := newTestPlug(t, "always", "")
	runs := make([]histRun, 23)
	for i := range runs {
		runs[i] = histRun{
			WrittenAt:     time.Date(2026, time.December, 2, 0, 0, i, 0, time.UTC),
			ChangedFields: i + 1,
		}
	}
	raw, err := json.Marshal(runs)
	mustNoErr(t, err)
	mustNoErr(t, os.WriteFile(path+histS, raw, 0o644))
	getPage := func(query url.Values) (histPayload, pluginapi.ManagementResponse) {
		t.Helper()
		request := pluginapi.ManagementRequest{
			Method: "GET",
			Path:   "/v0/management/model-transparency/changelog",
			Query:  query,
		}
		response, err := p.HandleManagement(ctxBG, request)
		if err != nil {
			t.Fatalf("get history %v", err)
		}
		var page histPayload
		if err := json.Unmarshal(response.Body, &page); err != nil {
			t.Fatalf("decode page: %s %v", response.Body, err)
		}
		return page, response
	}
	first, response := getPage(url.Values{})
	if response.StatusCode != http.StatusOK || len(first.Runs) != histPage ||
		first.Page != 1 || first.PageSize != histPage || first.TotalRuns != 23 || first.TotalPages != 3 {
		t.Fatalf("unexp first page: %+v, status=%d", first, response.StatusCode)
	}
	var newest histRun
	if err := json.Unmarshal(first.Runs[0], &newest); err != nil || newest.ChangedFields != 1 {
		t.Fatalf("unexp %+v %v", newest, err)
	}
	last, _ := getPage(url.Values{"page": {"3"}})
	if len(last.Runs) != 3 || last.Page != 3 || last.TotalRuns != 23 || last.TotalPages != 3 {
		t.Fatalf("unexp %+v", last)
	}
	var oldest histRun
	if err := json.Unmarshal(last.Runs[2], &oldest); err != nil || oldest.ChangedFields != 23 {
		t.Fatalf("unexp %+v %v", oldest, err)
	}
	clamped, _ := getPage(url.Values{"page": {"99"}})
	if clamped.Page != 3 || len(clamped.Runs) != 3 {
		t.Fatalf("page was not %+v", clamped)
	}
	for _, rawPage := range []string{"0", "-1", "not-a-number"} {
		page, response := getPage(url.Values{"page": {rawPage}})
		if response.StatusCode != http.StatusBadRequest || page.OK || page.Runs != nil {
			t.Fatalf("page %q rejected %+v %d", rawPage, page, response.StatusCode)
		}
	}
}
