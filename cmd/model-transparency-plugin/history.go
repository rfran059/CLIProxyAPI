package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const (
	changePath          = "/changelog"
	changelogScriptPath = "/changelog.js"
	changelogResBase    = "/v0/resource/plugins/" + pluginName
	histS               = ".model-transparency-history.json"
	historyLimit        = 50
	histPage            = 10
)

//go:embed web/changelog.html
var changelogPage []byte

//go:embed web/changelog.js
var changelogScript []byte
var historyMu sync.Mutex

type histRun struct {
	WrittenAt     time.Time         `json:"written_at"`
	ChangedFields int               `json:"changed_fields"`
	Providers     []historyProvider `json:"providers"`
}
type historyProvider struct {
	Name    string        `json:"name"`
	Changes []ModelChange `json:"changes"`
}
type histPayload struct {
	OK         bool              `json:"ok"`
	Runs       []json.RawMessage `json:"runs"`
	Page       int               `json:"page"`
	PageSize   int               `json:"page_size"`
	TotalRuns  int               `json:"total_runs"`
	TotalPages int               `json:"total_pages"`
}

func recordHistory(path string, report *RunReport) error {
	historyMu.Lock()
	defer historyMu.Unlock()
	run := histRun{WrittenAt: time.Now().UTC(), ChangedFields: report.ChangedFields}
	for _, provider := range report.Providers {
		if len(provider.Changes) > 0 {
			run.Providers = append(run.Providers, historyProvider{Name: provider.Name, Changes: provider.Changes})
		}
	}
	entry, err := json.Marshal(run)
	if err != nil {
		return err
	}
	runs, err := readHistory(path)
	if err != nil {
		return err
	}
	if len(runs) >= historyLimit {
		runs = runs[:historyLimit-1]
	}
	runs = append([]json.RawMessage{entry}, runs...)
	staged, err := os.CreateTemp(filepath.Dir(path), ".model-transparency-history-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(staged.Name())
	writeErr := json.NewEncoder(staged).Encode(runs)
	if writeErr == nil {
		writeErr = staged.Sync()
	}
	if err := errors.Join(writeErr, staged.Close()); err != nil {
		return err
	}
	return os.Rename(staged.Name(), path)
}
func readHistory(path string) ([]json.RawMessage, error) {
	var runs = []json.RawMessage{}
	raw, err := readRegularFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return runs, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &runs); err != nil {
		return nil, err
	}
	return runs, nil
}
func (p *pluginState) historyResponse(req pluginapi.ManagementRequest) (pluginapi.ManagementResponse, error) {
	page, errPage := parseHistoryPage(req.Query.Get("page"))
	if errPage != nil {
		response, responseErr := jsonResp(http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": errPage.Error(),
		})
		response.Headers["Cache-Control"] = []string{"no-store"}
		return response, responseErr
	}
	path, err := resPath(p.cfg.ConfigPath)
	var runs []json.RawMessage
	if err == nil {
		historyMu.Lock()
		runs, err = readHistory(path + histS)
		historyMu.Unlock()
	}
	status := http.StatusOK
	var payload any = paginateHistory(runs, page)
	if err != nil {
		status = http.StatusInternalServerError
		payload = map[string]any{"ok": false, "error": "could not read model metadata change history"}
	}
	response, responseErr := jsonResp(status, payload)
	response.Headers["Cache-Control"] = []string{"no-store"}
	return response, responseErr
}
func parseHistoryPage(raw string) (int, error) {
	if raw == "" {
		return 1, nil
	}
	page, err := strconv.Atoi(raw)
	if err != nil || page < 1 {
		return 0, errors.New("page must be a positive integer")
	}
	return page, nil
}
func paginateHistory(runs []json.RawMessage, requestedPage int) histPayload {
	totalRuns := len(runs)
	totalPages := (totalRuns + histPage - 1) / histPage
	page := requestedPage
	if totalPages == 0 {
		page = 1
	} else if page > totalPages {
		page = totalPages
	}
	start := (page - 1) * histPage
	end := min(start+histPage, totalRuns)
	pageRuns := runs[start:end]
	if pageRuns == nil {
		pageRuns = []json.RawMessage{}
	}
	return histPayload{
		OK:         true,
		Runs:       pageRuns,
		Page:       page,
		PageSize:   histPage,
		TotalRuns:  totalRuns,
		TotalPages: totalPages,
	}
}
func changelogRes(contentType string, body []byte) pluginapi.ManagementResponse {
	return pluginapi.ManagementResponse{
		StatusCode: http.StatusOK,
		Headers: map[string][]string{
			"Content-Type":            {contentType},
			"Cache-Control":           {"no-store"},
			"X-Content-Type-Options":  {"nosniff"},
			"Content-Security-Policy": {"default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'"},
		},
		Body: body,
	}
}
