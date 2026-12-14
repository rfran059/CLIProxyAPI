# Model Transparency Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship one locally built CPA DLL (`model-transparency-v0.1.0.dll`) that forks model-meta-sync v0.4.7's config-writing sync half and adds model-efforts' fail-open response-interceptor broadcast half, so `/v1/models` plain responses carry CPA-resolved `reasoning_efforts` and `config.yaml` carries upstream truth — with no invented levels, no second live interceptor, and the upstream's hash-guarded in-place write preserved byte-for-byte in behavior.

**Architecture:** Copy meta-sync's `plugin/` tree (minus its `go.mod`/`go.sum`) into `cmd/model-transparency-plugin/` inside the workspace module; rename its identity (plugin id, routes, backup/history suffixes, exported symbols) to `model-transparency`; extend the one C-ABI bridge to advertise `ManagementAPI` + `ResponseInterceptor` together and dispatch `MethodResponseInterceptAfter` / `MethodPluginQuiesce` / `MethodPluginShutdown` to a state held inside meta-sync's `pluginState` (levels cache + `fetchLevels`/`hostCall` test seams); port model-efforts' intercept/twin/hostcall/selfaddr files with donor envelope helpers kept as-is (spec §4A) so write and broadcast halves share one DLL, one `plugins.configs.<id>` subtree, and one lifecycle, but never read each other's outputs.

**Tech Stack:** Go 1.26.10 (toolchain at `C:\Users\rbf70\go\pkg\mod\golang.org\toolchain@v0.0.1-go1.26.10.windows-amd64\bin\go.exe`), CGO `-buildmode=c-shared` with MinGW (`C:/msys64/mingw64/bin/x86_64-w64-mingw32-gcc.exe`), workspace-local `sdk/pluginapi` + `sdk/pluginabi` (module `github.com/router-for-me/CLIProxyAPI/v8`), `gopkg.in/yaml.v3 v3.0.1`.

**Spec:** `C:\Users\rbf70\hermes workspace\cpa-pool-usage-work\docs\superpowers\specs\2026-12-13-model-transparency-design.md`

## Global Constraints

- Copy the upstream MIT `LICENSE` (© 2026 LIEGU0317) into the fork tree with its notice intact, add the fork's own copyright line, and add a `NOTICE` (or README section) naming the fork source, the donor, and the upstream repository (`github.com/LIEGU0317/cpa-plugin-model-meta-sync`).
- Keep meta-sync's cgo-always build shape (spec §7.1.4 / Q9): `abi.go` stays untagged and imports `C` unconditionally; port `selfaddr_other.go` (non-Windows twin fails open) and do NOT port `plugin_nocgo.go`.
- Schema version stays negotiated with cap 8 (`maxPluginSchemaVersion = 8`, `negotiatedPluginSchemaVersion`); never raise it — older hosts reject a newer schema.
- Writes stay in-place, hash-guarded, backed up, and diff-validated exactly as shipped (`writeConfigAtomic` re-reads and compares sha256 immediately before writing; `writeFileInPlace` truncates in place — never rename-over `config.yaml`, or the fsnotify hot reload never fires).
- Broadcast stays fail-open, fresh-only, and twin-sourced: any error returns the original body untouched; failures are never cached; an expired cache is never served; the twin is CPA's own grok-shell `/v1/models` on this process's verified own loopback listener (exact PID, concrete loopback only, ambiguity fails closed).
- No-hardcode audit: the AST audit (`audit_hardcode_token.go`, `//go:build ignore`) must pass over the ported donor files — no model-ID fragments, no bare port constants, no reasoning-level literals in the intercept path (meta-sync's `cpaThinkingLevels` write-side vocabulary filter is upstream-sanctioned and out of audit scope).
- DLL filename `-v<semver>` suffix is load-bearing (`model-transparency-v0.1.0.dll`; the host derives plugin ID + version from the filename) and the `-X main.pluginVersion` stamp mechanism is preserved.
- Route prefix is `/model-transparency`; resource routes derive from `pluginName` (`/v0/resource/plugins/model-transparency`); history suffix is `.model-transparency-history.json`; backup prefix is `.bak-modeltransparency-` at all three sites together (the `deploy-` prune exemption keys on it).
- Exported symbols are `ModelTransparencyPluginCall` / `ModelTransparencyPluginFree` / `ModelTransparencyPluginShutdown`; `cliproxy_plugin_init` sets the function-pointer table (names are internal and safe to rename).
- Version starts at `0.1.0`; repository metadata is `local/unpublished`; plugin is local/unpublished with no store entry and no logo (`pluginLogo` dropped, not hotlinked).
- Exactly one writer and one interceptor may be live: BOTH standalone DLLs (`model-meta-sync-v0.4.7.dll`, `model-efforts-v0.1.0.dll`) are disabled or removed before the fork loads (two interceptors on one response, or two sync writers on one `config.yaml`, are §3 anti-goals — copying the old subtree does NOT inert the old plugin, it is still loaded from its DLL); rollback = restore the deployment backup, remove the fork DLL, and restore BOTH originals to their RECORDED baseline states (never force-enable above baseline).
- Build environment every step: `PATH` includes `/c/msys64/mingw64/bin`, `CC=C:/msys64/mingw64/bin/x86_64-w64-mingw32-gcc.exe` (C:/ form; MSYS conversion is disabled for native `go.exe`), `GOTOOLCHAIN=local CGO_ENABLED=1 GOOS=windows GOARCH=amd64`. Without the MinGW `PATH`/`CC` pair the toolchain's `cgo.exe` exits 2 on `runtime/cgo` — the exact failure to check first if a build breaks.

## Review Focus

1. **Upstream stops declaring a level → never clears.** If a gateway drops a level from its catalog, `mode: missing` never overwrites existing `thinking.levels`, so config keeps advertising a level the upstream no longer declares; the twin then broadcasts it and clients offer an effort the provider rejects. Reasonable expectation: after a sync where `overwrite_fields` includes `thinking` (or mode is `always`), a removed level disappears from config within one sync; in ordinary `missing` mode it is retained by design (user-authored). Pinned by `TestSyncClearsRemovedThinkingLevels`, `TestSyncClearsRemovedThinkingLevelsMissingOverwrite`, and `TestSyncMissingModeRetainsRemovedLevels` in Task 5 (parsed-YAML assertions on the model's `thinking.levels`).
2. **CPA twin disappears in a future version.** If a future CPA drops the grok-shell `reasoning_efforts` shape (or the `host.http.do` callback), every intercept silently degrades to pass-through forever — no error anywhere, clients just lose levels. Reasonable expectation: the failure is observable at least in debug logs as a named stage, and nothing else breaks. Pinned by `TestTwinShapeDisappearanceFailsOpen` in Task 4 (any non-200/oversized/non-levels twin body ⇒ pass-through, zero rewrite, zero cache poison).
3. **Quiesce during an in-flight intercept.** Host quiesces for DLL replacement while an intercept is mid-twin-fetch; the spec says quiesce clears the cache and returns ok but must not stop the background loop. Reasonable expectation: the in-flight intercept completes against the old state (or passes through), never races the cache clear, and the host still proceeds with replacement. Pinned by `TestQuiesceDuringInFlightIntercept` in Task 6 (deterministic entered/release barriers under the real `fetchLevelsLive` path; run under `-race`).
4. **Config write colliding with a concurrent management save.** CPA's management save rewrites `config.yaml` between the plugin's load and its write; the pre-write hash re-read must reject the stale document instead of clobbering the save. Reasonable expectation: the run fails with `config changed while syncing; retry` (or reports the conflict) and the concurrent save's bytes survive untouched. Pinned by `TestRunSyncConflictLeavesConcurrentSave` in Task 5 (real `runSync` paused at its upstream fetch; concurrent save lands mid-run; conflict error + byte-identical survival asserted). Carried-over `TestWriteConflictRejectsStaleDocument` covers the unit underneath.
5. **Caller `Authorization` leaking off-loopback.** The twin fetch reuses the caller's `Authorization`; if self-address discovery ever degraded to a Host-header or fallback address, credentials would reach an unverified endpoint. Reasonable expectation: discovery failure means pass-through with zero `host.http.do` calls, always. Pinned by `TestTwinFetchDiscoveryFailureNeverSendsAuth` in Task 4 (carried-over `TestTwinFetchNeverUsesHostHeader` + `TestTwinFetchEnumerationFailuresNoCallback` cover adjacent cases; this one asserts the Authorization payload bytes never reach a stubbed host call).

---

### Task 1: Scaffold — copy meta-sync tree, rename identity, keep write half green

**Files:**
- Create: `cmd/model-transparency-plugin/abi.go` (copy of meta-sync `plugin/abi.go`, 8715 chars; symbol renames only in this task)
- Create: `cmd/model-transparency-plugin/main.go` (15257 chars), `cmd/model-transparency-plugin/config.go` (10970), `cmd/model-transparency-plugin/sync.go` (47348), `cmd/model-transparency-plugin/names.go` (7155), `cmd/model-transparency-plugin/history.go` (5247), `cmd/model-transparency-plugin/shared_library_unix.go` (717)
- Create: `cmd/model-transparency-plugin/web/changelog.html` (3944), `cmd/model-transparency-plugin/web/changelog.js` (11762)
- Create: `cmd/model-transparency-plugin/LICENSE` (1087, verbatim upstream), `cmd/model-transparency-plugin/NOTICE` (new)
- Create: `cmd/store/registry-entry.json` (1335, renamed copy — see Step 7; sibling of the package dir because the carried test reads `../store/...` from `cmd/model-transparency-plugin/`)
- Test: `cmd/model-transparency-plugin/apikey_test.go` (2953), `discovery_test.go` (4083), `history_test.go` (6508), `lifecycle_test.go` (3923), `localization_test.go` (1559), `metadata_test.go` (5194), `names_test.go` (11406), `proxy_test.go` (1257), `robustness_test.go` (10002), `scope_test.go` (8552), `stepfun_repro_test.go` (4729), `sync_test.go` (26252) — all verbatim copies first, identity adaptations in Steps 5–6 of this task
- Consumes: workspace module `github.com/router-for-me/CLIProxyAPI/v8` (`sdk/pluginapi`, `sdk/pluginabi`); **no** new `go.mod`/`go.sum` (meta-sync's standalone module is not copied — the fork builds inside the workspace module, spec Q1)
- Produces: `pluginName = "model-transparency"`, `pluginDisplayName = "Model Transparency"`, `pluginAuthor = "local"`, `pluginRepo = "local/unpublished"`, no `pluginLogo` const, `var pluginVersion = "0.1.0"`, `routePrefix = "/model-transparency"`, exported `ModelTransparencyPluginCall/Free/Shutdown`, `historySuffix = ".model-transparency-history.json"`, backup prefix `.bak-modeltransparency-`; `metadata()` still advertises `ManagementAPI: true` only (Task 2 extends it)

- [ ] **Step 1: Copy the tree verbatim, minus module files.** From `C:\Users\rbf70\AppData\Local\hermes\cache\scratch\meta-sync-src\plugin\` copy `abi.go`, `main.go`, `config.go`, `sync.go`, `names.go`, `history.go`, `shared_library_unix.go`, `web/changelog.html`, `web/changelog.js`, and all twelve `*_test.go` files into `cmd/model-transparency-plugin/` at identical relative paths. Copy `LICENSE` from the scratch repo root verbatim. Do **not** copy `plugin/go.mod` or `plugin/go.sum`. Create `cmd/store/registry-entry.json` (in `cmd/`, beside the new package dir) as a copy of the scratch `store/registry-entry.json` (Step 7 renames its fields). It lives there — not inside the package dir — because the carried-over test reads the literal path `../store/registry-entry.json` relative to the test file in `cmd/model-transparency-plugin/`; placing it inside the package dir would resolve to the nonexistent `cmd/model-transparency-plugin/store/` and the test would FAIL. The test itself is left byte-identical. Expected total copied: ~212k chars of source+tests+web (see inventory above); this is the task's full diff budget headroom — no task may exceed 350k chars (target) / 400k (hard).

- [ ] **Step 2: Write the failing identity test.** Append to `metadata_test.go` (before the existing tests are adapted) and rewrite the two identity tests to the new values:

```go
func TestMetadataIdentityFields(t *testing.T) {
	meta := (&pluginState{}).metadata()
	if meta.Name != "Model Transparency" {
		t.Fatalf("metadata Name = %q, want Model Transparency", meta.Name)
	}
	if meta.Version != pluginVersion {
		t.Fatalf("metadata Version = %q, want pluginVersion %q", meta.Version, pluginVersion)
	}
	if meta.Author != "local" {
		t.Fatalf("metadata Author = %q, want local", meta.Author)
	}
	if meta.GitHubRepository != "local/unpublished" {
		t.Fatalf("metadata GitHubRepository = %q, want local/unpublished", meta.GitHubRepository)
	}
	if meta.Logo != "" {
		t.Fatalf("metadata Logo = %q, want empty (no logo for local/unpublished fork)", meta.Logo)
	}
}

func TestPluginVersionDefault(t *testing.T) {
	if pluginVersion != "0.1.0" {
		t.Fatalf("pluginVersion = %q, want 0.1.0 (fork starts its own version sequence)", pluginVersion)
	}
}
```
Delete `TestMetadataLogoIsServableURL` entirely (spec §10 Q2: rewritten, not updated — both identity tests assert upstream-specifics).

- [ ] **Step 3: Run to confirm RED.** Run: `PATH="/c/msys64/mingw64/bin:$PATH" CC=C:/msys64/mingw64/bin/x86_64-w64-mingw32-gcc.exe GOTOOLCHAIN=local CGO_ENABLED=1 GOOS=windows GOARCH=amd64 C:/Users/rbf70/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.10.windows-amd64/bin/go.exe test -count=1 -run 'TestMetadataIdentityFields|TestPluginVersionDefault' ./cmd/model-transparency-plugin/` from the workspace root. Expected: FAIL — `metadata Name = "Model Meta Sync"`, `pluginVersion = "0.4.7"`, `metadata Logo` non-empty.

- [ ] **Step 4: Rename identity in `main.go` + symbols in `abi.go`.** In `main.go`: set `pluginName = "model-transparency"`, `pluginDisplayName = "Model Transparency"`, `pluginAuthor = "local"`, `pluginRepo = "local/unpublished"`, delete the `pluginLogo` const and its comment, set `routePrefix = "/model-transparency"`, set `var pluginVersion = "0.1.0"` and update the `-ldflags` doc comment example to `0.1.0`. In `metadata()` delete the `Logo: pluginLogo,` line (field stays zero-value). In `abi.go`: rename the three `extern` declarations, the three `//export` directives, the three function names, and the three `plugin.call/free_buffer/shutdown` assignments to `ModelTransparencyPluginCall/Free/Shutdown`. In `shared_library_unix.go`: rename the extern, `model_meta_sync_shared_object_path` → `model_transparency_shared_object_path`, and its call site. In `beginPluginCall` error strings (`abi.go:255,258`): `model-meta-sync plugin is shutting down` → `model-transparency plugin is shutting down`; `model-meta-sync plugin is not registered` → `model-transparency plugin is not registered`. Log prefixes: `main.go:324,395,412` and `sync.go:1050` `[model-meta-sync]` → `[model-transparency]`. UA string `sync.go:360`: `cpa-model-meta-sync/` → `cpa-model-transparency/`.

- [ ] **Step 5: Rename routes, suffixes, and web strings.** `history.go`: `historySuffix = ".model-transparency-history.json"`; `os.CreateTemp` prefix `".model-transparency-history-*.tmp"` (line 79); `changelogResourceBase` already derives from `pluginName` — no edit. `sync.go`: all three backup sites together — `".bak-modeltransparency-%s"` (1464), `".bak-modeltransparency-%s-%d"` (1471), `prefix := filepath.Base(configPath) + ".bak-modeltransparency-"` (1537) — so the `deploy-` exemption at 1548 keeps keying on the same prefix; staged temp prefix `".config-modeltransparency-*.yaml"` (1477). `web/changelog.html`: `<title>Model Meta Sync</title>` → `<title>Model Transparency</title>` and `<h1>Model Meta Sync</h1>` → `<h1>Model Transparency</h1>`. `web/changelog.js`: `historyURL = '../../../management/model-meta-sync/changelog'` → `'../../../management/model-transparency/changelog'`; `sessionKey = 'model-meta-sync.management-key'` → `'model-transparency.management-key'`; `documentTitle: 'Model Meta Sync · 模型元数据同步'` → `'Model Transparency · 模型元数据同步'`.

- [ ] **Step 6: Adapt the carried-over tests' identity assertions.** `lifecycle_test.go:46,78,120`: `ModelMetaSyncPluginShutdown()` → `ModelTransparencyPluginShutdown()`. `history_test.go:37,124`: `Path: "/v0/management/model-meta-sync/changelog"` → `"/v0/management/model-transparency/changelog"` (the handler strips `/v0/management` and matches `routePrefix+"/changelog"`). `robustness_test.go:81,134,141,162` and `sync_test.go:466,471,483`: `.bak-modelmetasync-` → `.bak-modeltransparency-` in every `filepath.Glob` / fixture string. `localization_test.go`: unchanged byte-for-byte (asserts hooks, not identity). It reads the literal path `../store/registry-entry.json` relative to `cmd/model-transparency-plugin/`, i.e. `cmd/store/registry-entry.json` — Step 1 creates the fixture at exactly that path and Step 7 renames its fields, keeping the test valid without editing it. `metadata_test.go`: `TestConfigFieldsCoverConfigKeys` and `TestConfigFieldDefaultsMatchParser` unchanged.

- [ ] **Step 7: Rename `cmd/store/registry-entry.json` fields.** Set `"id": "model-transparency"`, `"name": "Model Transparency"`, `"author": "local"`, `"repository": "local/unpublished"`, delete `"logo"` and `"homepage"`, keep `"license": "MIT"`, `"tags"`, and both `locales` blocks with `name` updated to `Model Transparency` (en) / `模型元数据同步`→ keep zh-CN name as-is (it describes the function, not the brand). Descriptions unchanged.

- [ ] **Step 8: Add `NOTICE` + fork copyright line.** Create `NOTICE`:
```
Model Transparency is a fork of cpa-plugin-model-meta-sync v0.4.7
(https://github.com/LIEGU0317/cpa-plugin-model-meta-sync), MIT-licensed,
© 2026 LIEGU0317 — see LICENSE.
The response-interceptor broadcast half is ported from the local,
unpublished model-efforts plugin (same owner; no third-party attribution).
New code © the fork maintainer.
```
Append to `LICENSE` after the upstream text: `Fork modifications © the fork maintainer.` Do not alter LIEGU0317's copyright line.

- [ ] **Step 9: Run the copied suite — expect GREEN except the known Windows case.** Run: `PATH="/c/msys64/mingw64/bin:$PATH" CC=C:/msys64/mingw64/bin/x86_64-w64-mingw32-gcc.exe GOTOOLCHAIN=local CGO_ENABLED=1 GOOS=windows GOARCH=amd64 C:/Users/rbf70/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.10.windows-amd64/bin/go.exe test -count=1 ./cmd/model-transparency-plugin/` from the workspace root. Expected: `ok` for the package, **except** `TestFailedWriteIsRecordedInStatus` which FAILs on Windows (MSYS `chmod 0555` does not block writes for this user — verified pre-existing against the scratch tree: the same test fails there; it skips only when `os.Geteuid()==0`). Record it as a known pre-existing Windows failure; do not fix it here and do not let it mask other failures. Verify with: `... test -count=1 -skip 'TestFailedWriteIsRecordedInStatus' ./cmd/model-transparency-plugin/` → Expected: `ok`.

- [ ] **Step 10: Vet + format check.** Run: `... go vet ./cmd/model-transparency-plugin/` and `... gofmt -l cmd/model-transparency-plugin/`. Expected: vet silent (exit 0), `gofmt -l` prints nothing.

- [ ] **Step 11: Commit (scoped).** Commit diff estimate: **~215k chars** (212k copied + ~3k rename/NOTICE edits) — under the 350k target. `git add cmd/model-transparency-plugin/ cmd/store/registry-entry.json` then `git commit -m "fork: copy model-meta-sync v0.4.7 write half as model-transparency 0.1.0"`.

- [ ] **Step 12: Judge-gate.** Run `judge_check` with goal "Fork scaffolded: identity renamed, upstream suite green (minus known Windows chmod case)", `test_command` = the Step 9 `test -skip` command, `test_output` = its `ok` line.

### Task 2: ABI merge core — one bridge, both capabilities, quiesce/shutdown dispatch

**Files:**
- Modify: `cmd/model-transparency-plugin/abi.go` (8715 chars; +~4k for preamble helpers, capability field, three new dispatch cases)
- Modify: `cmd/model-transparency-plugin/main.go` (`pluginState` gains levels cache + seams, ~+1.5k)
- Test: `cmd/model-transparency-plugin/lifecycle_test.go` (3923; extended), `cmd/model-transparency-plugin/merge_test.go` (new, Task 3 owns content — this task creates it with registration/dispatch tests only)
- Consumes: Task 1's `handleABIMethod`, `abiRegistration`, `abiCapabilities{ManagementAPI}`, `beginPluginCall`, `buildPlugin`; donor shapes from `cmd/model-efforts-plugin/plugin.go:39-57,100-109` (dead `stored_host` helpers — **not** ported), `plugin_hostcall.go:28-46,74-76,81-116` (live `hostcall_*` TU store — rewired, not copied), `plugin.go:209-213` (quiesce clears cache)
- Produces (exact signatures every later task uses):
  - `type abiCapabilities struct { ManagementAPI bool \`json:"management_api"\`; ResponseInterceptor bool \`json:"response_interceptor"\` }`
  - `func (p *pluginState) handleResponseIntercept(request []byte) ([]byte, error)` — Task 3 implements the body; Task 2 wires dispatch only
  - `func (p *pluginState) clearLevelsCache()` — locks `p.mu`, sets `p.levels = levelsCache{}`
  - State on `pluginState` (inside the struct, never package-level — spec §7.2 in-flight rule): `levels levelsCache`, `now func() time.Time`, `fetchLevels func(ctx context.Context, headers http.Header, callbackID string) (map[string][]string, error)`, `hostCall func(method string, payload []byte) ([]byte, error)` — same field names/types as donor `plugin.go:139-143`, moved into the struct
  - `type levelsCache struct { byModel map[string][]string; fetchedAt time.Time }` (donor `plugin.go:125-128`, verbatim)
  - Preamble static helpers in `abi.go`: `abi_hostcall_store(const cliproxy_host_api*)`, `abi_hostcall_call(...)`, `abi_hostcall_free(...)` — the donor's `hostcall_store/call/free` bodies moved into `abi.go`'s preamble under `abi_` names; `func setABIHostAPI(host *C.cliproxy_host_api)` Go wrapper called from `cliproxy_plugin_init`; `func hostCallLive(method string, payload []byte) ([]byte, error)` — defined in THIS task (Step 4) in `abi.go` (same TU as the preamble helpers; donor `plugin_hostcall.go:81-116` verbatim except `C.hostcall_*` → `C.abi_hostcall_*`); `buildPlugin` wires `p.hostCall = hostCallLive` here. Task 4 defines NO hostcall symbol. `cliproxy_plugin_init` calls `setABIHostAPI(host)`; `ModelTransparencyPluginShutdown` nils the store via `C.abi_hostcall_store(nil)` before `stopBackground()` — one store, one accessor, reset on shutdown (spec §7.1.1 Builder's call Q4)
  - Dispatch: `handleABIMethod` gains `case pluginabi.MethodResponseInterceptAfter:` → `p.handleResponseIntercept(request)`; `case pluginabi.MethodPluginQuiesce:` → `p.clearLevelsCache(); return abiOKEnvelope(struct{}{})` (background loop **not** stopped — spec §7.2); `case pluginabi.MethodPluginShutdown:` → `p.clearLevelsCache(); stopBackground(); return abiOKEnvelope(struct{}{})` (mirrors the C shutdown path; meta-sync lacked this RPC case)

- [ ] **Step 1: Write the failing registration/dispatch tests** in a new `merge_test.go`:

```go
package main

import (
	"encoding/json"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
)

func TestRegistrationAdvertisesBothCapabilities(t *testing.T) {
	request, _ := json.Marshal(abiLifecycleRequest{ConfigYAML: []byte("sync_on_start: false\n"), SchemaVersion: 11})
	raw, err := handleRegister(request)
	if err != nil {
		t.Fatal(err)
	}
	defer ModelTransparencyPluginShutdown()
	var env abiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("envelope: %v %+v", err, env.Error)
	}
	var reg abiRegistration
	if err := json.Unmarshal(env.Result, &reg); err != nil {
		t.Fatal(err)
	}
	if !reg.Capabilities.ManagementAPI {
		t.Fatal("management_api capability not declared")
	}
	if !reg.Capabilities.ResponseInterceptor {
		t.Fatal("response_interceptor capability not declared")
	}
	if reg.SchemaVersion != 8 {
		t.Fatalf("schema = %d, want 8 (cap must not rise)", reg.SchemaVersion)
	}
}

func TestUnknownMethodErrors(t *testing.T) {
	raw, _ := handleABIMethod(nil, "no.such.method", nil)
	var env abiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.OK || env.Error == nil || env.Error.Code != "unknown_method" {
		t.Fatalf("expected unknown_method envelope, got %s", raw)
	}
}

func TestQuiesceClearsLevelsCache(t *testing.T) {
	p, err := buildPlugin([]byte("sync_on_start: false\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	p.levels = levelsCache{byModel: map[string][]string{"m1": {"low"}}, fetchedAt: p.now()}
	abiState.Lock()
	abiState.plugin = p
	abiState.Unlock()
	defer ModelTransparencyPluginShutdown()
	raw, err := handleABIMethod(nil, pluginabi.MethodPluginQuiesce, nil)
	if err != nil {
		t.Fatal(err)
	}
	var env abiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("quiesce envelope: %v %+v", err, env.Error)
	}
	p.mu.Lock()
	empty := len(p.levels.byModel) == 0
	p.mu.Unlock()
	if !empty {
		t.Fatal("quiesce must clear the levels cache (spec §7.2)")
	}
	// Background loop is deliberately NOT stopped on quiesce (spec §7.2):
	// a fresh registration restarts it, and rollback re-registers it.
	p2, err := buildPlugin([]byte("sync_on_start: false\ninterval_minutes: 5\nconfig_path: /nonexistent\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	abiState.Lock()
	abiState.plugin = p2
	abiState.Unlock()
	activeBackground.Lock()
	stop := activeBackground.stop
	activeBackground.Unlock()
	if stop == nil {
		t.Fatal("background loop was not started (interval fixture)")
	}
	if _, err := handleABIMethod(nil, pluginabi.MethodPluginQuiesce, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stop:
		t.Fatal("quiesce stopped the background loop (§7.2 forbids it)")
	default:
	}
}
```
(`TestShutdownStopsBackgroundLoop` carried over from Task 1 is the contrast: shutdown *does* close `stop`.)

- [ ] **Step 2: Run to confirm RED.** Run the Task 1 command with `-run 'TestRegistrationAdvertisesBothCapabilities|TestUnknownMethodErrors|TestQuiesceClearsLevelsCache' ./cmd/model-transparency-plugin/`. Expected: FAIL — `response_interceptor capability not declared`; `TestQuiesceClearsLevelsCache` hits `unknown_method` (no quiesce case yet); `levels`/`now` fields undefined (compile error is the RED signal here — acceptable because the type does not exist yet).

- [ ] **Step 3: Land the donor pure-Go trinity + envelope helpers in `abi.go` (spec §4A: keep donor helpers as-is — smaller diff). Every later task consumes these; defining them here (before first use) is what keeps Tasks 2–4 compilable at each gate.** Append to `abi.go` verbatim from donor `plugin_hostcall.go:60-69,123-167,174-208` and `plugin.go:100-109`: `type simpleError struct{ msg string }` + `func (e *simpleError) Error() string`, the four error vars `errNoHost`/`errNoAuth`/`errTwinBadStatus`/`errHostUnavailable` (exact donor messages), `func mergeReasoningEfforts(body []byte, levels map[string][]string) ([]byte, bool)` (`plugin_hostcall.go:123-167`), `func debugLog(stage string, err error)` (`:174-183`; env var stays `MODEL_EFFORTS_DEBUG` per spec Q7 default) + ONE fork-only seam added by this task: `var debugSink io.Writer = os.Stderr` and `debugLog` writes to `debugSink` instead of `os.Stderr` directly (production behavior unchanged; Task 4's pin swaps the sink — see Task 4 Step 1. `io` joins `abi.go`'s imports.), `type envelope`/`envelopeError`, `func okEnvelope`/`errorEnvelope`. Do **not** port `writeResponse` (meta-sync's `writeABIResponse` already serves the C entry), donor `registration`/`pluginRegistration()`/`handlePluginMethod` (dropped in favour of `abiRegistration`/`handleRegister`, §4A), nor `setHostcallHostAPI` (superseded by `setABIHostAPI`, Step 4). Task 3's intercept uses `okEnvelope` (its `pass()` returns `okEnvelope(pluginapi.ResponseInterceptResponse{})`, donor `plugin_intercept.go:25`); Task 4 defines **no** symbol — its `plugin_hostcall.go` is deleted from the plan (see Task 4 header).

- [ ] **Step 4: Unify the stored host API in `abi.go`'s preamble (Q4).** Add to the cgo preamble, after the existing typedefs:
```c
static const cliproxy_host_api* abi_stored_host;
static void abi_hostcall_store(const cliproxy_host_api* host) { abi_stored_host = host; }
static int abi_hostcall_call(const char* method, const uint8_t* req, size_t req_len, cliproxy_buffer* resp) {
	if (abi_stored_host == NULL || abi_stored_host->call == NULL) { return -1; }
	return abi_stored_host->call(abi_stored_host->host_ctx, method, req, req_len, resp);
}
static void abi_hostcall_free(void* ptr, size_t len) {
	if (abi_stored_host == NULL || abi_stored_host->free_buffer == NULL) { return; }
	abi_stored_host->free_buffer(ptr, len);
}
```
Add Go wrapper `func setABIHostAPI(host *C.cliproxy_host_api) { C.abi_hostcall_store(host) }` and call it in `cliproxy_plugin_init` beside the existing `abiState.host = host`. Append `func hostCallLive(method string, payload []byte) ([]byte, error)` here (donor `plugin_hostcall.go:81-116` verbatim except `C.hostcall_call` → `C.abi_hostcall_call`, `C.hostcall_free` → `C.abi_hostcall_free`, envelope type = Step 3's `envelope`), so it compiles in the same TU as the static helpers. In `ModelTransparencyPluginShutdown`, after `abiState.host = nil`, add `C.abi_hostcall_store(nil)` before `stopBackground()`. (Donor's dead `stored_host`/`call_stored_host`/`free_stored_host_buffer` from `plugin.go:39-57` are never ported — only `plugin_hostcall.go`'s TU store bodies move, under `abi_` names, into this one preamble.)

- [ ] **Step 5: Extend capabilities + dispatch.** `abiCapabilities` gains `ResponseInterceptor bool \`json:"response_interceptor"\``. `handleRegister` sets both `ManagementAPI: true, ResponseInterceptor: true`. In `handleABIMethod`'s second switch add:
```go
case pluginabi.MethodResponseInterceptAfter:
	return p.handleResponseIntercept(request)
case pluginabi.MethodPluginQuiesce:
	p.clearLevelsCache()
	return abiOKEnvelope(struct{}{})
case pluginabi.MethodPluginShutdown:
	p.clearLevelsCache()
	stopBackground()
	return abiOKEnvelope(struct{}{})
```
Quiesce/shutdown go through the existing `beginPluginCall` guard (in-flight `WaitGroup` still attributes the call); if not registered they return the existing `plugin_error` path — that matches host semantics (quiesce-unsupported also proceeds, spec §7.2).

- [ ] **Step 6: Grow `pluginState` (spec §7.3).** In `main.go` add to the struct: `levels levelsCache`, `now func() time.Time`, `fetchLevels func(ctx context.Context, headers http.Header, callbackID string) (map[string][]string, error)`, `hostCall func(method string, payload []byte) ([]byte, error)`. Add `type levelsCache struct { byModel map[string][]string; fetchedAt time.Time }` and `const levelsCacheTTL = 30 * time.Second` (donor `plugin.go:87`). In `buildPlugin`, after constructing `p`, wire defaults: `p.now = time.Now; p.hostCall = hostCallLive` (both defined in this task — Steps 3–4). `p.fetchLevels` gets the ONE sanctioned temporary seam: `p.fetchLevels = func(context.Context, http.Header, string) (map[string][]string, error) { return nil, errNoHost }` (fail-open; `errNoHost` from Step 3). Task 3 Step 5 replaces this single assignment with `p.fetchLevels = p.fetchLevelsLive` and deletes the stub func — exactly one replacement, owned by Task 3. Add `func (p *pluginState) clearLevelsCache()` locking `p.mu`. Add the pass-through stub `func (p *pluginState) handleResponseIntercept(request []byte) ([]byte, error) { return okEnvelope(pluginapi.ResponseInterceptResponse{}) }` — Task 3 Step 5 replaces its body in `plugin_intercept.go` and deletes this stub.

- [ ] **Step 7: Run to confirm GREEN.** Run: `... go test -count=1 -run 'TestRegistrationAdvertisesBothCapabilities|TestUnknownMethodErrors|TestQuiesceClearsLevelsCache|TestHandleRegisterAdvertisesNegotiatedSchema|TestNegotiatedPluginSchemaVersion' ./cmd/model-transparency-plugin/` (Task 1 env prefix). Expected: all PASS, including carried-over schema-cap tests (`SchemaVersion == 8` for hosts 0/7/8/11/12).

- [ ] **Step 8: Full package check.** `... go test -count=1 -skip 'TestFailedWriteIsRecordedInStatus' ./cmd/model-transparency-plugin/ && ... go vet ./cmd/model-transparency-plugin/`. Expected: `ok`, vet silent.

- [ ] **Step 9: Commit (scoped).** Commit diff estimate: **~6k chars** (`abi.go` +~4k, `main.go` +~1.5k, `merge_test.go` +~2.5k, minus edits). `git add cmd/model-transparency-plugin/abi.go cmd/model-transparency-plugin/main.go cmd/model-transparency-plugin/merge_test.go` then `git commit -m "feat: one ABI bridge advertising management_api + response_interceptor, quiesce/shutdown dispatch"`.

- [ ] **Step 10: Judge-gate.** `judge_check` with goal "one bridge, both capabilities, schema cap 8", test command = Step 7 command, output = its PASS lines.

### Task 3: Intercept + twin port — `handleResponseIntercept`, `fetchLevelsLive`, twin parse (logic unchanged)

**Files:**
- Create: `cmd/model-transparency-plugin/plugin_intercept.go` (donor `plugin_intercept.go`, 10775 chars, ported)
- Create: `cmd/model-transparency-plugin/plugin_twin.go` (donor `plugin_twin.go`, 8187)
- Create: `cmd/model-transparency-plugin/selfaddr_windows.go` (3488), `cmd/model-transparency-plugin/selfaddr_other.go` (221)
- Modify: `cmd/model-transparency-plugin/main.go` (replace Task 2's `handleResponseIntercept` stub + `fetchLevels` stub wiring; +~0.3k net)
- Test: `cmd/model-transparency-plugin/plugin_test.go` (donor `plugin_test.go`, 21560 — copied and adapted in Steps 2/6)
- Consumes: Task 2's `pluginState.levels/now/fetchLevels/hostCall`, `okEnvelope`, `levelsCacheTTL`, `handleABIMethod` dispatch; SDK `pluginapi.ResponseInterceptRequest/Response`, `pluginapi.ResponseInterceptKindModelList`, `pluginabi.MethodHostHTTPDo`
- Produces: `func (p *pluginState) handleResponseIntercept(request []byte) ([]byte, error)` (real body), `func (p *pluginState) fetchLevelsLive(ctx context.Context, headers http.Header, callbackID string) (map[string][]string, error)`, `func (p *pluginState) fetchLevelsFromTwin(ctx context.Context, headers http.Header, callbackID string) (map[string][]string, error)`, `func parseLevels(body []byte) (map[string][]string, error)`, `mergeReasoningEfforts` (defined in Task 2 Step 3 — referenced, not defined here), `func isGrokShellUA(ua string) bool`, `func cloneHeader(h http.Header) http.Header`, `func mapHeader(h http.Header) map[string][]string`, `type twinEntry`/`twinResponse` (donor `plugin_twin.go:21-28`), `const maxTwinBodyBytes = 4 << 20`, `const maxInterceptBodySize = 8 << 20`, `const hostCallbackIDJSON = "host_callback_id"`, errors `errNoHost`/`errNoAuth`/`errTwinBadStatus`/`errHostUnavailable` (defined in Task 2 Step 3 — Task 3 only references them; `mergeReasoningEfforts` likewise defined in Task 2 Step 3, NOT here)

State-move rule (spec §7.2/§7.3 — the one structural change to donor code): every `pluginState.X` reference in donor files becomes `p.X` (donor package-level `var pluginState` → method receiver). Donor `pluginState.now()` → `p.now()`, `pluginState.fetchLevels(...)` → `p.fetchLevels(...)`, `pluginState.hostCall(...)` → `p.hostCall(...)`, `pluginState.cache` → `p.levels`, `pluginState.Lock()` → `p.mu.Lock()`. Donor `init()` wiring (`plugin.go:145-149`) is deleted; `buildPlugin` (Task 2 Step 6) wires defaults. `selfAddressFn`/`enumerateTcpTablesFn` stay package-level vars exactly as donor (test seams, spec §7.3 names only the two `pluginState` seams as moving).

- [ ] **Step 1: Copy the four donor files verbatim.** Copy `plugin_intercept.go`, `plugin_twin.go`, `selfaddr_windows.go`, `selfaddr_other.go` from `cmd/model-efforts-plugin/` into the fork at identical names. Do not copy `plugin.go` (its registration/bridge is Task 2's territory), `plugin_hostcall.go` (never created — its parts landed in Task 2), `plugin_nocgo.go` (Q9: skipped), or `plugin_test.go` yet (Step 4).

- [ ] **Step 2: Run to confirm RED (verbatim copy does not compile).** Immediately after Step 1's copy, before any edit: run `... go vet ./cmd/model-transparency-plugin/` — Expected: FAIL listing `pluginState` undefined / receiver mismatches (donor files reference the package-level `var pluginState` that the fork does not have). This is the RED evidence for the state-move; do not commit this state.

- [ ] **Step 3: Apply the state-move + build-tag edits.** In `plugin_intercept.go`: `handleResponseIntercept(request []byte)` → `func (p *pluginState) handleResponseIntercept(request []byte) ([]byte, error)`; `pluginState.fetchLevels(ctx, cloneHeader(...), req.HostCallbackID)` → `p.fetchLevels(ctx, cloneHeader(req.RequestHeaders), req.HostCallbackID)`; keep `//go:build cgo` on all three cgo files (donor already carries it; fork matches). In `plugin_twin.go`: both functions become methods on `*pluginState`; `pluginState.Lock()/cache/now()/hostCall` → `p.mu.Lock()/p.levels/p.now()/p.hostCall`; `fetchLevelsLive`'s cache-read block keeps donor semantics byte-for-byte (fresh-only: `if len(cached.byModel) > 0 && p.now().Sub(cached.fetchedAt) < levelsCacheTTL` serve, else fetch, error propagates, never serve expired). In `selfaddr_windows.go`: `debugLog` calls stay (defined in Task 2 Step 3); `enumerateTcpTablesFn = enumerateTcpTables` init stays. In `selfaddr_other.go`: unchanged (`return ""`). `p.hostCall = hostCallLive` from Task 2 Step 6 stays as-is (live since Task 2 — no hostcall work remains for Task 4).

- [ ] **Step 4: Copy + adapt the donor test suite.** Copy `plugin_test.go` (21560 chars, `//go:build cgo`) to `plugin_test.go` in the fork. Adaptations (every occurrence, no logic changes):
  - `unwrapResult`: `var env envelope` stays (Task 2 Step 3 landed donor `envelope`); unchanged.
  - `stubFetch` helper → method form: `prev := p.fetchLevels; p.fetchLevels = func(...)...` operating on a `*pluginState` built by `buildPlugin([]byte("sync_on_start: false\n"), "")`; register it in `abiState` for `interceptRequest`.
  - `interceptRequest`: drives `handleABIMethod(nil, pluginabi.MethodResponseInterceptAfter, payload)` instead of donor `handlePluginMethod(...)`; `handlePluginMethod` does not exist in the fork. `TestRegistrationDeclaresResponseInterceptor` and `TestUnknownMethodErrors` are **deleted** here (superseded by Task 2's `TestRegistrationAdvertisesBothCapabilities`/`TestUnknownMethodErrors` in `merge_test.go`).
  - All `pluginState.` references in tests → the test's `*pluginState` instance `p.` (donor tests mutate the package var directly: `pluginState.cache = levelsCache{}`, `pluginState.now = ...`, `pluginState.hostCall = ...`, `selfAddressFn = ...` — `selfAddressFn` stays package-level, the rest move to `p`).
  - Every other test body, fixture (`plainListBody`), and assertion is carried over verbatim: `TestModelListInterceptInjectsLevels` (model-a gains `[{value:low},{value:high}]`, model-b untouched), `TestExecutionKindPassesThrough`, `TestGrokUARequestPassThrough` (donor name `TestGrokUARequestPassesThrough`), `TestFetchFailurePassesThrough`, `TestMergeModelsKeyAndMalformed`, `TestParseLevelsNormalizes` (`{"value":" Low "},{"value":"low"},{"value":"HIGH"}` → `["low","high"]`), `TestParseLevelsRejectsBlankElementWholesale`, `TestFetchLevelsCacheAndStale` (30 s TTL, expired+failure propagates, recovery picks up `high`), `TestTwinFetchNeverUsesHostHeader`, `TestParseListener*` (5 tests), `TestSelectSingleCandidateAmbiguity`, `TestCollectListenersCheckedRejectsTruncated`, `TestParseLevelsMalformedShapesIsolatedPerModel` (8 bad shapes), `TestParseLevelsMalformedEntriesIsolated`, `TestTwinFetchEnumerationFailuresNoCallback` (4 cases, zero host calls).

- [ ] **Step 5: Replace the two Task 2 seams (the only temporary seams in the plan).** (a) Delete the pass-through stub `handleResponseIntercept` in `main.go` — Task 3's real method in `plugin_intercept.go` replaces it (same signature, no duplicate at any commit). (b) In `buildPlugin`, replace the single assignment `p.fetchLevels = func(...) { return nil, errNoHost }` with `p.fetchLevels = p.fetchLevelsLive` and delete the stub func literal. `p.hostCall = hostCallLive` (Task 2) is untouched.

- [ ] **Step 6: Run to confirm GREEN.** Run: `... go test -count=1 -run 'TestModelListInterceptInjectsLevels|TestExecutionKindPassesThrough|TestGrokUARequestPassesThrough|TestFetchFailurePassesThrough|TestMergeModelsKeyAndMalformed|TestParseLevels|TestFetchLevelsCacheAndStale|TestTwinFetch|TestParseListener|TestSelectSingleCandidate|TestCollectListeners' ./cmd/model-transparency-plugin/` (Task 1 env prefix). Expected: all PASS. Then full package: `... go test -count=1 -skip 'TestFailedWriteIsRecordedInStatus' ./cmd/model-transparency-plugin/` → `ok` (`TestFetchLevelsCacheAndStale`/`TestTwinFetch*` stub `p.hostCall`/`selfAddressFn`, so they pass without any live host; `hostCallLive` itself has no unit test — it is exercised only in Task 7 smoke).

- [ ] **Step 7: Vet + format.** `... go vet ./cmd/model-transparency-plugin/` silent; `gofmt -l cmd/model-transparency-plugin/` empty.

- [ ] **Step 8: Commit (scoped).** Commit diff estimate: **~47k chars** (10775+8187+3488+221 copied + 21560 adapted tests + ~1k state-move edits). `git add cmd/model-transparency-plugin/plugin_intercept.go cmd/model-transparency-plugin/plugin_twin.go cmd/model-transparency-plugin/selfaddr_windows.go cmd/model-transparency-plugin/selfaddr_other.go cmd/model-transparency-plugin/plugin_test.go cmd/model-transparency-plugin/main.go` then `git commit -m "feat: port model-efforts intercept/twin/selfaddr onto pluginState (logic unchanged)"`.

- [ ] **Step 9: Judge-gate.** `judge_check` goal "intercept/twin ported, donor suite green on fork state", test command = Step 6 full-package command, output = `ok` line.

### Task 4: Review Focus pins — twin disappearance (intercept-level) and Authorization non-leak

This task defines **no production symbol**. Everything hostcall-shaped (`hostCallLive`, `mergeReasoningEfforts`, `debugLog`, the four sentinel errors, donor `envelope` helpers) landed in Task 2 Steps 3–4; the donor `plugin_hostcall.go` file is **never created** in the fork (its preamble is Task 2 Step 4's `abi_*` helpers, its pure-Go parts are Task 2 Step 3). This task's deliverable is two behavior pins driven through the real dispatch + live `fetchLevelsLive` path (only the host boundary `p.hostCall` and the discovery seam `selfAddressFn` are stubbed), plus the cross-half composition test — each independently testable, worth its own review gate because a green twin/auth pin is the license to roll out Task 7.

**Files:**
- Test: `cmd/model-transparency-plugin/plugin_test.go` (+2 pinning tests, ~6k); `cmd/model-transparency-plugin/merge_test.go` (cross-half test, ~1.5k)
- Consumes: Task 2's `hostCallLive` wiring / `mergeReasoningEfforts` / `errHostUnavailable`; Task 3's `handleResponseIntercept` / `fetchLevelsLive` / `fetchLevelsFromTwin` / `parseLevels`
- Produces: no new symbols; pinned contracts — (i) twin disappearance ⇒ pass-through + cache unchanged + empty-success never cached-fresh + recovery, (ii) discovery failure ⇒ zero `host.http.do` calls, with a verified-loopback positive control ⇒ exactly one call.

- [ ] **Step 1: Write the twin-disappearance pin (Review Focus #2) at intercept level** (append to `plugin_test.go`). FIRST: ensure `plugin_test.go` imports `bytes` + `strings` (donor copy already imports `strings` — verified; add `bytes` before any test command in this task). Drive `handleABIMethod(pluginabi.MethodResponseInterceptAfter)` with the real `p.fetchLevels` (`fetchLevelsLive`); stub only `p.hostCall` + `selfAddressFn`. `MODEL_EFFORTS_DEBUG` is set AND the fork's injectable `debugSink` (Task 2 Step 3) is swapped for a `bytes.Buffer` — the stage strings are asserted in-test below (no subprocess, no Task 7 delegation).

```go
// interceptForTest drives the real dispatch with a plain model_list request.
func interceptForTest(t *testing.T, p *pluginState) pluginapi.ResponseInterceptResponse {
	t.Helper()
	abiState.Lock()
	abiState.plugin = p
	abiState.Unlock()
	payload, _ := json.Marshal(rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
		Kind: pluginapi.ResponseInterceptKindModelList, Body: []byte(plainListBody),
		RequestHeaders: http.Header{"User-Agent": {"some-client"}, "Authorization": {"Bearer test"}},
	}})
	raw, err := handleABIMethod(nil, pluginabi.MethodResponseInterceptAfter, payload)
	if err != nil {
		t.Fatal(err)
	}
	var env abiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("intercept envelope: %v %+v", err, env.Error)
	}
	var resp pluginapi.ResponseInterceptResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestTwinShapeDisappearanceFailsOpen(t *testing.T) {
	t.Setenv("MODEL_EFFORTS_DEBUG", "1")
	var logBuf bytes.Buffer
	prevSink := debugSink
	debugSink = &logBuf
	defer func() { debugSink = prevSink }()
	p, err := buildPlugin([]byte("sync_on_start: false\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer ModelTransparencyPluginShutdown()
	prevSelf := selfAddressFn
	selfAddressFn = func() string { return "127.0.0.1:8888" }
	defer func() { selfAddressFn = prevSelf }()
	cases := map[string]struct {
		status int
		body   []byte
	}{
		"non-200":   {502, []byte(`{"data":[{"id":"model-a","reasoning_efforts":[{"value":"low"}]}]}`)},
		"oversized": {200, make([]byte, maxTwinBodyBytes+1)},
		"not json":  {200, []byte(`{nope`)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p.hostCall = func(string, []byte) ([]byte, error) {
				return json.Marshal(pluginapi.HTTPResponse{StatusCode: tc.status, Body: tc.body})
			}
			p.mu.Lock()
			p.levels = levelsCache{}
			p.mu.Unlock()
			logBuf.Reset()
			resp := interceptForTest(t, p)
			if len(resp.Body) != 0 {
				t.Fatalf("%s: must pass through untouched, got rewritten body %s", name, resp.Body)
			}
			p.mu.Lock()
			cached := len(p.levels.byModel)
			p.mu.Unlock()
			if cached != 0 {
				t.Fatalf("%s: failure must never populate the cache, got %d entries", name, cached)
			}
			if !strings.Contains(logBuf.String(), "intercept: fetch levels") {
				t.Fatalf("%s: failure must be observable as a named debug stage, log so far: %q", name, logBuf.String())
			}
		})
	}
	// Levels-free twin (CPA keeps serving 200s but drops reasoning_efforts):
	// the fetch succeeds with an empty map, the intercept passes through,
	// and the empty result must NOT be cached as fresh — the NEXT intercept
	// retries the twin (host call count grows).
	calls := 0
	p.hostCall = func(string, []byte) ([]byte, error) {
		calls++
		return json.Marshal(pluginapi.HTTPResponse{StatusCode: 200, Body: []byte(`{"data":[{"id":"model-a"}]}`)})
	}
	p.mu.Lock()
	p.levels = levelsCache{}
	p.mu.Unlock()
	logBuf.Reset()
	if resp := interceptForTest(t, p); len(resp.Body) != 0 {
		t.Fatalf("levels-free twin must pass through, got %s", resp.Body)
	}
	if resp := interceptForTest(t, p); len(resp.Body) != 0 {
		t.Fatalf("second levels-free intercept must pass through, got %s", resp.Body)
	}
	if calls != 2 {
		t.Fatalf("empty-success must not be cached as fresh: host calls = %d, want 2", calls)
	}
	// Levels-free observability: fetchLevelsLive's empty-success path emits
	// NO twin-stage line in donor code (the fetch succeeded; only the
	// intercept's merge-no-change stage fires). The required diagnostic for
	// THIS case is therefore the intercept merge stage — assert exactly it,
	// from the buffer reset above (no cross-case leakage):
	if !strings.Contains(logBuf.String(), "intercept: merge no-change") {
		t.Fatalf("levels-free twin must emit 'intercept: merge no-change', log so far: %q", logBuf.String())
	}
	// Recovery: a valid twin afterwards broadcasts normally.
	p.hostCall = func(string, []byte) ([]byte, error) {
		return json.Marshal(pluginapi.HTTPResponse{StatusCode: 200, Body: []byte(`{"data":[{"id":"model-a","reasoning_efforts":[{"value":"low"}]}]}`)})
	}
	resp := interceptForTest(t, p)
	if len(resp.Body) == 0 || !strings.Contains(string(resp.Body), `"reasoning_efforts"`) {
		t.Fatalf("recovery intercept must rewrite, got %s", resp.Body)
	}
}
```

- [ ] **Step 2: Write the Authorization non-leak pin (Review Focus #5)** (append to `plugin_test.go`). Boundary under test, stated once: `fetchLevelsFromTwin` refuses to call `p.hostCall` iff `selfAddressFn() == ""` (donor `plugin_twin.go:74-78`: `if host == "" { return nil, errNoHost }` BEFORE any payload marshal/call). Non-loopback strings (`evil.example:8888`, `0.0.0.0:8888`) never come out of production `selfAddressFn` (it returns verified concrete loopback or `""` — donor `plugin_intercept.go:142-159` / `selfaddr_windows.go`), so stubbing them to reach the host call would test the stub, not the boundary; they are covered instead by carried `TestParseListenerRejectsWildcards` / `TestSelectSingleCandidateAmbiguity` (discovery itself rejects them ⇒ `""`). This pin asserts the `""` branch strictly, plus a verified-loopback positive control:

```go
func TestTwinFetchDiscoveryFailureNeverSendsAuth(t *testing.T) {
	p, err := buildPlugin([]byte("sync_on_start: false\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	const secret = "Bearer TOPSECRET-DO-NOT-LEAK"
	calls := 0
	p.hostCall = func(method string, payload []byte) ([]byte, error) {
		calls++
		if method != pluginabi.MethodHostHTTPDo {
			t.Fatalf("method = %q, want %q", method, pluginabi.MethodHostHTTPDo)
		}
		return nil, errHostUnavailable
	}
	prevSelf := selfAddressFn
	defer func() { selfAddressFn = prevSelf }()
	selfAddressFn = func() string { return "" }
	headers := http.Header{"Authorization": {secret}, "Host": {"evil.example:8888"}}
	if _, errFetch := p.fetchLevelsFromTwin(context.Background(), headers, ""); errFetch == nil {
		t.Fatal("empty discovery must error (errNoHost)")
	}
	if calls != 0 {
		t.Fatalf("host.http.do invoked %d times on discovery failure; Authorization would leak", calls)
	}
	// Positive control: a verified loopback address DOES reach the callback
	// exactly once — proving the zero above is the discovery guard, not a
	// dead stub.
	selfAddressFn = func() string { return "127.0.0.1:8888" }
	if _, errFetch := p.fetchLevelsFromTwin(context.Background(), headers, ""); errFetch == nil {
		t.Fatal("stubbed host failure must propagate")
	}
	if calls != 1 {
		t.Fatalf("verified loopback must reach host.http.do exactly once, got %d", calls)
	}
}
```

- [ ] **Step 3: Fidelity-pin procedure (no manufactured RED).** Steps 1–2 add tests only; this task edits no production code, so there is no implement→green transition to stage. Run Step 5's command once the tests are written — Expected on the correct Task 3 port: PASS immediately (donor semantics already correct; that green run IS the deliverable evidence that the pin holds against the port). Record "pin added, green on first run" honestly in the judge report; do not break production code to fake a RED.

- [ ] **Step 4: No production edits.** Verify `git diff --stat` shows only `plugin_test.go` + `merge_test.go` (Step 6) changed by this task. Any production-code need discovered here is a Task 2/3 defect — fix it in that task's commit, not by growing this one.

- [ ] **Step 5: Run the pins.** `... go test -count=1 -run 'TestTwinShapeDisappearanceFailsOpen|TestTwinFetchDiscoveryFailureNeverSendsAuth|TestMergeModelsKeyAndMalformed|TestFetchLevelsCacheAndStale' ./cmd/model-transparency-plugin/` → all PASS. (Full-package gate is Step 7, AFTER Step 6's test lands — never before.)

- [ ] **Step 6: Cross-half composition test** (spec §9.2 "Management routes still answer after the interceptor is exercised"). Imports for `merge_test.go` only, introduced in this step (`plugin_test.go` imports were completed in Step 1): replace the Task 2 import block (`encoding/json`, `testing`, `pluginabi`) with exactly what THIS step's test uses — `context`, `net/http`, `strings` join now; `sync`/`time` are NOT added until Task 6 Step 1 (first use), and `bytes` is never added to this file (the race test does not use it; unused imports fail the gate):

```go
import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)
```

Append to `merge_test.go`:

```go
func TestManagementAnswersAfterIntercept(t *testing.T) {
	p, err := buildPlugin([]byte("sync_on_start: false\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	abiState.Lock()
	abiState.plugin = p
	abiState.Unlock()
	defer ModelTransparencyPluginShutdown()
	p.fetchLevels = func(context.Context, http.Header, string) (map[string][]string, error) {
		return map[string][]string{"model-a": {"low", "high"}}, nil
	}
	payload, _ := json.Marshal(rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
		Kind: pluginapi.ResponseInterceptKindModelList, Body: []byte(plainListBody),
		RequestHeaders: http.Header{"User-Agent": {"some-client"}},
	}})
	raw, err := handleABIMethod(nil, pluginabi.MethodResponseInterceptAfter, payload)
	if err != nil {
		t.Fatal(err)
	}
	var env abiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("intercept envelope: %v %+v", err, env.Error)
	}
	var resp pluginapi.ResponseInterceptResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil || len(resp.Body) == 0 {
		t.Fatalf("intercept did not rewrite: %v %v", err, resp.Body)
	}
	// Shared pluginState: management handle still answers on the same state.
	mgmt, err := p.HandleManagement(context.Background(), pluginapi.ManagementRequest{Method: "GET", Path: "/v0/management/model-transparency/status"})
	if err != nil {
		t.Fatal(err)
	}
	if mgmt.StatusCode != 200 || !strings.Contains(string(mgmt.Body), `"plugin":"model-transparency"`) {
		t.Fatalf("status after intercept: %d %s", mgmt.StatusCode, mgmt.Body)
	}
}
```
(`plainListBody` is defined in `plugin_test.go` — same package, no second const. This test is PLANNED coverage until Step 7 runs it; the self-review describes it as planned, not executed.)

- [ ] **Step 7: Full-package gate (after every test addition).** `... go test -count=1 -run 'TestManagementAnswersAfterIntercept|TestTwinShapeDisappearanceFailsOpen|TestTwinFetchDiscoveryFailureNeverSendsAuth' ./cmd/model-transparency-plugin/ && ... go test -count=1 -skip 'TestFailedWriteIsRecordedInStatus' ./cmd/model-transparency-plugin/ && ... go vet ./cmd/model-transparency-plugin/` → all PASS, `ok`, vet silent.

- [ ] **Step 8: Commit (scoped).** Commit diff estimate: **~8k chars, test-only** (two pins ~6k + cross-half ~1.5k). `git add cmd/model-transparency-plugin/plugin_test.go cmd/model-transparency-plugin/merge_test.go` then `git commit -m "test: twin-disappearance + auth non-leak pins via real dispatch, cross-half composition"`.

- [ ] **Step 9: Judge-gate.** `judge_check` goal "Review Focus #2/#5 pinned at intercept level, cross-half composition green", test command = Step 7 command, output = `ok`.

### Task 5: Sync write-half carryover pins — level-clearing and concurrent-save conflict (Review Focus #1, #4)

The write half (`sync.go`/`config.go`/`names.go`, 63k chars) was copied verbatim in Task 1. This task pins its authoritative-clearing contract with end-to-end `runSync` tests — parsed-YAML assertions, no substring checks. Verified source behavior the pins encode: `applyUpstreamFields` `thinking` case (`sync.go:1100-1119`) recomputes `thinking.levels` from `up.valueFor("thinking")` whenever the field is authoritative — `mode: always`, OR `missing` mode with `thinking` ∈ `overwrite_fields` (the `cfg.overwrites("thinking")` guard at `:1103`). When the upstream model declares NO levels (`"reasoning":true` with no ladder fields, or `reasoning_levels: []`), `upstreamLevels` (`sync.go:147`) filters to empty, `valueFor("thinking")` (`sync.go:68-72`: `if !u.Reasoning || len(u.Levels)==0 return nil`) returns `nil`, and `applyUpstreamFields` skips the field — existing config levels are RETAINED even in `always` mode. That retention is upstream's shipped semantics (spec §5.1: write half unchanged); pinned by `TestSyncRetainsLevelsWhenUpstreamDeclaresNone` below so the contract is explicit, not accidental. If a pin fails against carried-over code, **stop and report** — do not "fix" the write half here (spec §5.1); a semantics change is a spec change, not a port detail.

**Files:**
- Test: `cmd/model-transparency-plugin/sync_test.go` (+5 tests + 2 helpers, ~7k) — reuse its `testConfigYAML(mode)`, `newTestPlugin`, `testUpstreamBody` helpers; no production files touched
- Consumes: `runSync`, `syncOptions{DryRun, Provider}`, `Config{Mode, Fields, OverwriteFields, ConfigPath}`, `writeConfigAtomic`, `loadConfigDocument`, `docConfig` (test helper, `sync_test.go:274`)
- Produces: no new symbols; two pinned contracts for Tasks 6–7 verification

- [ ] **Step 1: Write the level-clearing pins (Review Focus #1).** Append to `sync_test.go`. Shared helpers defined once in this step (all three tests use them):
  - `levelFixture(t, upstreamBody string) (p *pluginState, path string)` — tempdir `config.yaml` with one provider `Magpie` whose `base-url` is a fresh `httptest` server returning `upstreamBody` (the server URL is spliced into the fixture before writing, closing over the server so `t.Cleanup` closes it), one model `name: auto/model-b, alias: model-b, thinking.levels: [low, high]`, api-key `sk-test`. Returns a `*pluginState` with `Config{ConfigPath: path, Providers: [Magpie], TimeoutSeconds: 5, BackupKeep: 3}` and `Fields = allFields`; caller sets `Mode`/`OverwriteFields` per case.
  - `thinkingLevelsOf(t, path string, modelName string) []string` — `loadConfigDocument` → `doc.providers()` → find provider `Magpie` → iterate `prov.models.Content` → `scalarValue(mapLookup(m, "name")) == modelName` → `scalarSeq(mapLookup(mapLookup(m, "thinking"), "levels"))`. Asserts the entry exists; returns parsed levels (nil if `thinking` absent).
  - Upstream bodies (inline consts in the test file, NOT mutations of shared `testUpstreamBody`): `upstreamOnlyHigh = {"data":[{"id":"auto/model-b","reasoning":true,"reasoning_levels":["high"]}]}`; `upstreamNoLevels = {"data":[{"id":"auto/model-b","reasoning":true}]}`.

```go
func TestSyncClearsRemovedThinkingLevels(t *testing.T) {
	// always mode: upstream declares only "high" — "low" must disappear.
	p, path := levelFixture(t, upstreamOnlyHigh)
	p.cfg.Mode = "always"
	if _, err := p.runSync(context.Background(), syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := thinkingLevelsOf(t, path, "auto/model-b"); len(got) != 1 || got[0] != "high" {
		t.Fatalf("always-mode levels = %v, want [high]", got)
	}
}

func TestSyncClearsRemovedThinkingLevelsMissingOverwrite(t *testing.T) {
	// missing + thinking in overwrite_fields: same clearing contract.
	p, path := levelFixture(t, upstreamOnlyHigh)
	p.cfg.Mode = "missing"
	p.cfg.OverwriteFields = []string{"thinking"}
	if _, err := p.runSync(context.Background(), syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := thinkingLevelsOf(t, path, "auto/model-b"); len(got) != 1 || got[0] != "high" {
		t.Fatalf("missing+overwrite levels = %v, want [high]", got)
	}
}

func TestSyncMissingModeRetainsRemovedLevels(t *testing.T) {
	// ordinary missing mode (documented retention): user-authored levels win.
	p, path := levelFixture(t, upstreamOnlyHigh)
	p.cfg.Mode = "missing"
	if _, err := p.runSync(context.Background(), syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := thinkingLevelsOf(t, path, "auto/model-b"); len(got) != 2 || got[0] != "low" || got[1] != "high" {
		t.Fatalf("missing-mode levels = %v, want [low high] retained", got)
	}
}

func TestSyncRetainsLevelsWhenUpstreamDeclaresNone(t *testing.T) {
	// Upstream declares NO ladder: valueFor("thinking") is nil, field is
	// skipped even in always mode — retention is shipped semantics (§5.1).
	p, path := levelFixture(t, upstreamNoLevels)
	p.cfg.Mode = "always"
	if _, err := p.runSync(context.Background(), syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := thinkingLevelsOf(t, path, "auto/model-b"); len(got) != 2 || got[0] != "low" || got[1] != "high" {
		t.Fatalf("no-declaration levels = %v, want [low high] retained", got)
	}
}
```

- [ ] **Step 2: Write the end-to-end concurrent-save pin (Review Focus #4).** Append to `sync_test.go`. Deterministic barrier: the upstream `httptest` handler signals `entered`, blocks on `release`, then serves `testUpstreamBody`. `runSync` loads the document, then fetches upstream (hook fires), then computes/applies, then `writeConfigAtomic` re-reads+hash-checks. Rewriting the file between `entered` and `release` is exactly "concurrent management save lands while sync is in flight" — CPA's management save (`SaveConfigPreserveComments` → `lockedConfigFile.replace`, `config_yaml.go`/`config_file.go`) rewrites `config.yaml` in place under its own file lock, which the plugin does not hold, so only the plugin-side hash re-read prevents the clobber. Real `runSync`, mandatory (no fold-away allowed):

```go
func TestRunSyncConflictLeavesConcurrentSave(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		once.Do(func() { close(entered) })
		<-release
		w.Write([]byte(testUpstreamBody))
	}))
	defer server.Close()
	defer func() { // never leave the handler blocked on a failed assertion path
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	p, path := newTestPlugin(t, "always", server.URL)
	fixture := strings.Replace(testConfigYAML("always"), "http://127.0.0.1:19001", server.URL, 1)
	if err := os.WriteFile(path, []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, errRun := p.runSync(context.Background(), syncOptions{})
		done <- errRun
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("runSync never reached the upstream fetch")
	}
	// Concurrent management save: canonical in-place rewrite of the whole
	// file (what SaveConfigPreserveComments does under its lock).
	saved := append([]byte(testConfigYAML("always")), []byte("# concurrent-save-marker\n")...)
	// Preserve the fixture's server URL substitution in the saved bytes:
	saved = []byte(strings.Replace(string(saved), "http://127.0.0.1:19001", server.URL, 1))
	if err := os.WriteFile(path, saved, 0o644); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case errRun := <-done:
		if errRun == nil {
			t.Fatal("stale-document sync must fail with the hash-conflict error")
		}
		if !strings.Contains(errRun.Error(), "config changed while syncing") {
			t.Fatalf("conflict error = %v, want 'config changed while syncing; retry'", errRun)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runSync never finished after release")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(saved) {
		t.Fatalf("concurrent save was clobbered:\nwant:\n%s\ngot:\n%s", saved, after)
	}
}
```
Imports added to `sync_test.go` if missing: `sync`, `time` (both already used elsewhere in the file — verify, don't duplicate).

- [ ] **Step 3: Run the pins to confirm GREEN.** `... go test -count=1 -run 'TestSyncClearsRemovedThinkingLevels|TestSyncClearsRemovedThinkingLevelsMissingOverwrite|TestSyncMissingModeRetainsRemovedLevels|TestSyncRetainsLevelsWhenUpstreamDeclaresNone|TestRunSyncConflictLeavesConcurrentSave|TestWriteConflictRejectsStaleDocument' ./cmd/model-transparency-plugin/`. Expected: PASS — always + missing/overwrite clear to `[high]`; ordinary missing retains `[low high]`; no-declaration retains `[low high]`; concurrent-save run fails with `config changed while syncing; retry` and saved bytes survive identical. A failure in the clearing pins means the fixture's upstream JSON shape is wrong (`"reasoning":true` + `reasoning_levels` required for `valueFor` non-nil) — fix the fixture, not `sync.go`.

- [ ] **Step 4: Full package check.** `... go test -count=1 -skip 'TestFailedWriteIsRecordedInStatus' ./cmd/model-transparency-plugin/` → `ok`.

- [ ] **Step 5: Commit (scoped).** Commit diff estimate: **~7k chars, test-only**. `git add cmd/model-transparency-plugin/sync_test.go` then `git commit -m "test: pin thinking-level clearing modes, no-declaration retention, concurrent-save survival (Review Focus 1,4)"`.

- [ ] **Step 6: Judge-gate.** `judge_check` goal "write-half pins #1/#4 green, zero production diff", test command = Step 3 command, output = PASS lines.

### Task 6: Lifecycle pins — quiesce-during-intercept race + audit + backup naming (Review Focus #3)

**Files:**
- Test: `cmd/model-transparency-plugin/merge_test.go` (+1 race test, ~2k), `cmd/model-transparency-plugin/audit_hardcode_token.go` (new, 23899 copied + required-file update)
- Modify: `cmd/model-transparency-plugin/lifecycle_test.go` (backup-glob assertions already renamed in Task 1; this task adds the §9.2 backup trio assertion if not already covered by carried `TestPruneKeepsDeployBackup`/`TestBackupsWithinOneSecondDoNotCollide` — check first, add only the missing `bak-modeltransparency-` prefix assertion)
- Modify: `cmd/model-transparency-plugin/plugin_twin.go` + `cmd/model-transparency-plugin/main.go` (mandatory quiesce generation guard, Step 1a — `levelsGen` field + capture/conditional-store under `p.mu`)
- Consumes: Task 2 dispatch, Task 3 `handleResponseIntercept`, donor `audit_hardcode_token.go`
- Produces: `TestQuiesceDuringInFlightIntercept` (race-pinned), standalone audit program at `cmd/model-transparency-plugin/audit_hardcode_token.go` (`//go:build ignore`)

- [ ] **Step 1: Write the quiesce-race pin (Review Focus #3)** (append to `merge_test.go`). FIRST: add `sync` + `time` to `merge_test.go` imports (first use is this test; no `bytes`). Deterministic barriers: stub `p.hostCall` (the boundary UNDER `fetchLevelsLive`, so the real cache code runs) to signal `entered` then block on `release`; wait for `entered` before quiescing; bound every wait; `defer close(release)`-via-sync.Once so no failure path leaves the goroutine blocked. Also assert the two §7.2 companions: cache cleared by quiesce, background loop NOT stopped by it (open `stop` channel, built with an interval). PREREQUISITE (lands in this task, Step 1a): the quiesce generation guard — donor `fetchLevelsLive` stores AFTER the host call, so an in-flight fetch resurrects a quiesce-cleared cache; the strict `cached == 0` assertion below therefore REQUIRES the guard. It is not optional and no host-ordering relaxation is permitted.

```go
func TestQuiesceDuringInFlightIntercept(t *testing.T) {
	t.Setenv("MODEL_EFFORTS_DEBUG", "1")
	p, err := buildPlugin([]byte("sync_on_start: false\ninterval_minutes: 5\nconfig_path: /nonexistent\n"), "")
	if err != nil {
		t.Fatal(err)
	}
	abiState.Lock()
	abiState.plugin = p
	abiState.Unlock()
	defer ModelTransparencyPluginShutdown()
	activeBackground.Lock()
	stop := activeBackground.stop
	activeBackground.Unlock()
	if stop == nil {
		t.Fatal("background loop was not started (interval fixture)")
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	releaseOnce := func() { once.Do(func() { close(release) }) }
	defer releaseOnce()
	prevSelf := selfAddressFn
	selfAddressFn = func() string { return "127.0.0.1:8888" }
	defer func() { selfAddressFn = prevSelf }()
	p.hostCall = func(string, []byte) ([]byte, error) {
		close(entered)
		<-release
		return json.Marshal(pluginapi.HTTPResponse{StatusCode: 200, Body: []byte(`{"data":[{"id":"model-a","reasoning_efforts":[{"value":"low"}]}]}`)})
	}
	payload, _ := json.Marshal(rpcResponseInterceptRequest{ResponseInterceptRequest: pluginapi.ResponseInterceptRequest{
		Kind: pluginapi.ResponseInterceptKindModelList, Body: []byte(plainListBody),
		RequestHeaders: http.Header{"User-Agent": {"some-client"}, "Authorization": {"Bearer test"}},
	}})
	done := make(chan []byte, 1)
	go func() {
		raw, errCall := handleABIMethod(nil, pluginabi.MethodResponseInterceptAfter, payload)
		if errCall != nil {
			done <- nil
			return
		}
		done <- raw
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("intercept never entered the twin fetch")
	}
	// Quiesce WHILE blocked mid-fetch (real fetchLevelsLive path).
	quiesced := make(chan []byte, 1)
	go func() {
		rawQ, errQ := handleABIMethod(nil, pluginabi.MethodPluginQuiesce, nil)
		if errQ != nil {
			quiesced <- nil
			return
		}
		quiesced <- rawQ
	}()
	var rawQ []byte
	select {
	case rawQ = <-quiesced:
	case <-time.After(10 * time.Second):
		t.Fatal("quiesce never returned during in-flight intercept")
	}
	var env abiEnvelope
	if err := json.Unmarshal(rawQ, &env); err != nil || !env.OK {
		t.Fatalf("quiesce envelope: %v %+v", err, env.Error)
	}
	select {
	case <-stop:
		t.Fatal("quiesce stopped the background loop (§7.2 forbids it)")
	default:
	}
	releaseOnce()
	select {
	case raw := <-done:
		var env2 abiEnvelope
		if err := json.Unmarshal(raw, &env2); err != nil || !env2.OK {
			t.Fatalf("in-flight intercept envelope: %v %+v", err, env2.Error)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("in-flight intercept never completed after release")
	}
	p.mu.Lock()
	cached := len(p.levels.byModel)
	p.mu.Unlock()
	if cached != 0 {
		t.Fatalf("quiesce must leave the cache cleared (in-flight write must not resurrect it), got %d entries", cached)
	}
}
```
- [ ] **Step 1a: Land the mandatory generation guard (before the pin can pass).** add `levelsGen uint64` to `pluginState` (main.go, beside `levels`); `clearLevelsCache()` increments it under `p.mu`; in `fetchLevelsLive` capture `gen` under the same `p.mu` lock before `fetchLevelsFromTwin`, and at store time lock `p.mu` and store ONLY if `gen == p.levelsGen` (else drop the write — the fetched levels are still returned to the in-flight caller, whose result the host may discard per §7.2). (`merge_test.go` imports at this point: Task 4 Step 6 block + `sync`/`time` added in Step 1 above. No `bytes` anywhere in this file.)

- [ ] **Step 2: Run with `-race`.** `... go test -race -count=1 -run 'TestQuiesceDuringInFlightIntercept|TestQuiesceClearsLevelsCache' ./cmd/model-transparency-plugin/` — Expected: PASS, no `WARNING: DATA RACE` (the `-race` build was verified working on the donor package in this environment). Negative control (AFTER Step 6's commit, disposable copy only): copy the committed tree to scratch; apply the COMPILING mutation — in `fetchLevelsLive` delete BOTH the `gen` capture line AND the `if gen == p.levelsGen` condition (store unconditionally; no unused variable) — then run this test: it MUST fail at `cached != 0` (cache resurrection), proving the pin tests the guard. Discard the scratch copy; the real tree stays green.
- [ ] **Step 3: Copy + retarget the no-hardcode audit (function-scoped for `abi.go`).** Copy donor `audit_hardcode_token.go` (23899 chars) verbatim, then make THREE edits. (1) `required` map → the fork's actual layout (NO `plugin_hostcall.go` — it does not exist in the fork; NO `plugin.go`/`plugin_nocgo.go`):
```go
var required = map[string]bool{
	"plugin_intercept.go": true, "plugin_twin.go": true,
	"selfaddr_windows.go": true, "selfaddr_other.go": true,
	"abi.go": true,
}
```
(2) Scan-list guard in `main()`: wrap the `prod = append(...)` so only `required` files enter `prod` (presence `seen` bookkeeping unchanged) — `main.go`/`sync.go`/`config.go`/`names.go`/`history.go`/`shared_library_unix.go` then never reach the scanner; `abi.go` DOES (it is required) but is function-scoped per edit (3). (3) `abi.go` FUNCTION SCOPING (the load-bearing edit): the donor's relocated logic (`mergeReasoningEfforts`, `debugLog`, `simpleError`/sentinels, `hostCallLive`) lives INSIDE `abi.go` beside sanctioned meta-sync code (`cpaThinkingLevels` is in `sync.go`, not abi.go — but `abi.go` carries `maxCGoBytesLen` legitimately). Add to `auditFileShared`: if `base == "abi.go"`, audit ONLY the `*ast.FuncDecl`s named `mergeReasoningEfforts`, `debugLog`, `hostCallLive`, `okEnvelope`, `errorEnvelope`, `setABIHostAPI` — walk each such decl's body with the same string/int checks (`checkString` + the shift/port logic applied to that subtree), skip every other decl. Implementation shape (exact): in `auditFileShared`, after `Pass 1` setup, branch: `if base == "abi.go" { for _, decl := range file.Decls { fd, ok := decl.(*ast.FuncDecl); if !ok || !abiAuditFuncs[fd.Name.Name] { continue }; ast.Inspect(fd, ...) /* same literal checks scoped to fd */ } ; return problems }` with `var abiAuditFuncs = map[string]bool{"mergeReasoningEfforts":true,"debugLog":true,"hostCallLive":true,"okEnvelope":true,"errorEnvelope":true,"setABIHostAPI":true}`. `collectPackageConsts` still sees all of `abi.go` (package consts like `maxCGoBytesLen` resolve legitimately). Donor logic relocated into `abi.go` is thereby audited; sanctioned write-side vocabulary (`sync.go` `cpaThinkingLevels`, `config.go` defaults) stays out of scope per spec §9.3.
Run: `... go run ./cmd/model-transparency-plugin/audit_hardcode_token.go ./cmd/model-transparency-plugin` — Expected: scanned list contains exactly `[abi.go plugin_intercept.go plugin_twin.go selfaddr_other.go selfaddr_windows.go]` (order aside) and `PASS: no hardcoded model IDs, level literals/tables, or ports in production plugin code (AST)`. Sanity-break check (required): temporarily add `"low"` as a string literal inside `mergeReasoningEfforts` in `abi.go`, re-run → must FAIL with `abi.go: hardcoded level literal "low"`; revert. If it passes, the function scoping is wrong — fix it, never whitelist.
- [ ] **Step 4: Backup-naming assertion.** Grep carried tests for `bak-modeltransparency-`: `sync_test.go` `TestPruneKeepsDeployBackup` and `robustness_test.go` globs were renamed in Task 1 Step 6 — verify the deploy fixture name is exactly `config.yaml.bak-modeltransparency-deploy-20260101-000000` (the prune exemption keys on prefix+`deploy-`, `sync.go:1548`; a stale prefix silently stops exempting). Run `... go test -count=1 -run 'TestPruneKeepsDeployBackup|TestBackupsWithinOneSecondDoNotCollide' ./cmd/model-transparency-plugin/` → PASS (deploy backup kept, count pruned to `backup_keep`).

- [ ] **Step 5: Full checks.** `... go test -count=1 -skip 'TestFailedWriteIsRecordedInStatus' ./cmd/model-transparency-plugin/ && ... go vet ./cmd/model-transparency-plugin/ && ... gofmt -l cmd/model-transparency-plugin/`. Expected: `ok`, vet silent, gofmt empty.

- [ ] **Step 6: Commit (scoped).** Commit diff estimate: **~27k chars** (audit 24k + race test 2k). `git add cmd/model-transparency-plugin/merge_test.go cmd/model-transparency-plugin/audit_hardcode_token.go cmd/model-transparency-plugin/plugin_twin.go cmd/model-transparency-plugin/main.go cmd/model-transparency-plugin/lifecycle_test.go cmd/model-transparency-plugin/sync_test.go` (drop any unchanged; `main.go`/`plugin_twin.go` included iff Step 1a touched them — it must) then `git commit -m "test: quiesce generation guard + race pin, AST audit retargeted"`. Verify the race test against the COMMITTED tree (clean checkout green; negative control per Step 2 in a disposable copy only).

- [ ] **Step 7: Judge-gate.** `judge_check` goal "Review Focus #3 pinned under -race, audit PASS", test command = Step 2 command + audit command, output = PASS lines.

### Task 7: Build + isolated smoke + live rollout (spec §9 steps 4–6)

No production code changes in this task. Three gates in order; do not proceed past a failed gate.

**Files:**
- Create (build artifact, gitignored workspace `plugins/` conventions apply — do not commit): `cmd/model-transparency-plugin/model-transparency-v0.1.0.dll` (+ `.h` removed by build script step)
- Create (rollout, live host — deployment backup only, never pruned): `C:\Users\rbf70\Downloads\EasyCLIProxyAPI-v0.3.139-Windows-amd64\cpa-core\config.yaml.bak-modeltransparency-deploy-<ts>`
- Modify (live host, operator-run at rollout, CORE STOPPED): `...\cpa-core\config.yaml` — copy `plugins.configs.model-meta-sync` → new `plugins.configs.model-transparency`, then `enabled: false` on both originals; DLL swap offline only (Steps 4–7 stopped-core procedure)

- [ ] **Step 1: Full gate.** Run from workspace root (Task 1 env prefix):
```
... go vet ./cmd/model-transparency-plugin/
... gofmt -l cmd/model-transparency-plugin/
... go test -count=1 -skip 'TestFailedWriteIsRecordedInStatus' ./cmd/model-transparency-plugin/
... go run ./cmd/model-transparency-plugin/audit_hardcode_token.go ./cmd/model-transparency-plugin
```
Expected: vet silent; `gofmt -l` empty; `ok`; audit `PASS: no hardcoded model IDs, level literals/tables, or ports in production plugin code (AST)`. (`TestFailedWriteIsRecordedInStatus` is a pre-existing Windows `chmod` artifact — it fails identically against the pristine scratch tree, verified in Task 1 Step 9; skipping it here does not waive a new failure: any *other* `FAIL` line stops the rollout.)

- [ ] **Step 2: Cross-build the DLL.** Run from the workspace root:
```
PATH="/c/msys64/mingw64/bin:$PATH" CC=C:/msys64/mingw64/bin/x86_64-w64-mingw32-gcc.exe GOTOOLCHAIN=local CGO_ENABLED=1 GOOS=windows GOARCH=amd64 C:/Users/rbf70/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.10.windows-amd64/bin/go.exe build -trimpath -buildmode=c-shared -ldflags "-s -w -X main.pluginVersion=0.1.0" -o cmd/model-transparency-plugin/model-transparency-v0.1.0.dll ./cmd/model-transparency-plugin/
rm -f cmd/model-transparency-plugin/model-transparency-v0.1.0.h
ls -la cmd/model-transparency-plugin/model-transparency-v0.1.0.dll
```
Expected: build exits 0; `.dll` exists (multi-MB); `.h` removed (meta-sync Makefile:38-41 adaptation, spec fact 11; no zipdist/store packaging — Q1/Q2). The `-v0.1.0` suffix is load-bearing: host derives ID `model-transparency` + version `0.1.0` from the filename. RECORD `DLL_SHA` = `sha256sum` of the built DLL (single digest line, recorded verbatim — Step 3 smoke MUST use this exact artifact, Steps 6/8b MUST deploy this exact digest, Step 11 cites it).

- [ ] **Step 3: Isolated smoke (spec §9 step 5) — throwaway instance with a deterministic fixture.** Create `%LOCALAPPDATA%\Temp\mt-smoke\` (via `$TMPDIR/mt-smoke`) containing: copy of `cli-proxy-api.exe` from the live `cpa-core`; `plugins/windows/amd64/model-transparency-v0.1.0.dll` (the Step 2 artifact — verify `sha256sum` == `DLL_SHA` before launching the smoke; mismatch = wrong artifact, rebuild); a stub upstream at a fixed loopback port (python one-liner HTTP server below) serving the model list with a known change; and this `config.yaml` (ALL keys verified against `config.example.yaml`: `server.host/port`, `management.secret-key`, `access.api-keys`, `plugins.enabled/dir/configs.<id>`, `api-keys.openai-compatibility`):

```yaml
config-version: 8
server:
  host: 127.0.0.1
  port: 18999
management:
  secret-key: "smoke-mgmt-key"
access:
  api-keys:
    - "smoke-client-key"
plugins:
  enabled: true
  dir: "plugins"
  configs:
    model-transparency:
      enabled: true
      sync_on_start: false
      mode: always
      fields: [display-name, max-context-length, thinking]
api-keys:
  openai-compatibility:
    - name: SmokeUp
      base-url: "http://127.0.0.1:18099/v1"
      keys:
        - api-key: "smoke-upstream-key"
      models:
        - name: smoke-model-a
          alias: smoke-model-a
          thinking:
            levels: ["low"]
        - name: smoke-model-b
          alias: smoke-model-b
```
Stub upstream (run in background for the smoke duration; serves the catalog on EVERY path):
```
python3 -c "from http.server import BaseHTTPRequestHandler,HTTPServer; import json; B=json.dumps({'object':'list','data':[{'id':'smoke-model-a','display_name':'Smoke A','context_length':131072,'reasoning':True,'reasoning_levels':['low','high']},{'id':'smoke-model-b','display_name':'Smoke B','context_length':65536}]}).encode(); H=type('H',(BaseHTTPRequestHandler,),{'do_GET':lambda s:(s.send_response(200),s.send_header('Content-Type','application/json'),s.end_headers(),s.wfile.write(B)),'log_message':lambda s,*a:None}); HTTPServer(('127.0.0.1',18099),H).serve_forever()"
```
Determinism contract: config declares `smoke-model-a` with levels `[low]` ONLY, upstream declares `[low, high]` + `display_name Smoke A` + `context_length 131072`; mode `always` therefore MUST change display-name (absent→Smoke A), max-context-length (absent→131072), and thinking.levels (`[low]`→`[low, high]`) on a real sync — a guaranteed real write. `smoke-model-b` has no thinking block and the upstream declares no levels for it: the no-declared-levels case. Launch: `cli-proxy-api.exe --config <smoke>/config.yaml` (flag verified `cmd/server/main.go:171`) from the smoke dir (so relative `plugins/` resolves). Baseline FIRST (before any sync): grok-UA `GET /v1/models` (captured to `grok-baseline.json`) and plain-UA `GET /v1/models` (`plain-baseline.json`) with `Authorization: Bearer smoke-client-key`. Expected baseline (verified CPA semantics — `buildOpenAICompatibilityConfigModels` in `sdk/cliproxy/service_models.go`: an openai-compatibility model with NO `thinking` gets CPA's computed default `[low medium high]`; with `thinking.levels: [low]` it carries `[low]` via `NormalizeThinkingSupport`): grok response: smoke-model-a `reasoning_efforts == [low]` (config truth), smoke-model-b `== [low medium high]` (CPA default — NOT asserted absent; spec §3: CPA's own defaults are CPA behavior, plugin republishes resolution). Plain response MUST equal grok per-model (interceptor copies twin): smoke-model-a `== [low]`, smoke-model-b `== [low medium high]`. Any divergence plain≠grok at baseline = interceptor broken, stop. NOTE the 30 s levels cache: baseline plain poll populates it with `[low]`; real sync (next bullet) changes config to `[low high]`, but plain keeps serving cached `[low]` until (a) CPA hot-reloads config (~150 ms–1 s after in-place write) AND (b) the 30 s cache expires or quiesce clears it on reconfigure. Convergence is therefore polled below, never asserted instantly. Then:
  - Dry-run: `POST /v0/management/model-transparency/sync?dry_run=1` with `Authorization: Bearer smoke-mgmt-key` → Expected: 200 report JSON with `changed_fields >= 2`, `written: false`; `config.yaml` on disk byte-identical to pre-probe copy (`sha256sum` before/after equal); no `config.yaml.bak-*` and no `config.yaml.model-transparency-history.json` created.
  - Real sync: `POST /v0/management/model-transparency/sync` (same auth) → Expected: `written: true`; on-disk `config.yaml` now contains `Smoke A`, `131072`, levels `[low, high]` for smoke-model-a (grep each); `config.yaml.bak-modeltransparency-<ts>` exists; `config.yaml.model-transparency-history.json` exists with 1 run; second identical POST → `written: false` (idempotent). Start the convergence poll (next bullet) immediately after this POST returns.
  - Plain after sync (CONVERGENCE, bounded polling): poll plain-UA `/v1/models` every 2 s up to 45 s: grok must reach `[low high]` for smoke-model-a within ~10 s (hot reload), plain must equal grok per-model within cache TTL+reload allowance (≤ ~35 s). Assert at convergence: smoke-model-a `reasoning_efforts == [{value:low},{value:high}]` (exact, ordered); smoke-model-b UNCHANGED from baseline (`[low medium high]` CPA default — still no config declaration, plugin invents nothing). Timeout or wrong values → FAIL smoke. (No separate "undeclared ⇒ absent" assertion exists here because CPA itself defaults undeclared compat models — the absent-field contract is unit-pinned by Task 3's `TestModelListInterceptInjectsLevels` model-b case.)
  - Grok after sync: grok-UA `/v1/models` captured to `grok-after.json` → Expected: smoke-model-a `== [low high]` from CPA itself; exactly one `reasoning_efforts` array per entry (interceptor pass-through, no doubling).
  - Wildcard fail-open (incl. debug observability, RF#2) — ISOLATED ENVIRONMENT ONLY: this sub-step runs ONLY inside a disposable VM/container with no route to the operator's LAN (verify before launch: from inside, the LAN/gateway is unreachable; from the LAN, the guest's smoke port is unreachable — both recorded). Steps: (1) stop smoke instance on the host; (2) launch the SAME smoke fixture inside the isolated environment with `server.host: ""` and `MODEL_EFFORTS_DEBUG=1` (stderr → `smoke-core.log`); (3) loopback plain `/v1/models` → Expected: HTTP 200, NO `reasoning_efforts` anywhere, no 5xx; log contains `model-efforts: twin: no self address` + `model-efforts: intercept: fetch levels`; (4) destroy the environment. NO firewall-based variant exists in this plan (effective-policy participation cannot be proven pre-bind; do not improvise one). No isolated environment available → record `wildcard: skipped (no isolated environment)` and CONTINUE (RF#2 observability rests on Task 4's in-test `debugSink` assertions); skipped is NEVER reported as passed. Cleanup on every path: environment destroyed, host smoke dir deleted after Step 3 completes.
  Stop the throwaway instance + stub upstream; delete `%TMPDIR%/mt-smoke`. Any gate failure → fix in the owning task (Tasks 2–6), not here.

- [ ] **Step 3b: Capture the RUNTIME baseline (core still RUNNING, read-only).** Before stopping anything, record with management auth (transport proven by these very 200s): (i) `GET /v0/management/plugins` — per original: `configured`/`registered`/`enabled`/`effective_enabled` (runtime truth incl. global `plugins.enabled` gating — configured-only recording is insufficient); (ii) `GET /v0/management/model-meta-sync/status` — 200 with body, or the exact non-200 (baseline route availability); (iii) client plain+grok `GET /v1/models` — BOTH must return authenticated HTTP 200 with parseable catalog envelopes, IDENTICAL model-ID coverage sets, and ≥1 model with verified native grok efforts (the observable witness distinguishing intercepted vs not); per-model efforts snapshot saved (bodies retained). Empty catalogs / zero comparable entries / no native-efforts witness → baseline UNOBSERVABLE → escalate (abort cutover; never admit vacuous equality). The same non-vacuity requirements (200 + parseable + matching coverage + witness) apply to Step 8b/9 catalog comparisons. ADMISSION MATRIX (all four combos admissible; anything else aborts): inventory (i) MUST be authenticated 200. Meta-sync status (ii): `effective_enabled(meta)=true` REQUIRES 200; `false` REQUIRES route-absence 404 (same-auth, (i) just proved transport/auth). Efforts behavior (iii) — GROK IS ALWAYS CPA-NATIVE (the grok-UA response carries CPA's own `reasoning_efforts` whether or not any interceptor is loaded; the interceptor's job is only to mirror them onto PLAIN): `effective_enabled(efforts)=true` REQUIRES plain per-model efforts == grok per-model efforts (injection present on declared models); `false` REQUIRES plain to LACK interceptor-added efforts (entries stripped as CPA ships them) WHILE grok still carries CPA-native efforts where declared — plain==grok equality must NOT be required, and grok-stripped is a FAILURE (wrong UA handling), never an admission pass. UNAVAILABLE/INCONSISTENT = any deviation (inventory non-200; status 401/403/5xx/redirect/transport; status contradicts effective flag; injection contradicts efforts flag) → ABORT cutover before any mutation (core untouched; operator resolves first). A disabled-original baseline (404/no-injection) is EXPECTED, not an inconsistency. DIGEST STABILITY + RECONCILIATION: capture config sha256 immediately BEFORE (i) and AFTER (iii) (`HB0`/`HB1`); require `HB0 == HB1` (a background sync or management save mid-capture voids the baseline → re-capture fresh, never proceed on a torn baseline). After Step 4 stop + Step 5 snapshot: require `HSNAP` consistency — runtime-recorded configured `enabled` values must match `HSNAP`-parsed values, and if `HB1 != HSNAP` (any intervening completed sync/save — even a fully explained one) the RUNTIME CATALOG from (iii) is VOID as a rollback comparison baseline: a legitimate level-changing sync leaves enabled-states unchanged but catalog expectations stale. Then EITHER re-capture a fresh stable baseline (new HB0==HB1 pair + catalog, reconciled `HB1 == HSNAP`) OR reconstruct expectations ONLY from the authenticated report chain + `HSNAP` bytes with per-model verification — unexplained or incomplete reconstruction → ABORT, fresh baseline required. DECISION CASE: intervening sync changed levels, enabled states identical, rollback later with no startup write → verified against the RE-CAPTURED baseline (not the stale (iii) snapshot). Step 9 compares against THIS reconciled runtime baseline + Step 5a offline hashes (kept separate).

- [ ] **Step 3c: PRE-AUTHORIZATION BARRIER (before ANY live stop/mutation — pending proofs, recorded in Step 11).** Required evidence before Step 4 may run: PS5.1 parse-check of the exact embedded helper + successful runtime acquisition case; ACL matrix (valid protected DACL success via normal establishment / UNPROTECTED-but-allowlisted DACL (operator+SYSTEM FullControl only) MUST reject zero-bytes — exercised via a SCRATCH-ONLY validator harness invoking the exact production predicate on a pre-formed descriptor WITHOUT the establishment normalization (seam exists only in the scratch harness copy, production helper unchanged) / null DACL / empty DACL / inherited-unauthorized / deny / unsupported ACE / SD-query failure — each rejection asserting zero bytes pre-write, establishment-failure case asserting pre-write-nobytes disposition); SID framing (valid CRLF / valid LF controls; unterminated / bare-CR / doubled-LF / doubled-CRLF / empty / multiline / malformed / wrong-identity rejected); creation-establishes-protection case under a normally-inheriting parent (Step 5c establishment below); write/flush/dispose fault injections (incl combined write+dispose, flush+dispose) with staged dispositions; dg matrix (existing); lock interop + buffer substitution + cleanup-failure cases. Any case unrun or failed → rollout NOT authorized (stop here, core untouched). All currently PENDING — none claimed executed when this plan was written.

- [ ] **Step 4: STOP the live core and verify exit (cutover barrier 1).** Stop CPA through its launcher (the `EasyCLIProxyAPI.exe` supervisor owns `cli-proxy-api.exe` — stop the core from the launcher, do not kill by hand mid-write). Verify FAIL-CLOSED (this exact procedure is THE stop barrier referenced as 'Step 4 barrier' by Steps 8b/9 — no other check counts): run `tasklist /FI "IMAGENAME eq cli-proxy-api.exe"` twice, ≥2 s apart; REQUIRE both executions succeed (exit 0, no error banner) AND both report zero matching processes (count parsed, not eyeballed). Enumeration failure, timeout, or any match → barrier NOT met: `escalated-running` path (no offline edits). Empty grep output alone proves nothing. No config write, backup, or DLL swap happens while a core process exists — this is what makes the single-writer/single-interceptor guarantee hold (Windows cannot unload a loaded c-shared DLL, and hot reload would otherwise race the edits).

- [ ] **Step 5: Preflight (core stopped, nothing mutated yet) + deployment backup — SNAPSHOT-FIRST ORDER.** (0) SINGLE-BUFFER SNAPSHOT (before deriving any setting): ORDER (confidentiality before bytes): (1) create `%LOCALAPPDATA%\mt-private\` if absent; set+inherit-remove operator-only ACLs (`icacls` grant:r operator, remove inherited `Everyone`/`Users`); VERIFY effective ACLs by `icacls` output recorded — unverifiable/world-readable = ABORT, nothing captured. (2) `SNAP=$(mktemp "$LOCALAPPDATA/mt-private/mt-snap.XXXXXX")` INSIDE that verified directory — REQUIRE success (`|| exit 1`) and CONTIGUOUS SEQUENCE (handler defined below FIRST, then checked mktemp, then `trap snap_cleanup EXIT` as the very next command — no fallible op intervenes):
```bash
snap_cleanup() {
  local rc=$? scr=0 listing base
  base=$(basename "$SNAP")
  { shred -u "$SNAP" 2>/dev/null || rm -f "$SNAP" 2>/dev/null; } || scr=1
  if [ $scr -ne 0 ] || [ -e "$SNAP" ]; then echo "SNAP CLEANUP FAILED path=$SNAP" >&2; exit 99; fi
  listing=$(ls "$(dirname "$SNAP")" 2>/dev/null) || { echo "SNAP CLEANUP UNCONFIRMED path=$SNAP" >&2; exit 99; }
  case "$listing" in *"$base"*) echo "SNAP CLEANUP FAILED path=$SNAP" >&2; exit 99;; esac
  exit $rc
}
SNAP=$(mktemp "$LOCALAPPDATA/mt-private/mt-snap.XXXXXX") || exit 1
trap snap_cleanup EXIT
```
(exactly ONE trap definition, installed as the very next command after successful mktemp — no duplicate cleanup instruction below supersedes it; removal failures captured errexit-safely; absence positively confirmed by listing CONTENT; unverifiable ⇒ 99; prior nonzero preserved, cleanup failure after success ⇒ 99. Scratch matrix: success-clean / early-abort / prior-nonzero-preserved / forced-removal-failure→99 / inaccessible-dir→99 / surviving-entry→99 — only rc-preservation demonstrated when written; rest PENDING proofs in Step 11 evidence, never claimed executed.) Then verify the FILE's effective ACLs (`icacls "$SNAP"`: operator-only effective, inheritance from the private dir confirmed) BEFORE any config byte is written — unverified = abort (trap still cleans the empty file). (3) (chmod BEFORE this final ACL verification if used at all — belt-only, never after; the verified state entering capture is the LAST permission operation). (4) INSTALL CHECKED TRAP IMMEDIATELY after creation: preserve `$?`; attempt removal errexit-safely (`if ! shred -u "$SNAP" 2>/dev/null; then rm -f "$SNAP" 2>/dev/null || scr=1; fi` — status captured, never shell-killed pre-handler); POSITIVE absence: parent listing SUCCEEDS and contains NO entry for the snapshot basename (listing content checked, not just exit status; inaccessible/unreadable parent ⇒ UNCONFIRMED ⇒ 99); unconfirmed OR nonzero removal ⇒ `SNAP CLEANUP FAILED path=$SNAP` + exit 99 (overrides success; preserves prior nonzero otherwise; single trap installed once — no duplicate install/shred-or-rm variants). Scratch matrix: success-preserved, early-abort, forced-removal-failure→99, inaccessible-path→99. Same pre-write ACL verification for `$BK`/side copies/pre-rollback preserves (private dir or equally ACL-verified location; destination ACL checked BEFORE bytes land). (preserves original status, verifies removal, reports path+code only — never contents; failure = escalate, never silent; covers success/abort/rollback/escalation; `$BK` backup is separate lifecycle, never trapped); capture ONCE (`cat config.yaml > "$SNAP" || exit 1`). Checked digest — complete implementation (format: exactly ONE record `<64-hex><space|two-spaces><nonempty-path-without-spaces>` + single trailing newline; anything else rejected):
```bash
set -o pipefail
dg() {
  local out d rest
  case "$1" in *' '*|*$'\t'*|*$'\n'*|*'\'*) return 1;; esac  # ANY single backslash rejected pre-invocation (call-counting stub scratch case: rejected paths never invoke sha256sum)
  out=$(sha256sum -- "$1" && printf 'X') || return 1
  out=${out%X}
  case "$out" in *$'\n') out=${out%$'\n'} ;; *) return 1;; esac
  case "$out" in *$'\n'*) return 1;; esac
  d=${out%% *}; rest=${out#"$d"}
  case "$rest" in "  "*) rest=${rest#  };; " "*) rest=${rest# };; *) return 1;; esac
  [ "$rest" = "$1" ] || return 1
  case "$d" in *[!0-9a-f]*|'') return 1;; esac
  [ ${#d} -eq 64 ] || return 1
  printf '%s' "$d"
}
```
(Format contract: exactly one record `<64hex><space|2sp><exact-input-path>` + one terminating newline — enforced complete-output (sentinel `X` defeats trailing-newline stripping; `&&` propagates sha256sum failure incl. valid-record-then-nonzero). Windows paths with spaces: `sha256sum` escapes leading-backslash records (`\path`) — PATHNAME POLICY (pre-invocation reject: space/tab/newline/NUL/escaped-record; rollout paths spaceless-tab-free or escape-aware variant proven first). BYTE-EXACTNESS (honest boundary): bash args cannot contain NUL; substitution discards output NULs (undetectable) — contract is TRUSTED-BINARY-ONLY (PATH-verified `sha256sum`, never untrusted output; byte-preserving capture required there, out of scope, recorded). Space/tab/newline/escaped inputs rejected PRE-invocation by the gate above; matrix: space/tab/escaped rejected pre-invocation (call-counting stub proves sha256sum never runs); embedded-NUL output = UNSUPPORTED (Bash discards NULs; not tested, not claimed — trusted-binary-only above). dg() REJECTS them (fail-closed): rollout paths must be spaceless or dg() needs a documented escape-aware variant proven by the same scratch matrix before use. Verified behavior: good=0, trailing-field=1, blank-line=1, multiline=1, garbage=1, 63-hex=1, cmd-fail=1, empty=1 — shadow-`sha256sum` scratch cases, Path B `MSYS_NO_PATHCONV=1` noted for the harness that runs them.) Every call site guarded (`HSNAP=$(dg "$SNAP") || exit 1`, likewise `D_BK`/`D_LIVE`/`HSNAP_RECORDED`); REQUIRE `HSNAP` nonempty 64-hex before ANY comparison. Parse ALL of (a)/(b)/(b2) settings (incl. global admission 0b + target resolution) exclusively FROM `$SNAP` — never re-read the live file for parsing (hash→parse→re-hash proves nothing: a transient swap+restore defeats it). NEGATIVE CASE (required): if the buffer's digest changes on the mandatory second read (live re-hash != `HSNAP`) the snapshot is VOID → re-snapshot from scratch (fresh buffer+digest) or abort; settings from a voided snapshot are discarded. Step 5c's backup is created FROM THE BUFFER (write buffer bytes, digest-verify == `HSNAP`) — active==backup==`HSNAP` three-way on the same bytes. Activation/rollback settings derive ONLY from `HSNAP` bytes (re-parse the backup copy for 8b to prove it). (0b) GLOBAL ADMISSION: `plugins.enabled` must be true AND `plugins.dir` must resolve (`ResolvePluginsDir` semantics — `plugins` relative to core cwd, `~/` expansion) to the deployment `plugins/` dir being modified; false/unprovable → ABORT pre-mutation (individually-disabled ORIGINALS remain admissible per Step 3b; global-off makes Step 7's `effective_enabled` requirement unreachable). (a) Validate paths AND COMPLETE plugin inventory: live `config.yaml` exists; `ls plugins/windows/amd64/` — REJECT (abort, operator resolves) if: any `model-transparency*.dll` exists (any version); more than one version of `model-meta-sync*.dll` or `model-efforts*.dll` exists; the expected originals `model-meta-sync-v0.4.7.dll`/`model-efforts-v0.1.0.dll` are missing (unexpected versions present = abort, do not guess which to move); ANY `plugins.configs.model-transparency` subtree already exists in config (reject — no silent overwrite/migration without a reviewed procedure). Record `sha256sum` of both originals (rollback verification inputs) + the full dir listing (preflight evidence) + BASELINE enabled states: read `plugins.configs.model-meta-sync.enabled` and `plugins.configs.model-efforts.enabled` from live config (absent key = host default enabled — record as `default-enabled`); Step 9 post-rollback verification compares against THESE recorded baselines (see Step 9), never against an assumed both-true. Destinations (`_disabled/`, fork target) collision-checked with `test ! -e`. (b) Record the live `plugins.configs.model-meta-sync` keys `sync_on_start`/`dry_run_on_start`/`interval_minutes` (live values at design time: `sync_on_start: true`, `interval_minutes: 0` — re-read): the fork subtree copy (Step 6) MUST override to the no-write window: `sync_on_start: false`, `interval_minutes: 0` (both already `dry_run_on_start: false` is irrelevant when no sync runs; `Enabled`/`sync_on_start` defaults in `parseConfig` are `true`/`0` — explicit values required, never rely on absence). (b2) CONFIG-TARGET RESOLUTION (before any mutation): compute the fork's effective write target exactly as `resolveConfigPath` does (`config.go:277-297`): explicit `config_path` from the copied subtree (trimmed, used VERBATIM — relative values are NOT joined/rejected by the plugin, they resolve against the CORE process's working directory at runtime) → else host `-config`/`--config` flag from the core's actual launch args → else `<core-wd>/config.yaml` if it exists. REQUIRE the resolved target == the deployment `config.yaml` (absolute-path equality after cleaning; relative explicit values REQUIRE proving the core's cwd makes them land on the deployment file — unprovable = abort). Live note: current subtree carries explicit absolute `config_path` to the deployment file (verified `config.yaml:902`) — re-verify at cutover, never assume. Record `resolved target` alongside the `$BK` digest; MISMATCH/ambiguity → ABORT pre-mutation. (c) Backup with captured exact pathname + digest proof:
```
# from-buffer backup (NEVER cp the live pathname — that is a second read):
BK="C:/Users/rbf70/Downloads/EasyCLIProxyAPI-v0.3.139-Windows-amd64/cpa-core/config.yaml.bak-modeltransparency-deploy-$(date +%Y%m%d-%H%M%S)"
echo "backup path: $BK"   # record verbatim — rollback restores THIS file; never glob
test ! -e "$BK" || { echo "DESTINATION REUSED — abort"; exit 1; }
# reuse the Step-5(0) SNAP capture — NEVER recapture:
HSNAP_RECORDED=$(dg "$SNAP") || { echo "DIGEST FAILED — abort"; exit 1; }
test "$HSNAP_RECORDED" = "$HSNAP" || { echo "SNAPSHOT MOVED — void, discard settings derived from it"; exit 1; }
# ONE coherent helper — invoked below as a checked command (PowerShell 5.1/.NET Framework FileStream; bash fd 5 NEVER used):
OPERATOR_SID=$(powershell.exe -NoProfile -Command '[Security.Principal.WindowsIdentity]::GetCurrent().User.Value' && printf 'X') || exit 1; OPERATOR_SID=${OPERATOR_SID%X}; case "$OPERATOR_SID" in *$'\r\n') OPERATOR_SID=${OPERATOR_SID%$'\r\n'};; *$'\n') OPERATOR_SID=${OPERATOR_SID%$'\n'};; *) echo "OPERATOR SID UNTERMINATED — abort"; exit 1;; esac; case "$OPERATOR_SID" in *$'\n'*|*$'\r'*) echo "OPERATOR SID RESIDUAL-CRLF — abort"; exit 1;; esac
case "$OPERATOR_SID" in *$'\n'*|*\ *) echo "OPERATOR SID MULTILINE/SPACED — abort"; exit 1;; esac; printf '%s' "$OPERATOR_SID" | grep -Eq '^S-1-5-[0-9]+(-[0-9]+)*$' || { echo "OPERATOR SID MALFORMED — abort"; exit 1; }
export BK SNAP OPERATOR_SID
powershell.exe -NoProfile -Command '$ErrorActionPreference="Stop"; $bk=$env:BK; $stage="acquire"; $fs=$null; $fail=$null; $disp=$null; try { $snap=[IO.File]::ReadAllBytes($env:SNAP); $rights=[Security.AccessControl.FileSystemRights]::Read -bor [Security.AccessControl.FileSystemRights]::Write -bor [Security.AccessControl.FileSystemRights]::ReadPermissions -bor [Security.AccessControl.FileSystemRights]::ChangePermissions; $fs=New-Object IO.FileStream($bk,[IO.FileMode]::CreateNew,$rights,[IO.FileShare]::None,4096,[IO.FileOptions]::None); $who=[Security.Principal.WindowsIdentity]::GetCurrent().User.Value; if ($who -ne $env:OPERATOR_SID) { throw "SID mismatch env vs identity" }; $stage="establish"; $newSd=New-Object Security.AccessControl.FileSecurity; $newSd.SetAccessRuleProtection($true,$false); $opSid=New-Object Security.Principal.SecurityIdentifier($env:OPERATOR_SID); $newSd.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule($opSid,[Security.AccessControl.FileSystemRights]::FullControl,[Security.AccessControl.AccessControlType]::Allow))); $sysSid=New-Object Security.Principal.SecurityIdentifier("S-1-5-18"); $newSd.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule($sysSid,[Security.AccessControl.FileSystemRights]::FullControl,[Security.AccessControl.AccessControlType]::Allow))); $fs.SetAccessControl($newSd); $stage="validate"; $sd=$fs.GetAccessControl(); if ($null -eq $sd) { throw "SD query failed" }; $raw=New-Object Security.AccessControl.RawSecurityDescriptor($sd.GetSecurityDescriptorBinaryForm(),0); if (-not ($raw.ControlFlags -band [Security.AccessControl.ControlFlags]::DiscretionaryAclPresent)) { throw "null DACL" }; if (-not ($raw.ControlFlags -band [Security.AccessControl.ControlFlags]::DiscretionaryAclProtected)) { throw "unprotected DACL (inherited grants present)" }; if ($null -eq $raw.DiscretionaryAcl) { throw "DACL absent" }; foreach ($ace in $raw.DiscretionaryAcl) { if ($ace.AceFlags -band [Security.AccessControl.AceFlags]::Inherited) { $q=$ace -as [Security.AccessControl.QualifiedAce]; if ($null -eq $q -or @($env:OPERATOR_SID,"S-1-5-18") -notcontains $q.SecurityIdentifier.Value) { throw "unexpected inherited ACE" } }; if ($ace.AceType -notin @(0,1)) { throw "unsupported ACE type $($ace.AceType)" }; if ($ace.AceType -eq 1) { throw "deny ACE" } }; $rules=$sd.GetAccessRules($true,$true,[Security.Principal.SecurityIdentifier]); $opOk=$false; foreach ($r in $rules) { if ($r -isnot [Security.AccessControl.FileSystemAccessRule]) { throw "unsupported ACE type" }; $id=$r.IdentityReference.Value; if ($r.AccessControlType -eq "Deny") { throw "deny ACE $id" }; if (@($env:OPERATOR_SID,"S-1-5-18") -notcontains $id) { throw "unexpected allow $id" }; if ($id -eq $env:OPERATOR_SID -and ($r.FileSystemRights -band [Security.AccessControl.FileSystemRights]::FullControl) -eq [Security.AccessControl.FileSystemRights]::FullControl) { $opOk=$true } }; if (-not $opOk) { throw "operator FullControl missing (incl empty DACL)" }; $stage="write"; $fs.Write($snap,0,$snap.Length); $stage="flush"; $fs.Flush($true); $stage="done" } catch { $kind="partial-possible"; if ($stage -eq "acquire" -or $stage -eq "validate" -or $stage -eq "establish") { $kind="pre-write-nobytes" }; $fail="outcome=$kind stage=$stage path=$bk orig=[$($_.Exception.Message)]" } finally { if ($null -ne $fs) { try { $fs.Dispose() } catch { $disp=$_.Exception.Message } } }; if ($fail) { if ($disp) { throw "$fail dispose=[$disp]" }; throw $fail }; if ($disp) { throw "outcome=dispose-failed-after-write stage=$stage path=$bk dispose=[$disp]" }' || { echo "BK HELPER FAILED — outcome line above is authoritative (pre-write: zero bytes / post-write: partial artifact -> escalated-stopped, never digest-admitted, never auto-retry)"; exit 1; }
# predicate notes: GetAccessControl on the RETAINED handle (never by pathname); RAW descriptor distinguishes null DACL (`DaclPresent=false` ⇒ throw) from empty DACL (zero rules ⇒ operator-grant check fails ⇒ throw); inherited rules INCLUDED (`$true,$true`); ANY Deny ⇒ throw; non-FileSystemAccessRule ⇒ throw; query/parse failure ⇒ throw. ZERO bytes only on create/validate throws; write/flush/dispose failures may leave a PARTIAL artifact — never digest-admitted, escalate with pathname+stage (Step 11).
D_BK=$(dg "$BK") || exit 1; D_LIVE=$(dg config.yaml) || exit 1
test "$D_BK" = "$HSNAP" && test "$D_LIVE" = "$HSNAP" || { echo "THREE-WAY MISMATCH — abort, snapshot void"; exit 1; }
echo "HSNAP verified: $HSNAP"
```
Expected: script reaches the final echo (enforced equality, not printed digests). Any failure → abort BEFORE mutation, discard ALL settings from the voided snapshot, re-snapshot from scratch. Negative cases (required demonstrations on a SCRATCH copy, never the live file; each must exit nonzero with Step 6 never reached, outcomes in Step 11 notes): (1) snapshot tamper — modify live bytes between capture and backup → `D_LIVE != HSNAP` abort; (2) missing/unreadable digest input → `dg` fails nonzero; (3) forced digest-command failure (PATH-shadowed `sha256sum` exiting 1) → pipefail aborts; (4) SUCCESSFUL malformed output (shadow `sha256sum` printing `garbage`/63-hex/65-hex/multiline) → REJECTED by the 64-hex validation, nonzero exit. Empty==empty never passes. Historical `…deploy-…` backups untouched/irrelevant.

- [ ] **Step 6: Offline cutover set (core stopped) — ANY failure after the first mutation fires Step 9 recovery.** In order: (0) AUTHENTICATE baseline: current config hash MUST == Step 5c `$BK` digest (any other value = intervening edit since backup → Step 9 drift path, core stays stopped, NO Step 6 edit). (1) PREPARE-OFFLINE: load `$SNAP` ONCE into an in-memory byte array, REQUIRE `dg_bytes(array) == HSNAP` (mismatch = snapshot mutated since 5c → Step 9 drift, NO candidate built); build the candidate config FROM THAT ARRAY (never pathname-re-read), validate its complete diff vs the array's authenticated bytes (authorized-only), bind the locked write to the validated candidate bytes (same array discipline as Step 9 restore). Scratch case (Step 3c): substitute `$SNAP` after 5c → digest mismatch aborts, altered bytes never reach active config. IMMEDIATELY before writing re-hash active config (MUST still == `$BK` digest/`HSNAP` — an intervening save aborts to Step 9 drift, its bytes PRESERVED, never overwritten by a stale-buffer edit), then apply via MANDATORY Windows conditional write: open the target handle, take `LockFileEx(LOCKFILE_EXCLUSIVE_LOCK)` at CPA's EXACT range (`OffsetHigh = 1<<30`, 1 byte — `config_file_windows.go:14-20`, so CPA's management saves contend on the SAME byte lock), re-hash through THAT handle, write in place through THAT handle (`WriteAt`+`Truncate`+`Sync`, mirroring `overwriteConfigFile`), verify hash, unlock+close — all under the lock (mechanism: a one-shot operator helper binary/script using `LockFileEx` via PowerShell/.NET `FileStream.Lock` on the same range, or `flock` ONLY if a scratch interoperability case proves it contends with a `LockFileEx` holder on this host — unproven ⇒ helper-or-abort). Lock acquisition failure/timeout → ABORT cutover untouched (Step 9 drift path). Scratch cases (required, deterministic): (a) save BEFORE lock → under-lock re-hash mismatch aborts, save survives; (b) writer during lock → excluded until release (its `LockFileEx` blocks/fails); (c) lock unavailable → no-write failure. Same primitive in 8b/9 (Step 9's unlocked-copy language superseded by this paragraph). Candidate = verbatim copy of current `model-meta-sync` mapping WITH no-write overrides (`sync_on_start: false`, `interval_minutes: 0`) AND explicit `enabled: true` on the fork subtree (intended fork state established offline, not inherited-or-absent); set both originals `enabled: false`. Verify by re-reading the edited config before any DLL move: fork subtree present with `enabled: true` + no-write keys; both originals `enabled: false`; no pre-existing fork subtree was overwritten (Step 5a rejection); fork `config_path` re-resolved == Step 5b2 target (unchanged by the edit — the copy must not have ALTERED it). VALIDATE the complete diff vs the authenticated `$BK` baseline: ONLY the authorized changes (new fork subtree = baseline mapping + 3 overrides, two `enabled: false` flips) — any other diff (editor churn, unrelated keys) → Step 9 drift path, `Hcut` NOT admitted. Only then RECORD `Hcut` := sha256 of the validated edited bytes AND require active-file hash == `Hcut` (before any startup) — a first-class rollback classification state (below). (2) `mkdir -p plugins/_disabled`; move BOTH original DLLs there (`mv` each; verify each landed + source gone). (3) copy fork DLL in; verify `sha256sum` == `DLL_SHA` (mismatch = Step 9 trigger, do not start) AND `plugins/windows/amd64/` contains it and neither original (exact `ls`). Re-verify `DLL_SHA` before EACH authorized fork startup (Step 7, Step 8b). Failure at ANY sub-step (edit error, failed move, collision) → STOP, execute Step 9 recovery immediately (core still stopped — partial state is safe and recoverable offline; never "start and see"). Expected final offline state: core stopped; only fork DLL discoverable; `_disabled/` holds both originals (hashes match Step 5a); config carries no-write fork subtree + disabled originals.

- [ ] **Step 7: ONE bounded startup + inventory gate.** Start core via launcher ONCE. Readiness: poll `GET /v0/management/model-transparency/status` (management auth) every 2 s up to 60 s → Expected: `{"ok":true,"plugin":"model-transparency","version":"0.1.0",...}`. No second attempt: timeout, crash loop, or launcher failure = Step 9 trigger (iii) immediately. PRE-AUTHORIZATION GATE = Step 3c (must already be satisfied+recorded before Step 4 ran; re-verify its Step 11 record here). Inventory (management auth): `GET /v0/management/plugins` (`ListPlugins`, `server_management.go:35`) → assert the entry `id=model-transparency` has `effective_enabled: true` (fields verified: `id`/`registered`/`enabled`/`effective_enabled`, `plugins.go:27-43`) AND entries `model-meta-sync`/`model-efforts` are absent or `effective_enabled: false`; `GET /v0/management/model-meta-sync/status` with management auth → must be 404 (route-not-found), WITH positive control: the same-auth `GET /v0/management/model-transparency/status` in this step returned 200 (auth+transport proven, so the 404 means unregistered — not auth/transport failure). 401/403/5xx/redirect/transport error on EITHER = verification FAILURE → Step 9 trigger (i); never read non-404 as 'absent'. Either original effective OR fork absent → Step 9 trigger (i). (Step 6's physical DLL move makes this a formality — if it fires, something cached the load; rollback, don't debug live.)

- [ ] **Step 8: Live verification — ONE allowlist for Steps 7–8, exhaustive.** Catalog requests (4)(5) carry Step 3b's FULL admission predicate: authenticated HTTP 200, parseable envelopes, matching NONEMPTY ID coverage, ≥1 native-efforts witness — empty/non-comparable/witnessless = Step 8 FAILURE (trigger (ii) via Step 9; `deferred` may NOT be recorded on vacuous equality). Retain both bodies as the Step 8b exposure baseline. Permitted live requests (management/client auth from `$BK`, never printed): (1) `GET /v0/management/model-transparency/status`; (2) `GET /v0/management/plugins`; (3) `GET /v0/management/model-meta-sync/status` (absence check only); (4) client `GET /v1/models` plain-UA; (5) client `GET /v1/models` grok-UA — per-model arrays equal, single injection; (6) `POST /v0/management/model-transparency/sync?dry_run=1` with config sha256 before/after (identical + `written:false`). NOTHING else touches live. PROHIBITED: real sync, config edits beyond Step 6, wildcard rebinding, stub upstreams (smoke-only, Step 3). The no-write subtree (Step 5b) guarantees no background sync fires during this window (`sync_on_start: false` + `interval_minutes: 0` ⇒ `startBackground` starts no loop, `main.go:296`); verify additionally via `/status` `last_run` absent/null before probe (6). Any failure → Step 9 trigger (ii). Old history file stays orphaned (spec §6); do not delete.

- [ ] **Step 8b: Activation (separate, authorized, AFTER Step 8 passes) — restore RECORDED settings, verify by outcome class.** Restore the Step 5b-recorded effective values into `plugins.configs.model-transparency` (`sync_on_start`/`dry_run_on_start`/`interval_minutes` exactly as recorded from the live `model-meta-sync` subtree — do NOT hardcode; live at design time `sync_on_start: true`, `dry_run_on_start: false`, `interval_minutes: 0`, re-read at cutover) — FIRST repeat Step 4's barrier (fail-closed double enumeration, exact-zero count required): failed/unverifiable stop → NO offline edit, enter `escalated-running` (Step 11) with observed state. Only then BACKUP-AUTHENTICATION PREREQUISITE: read the recorded `$BK` into one buffer, REQUIRE digest == `HSNAP`, derive all three effective settings from THAT buffer (documented defaults applied) and REQUIRE agreement with the Step 5b record — any discrepancy/missing/unreadable → NO edit, escalate (evidence to Step 11). Then AUTHENTICATE before editing: current config hash MUST == `Hcut` (any other value = unexplained intervening edit → NO 8b edit, Step 9 classification handles it — never launder drift into `H0`). Preserve to a collision-checked side copy (`test ! -e` destination; REQUIRE preserved-copy sha256 == recorded `Hcut` — intervening edit between authentication and copy = mismatch → drift path, NO edit); IMMEDIATELY before mutation re-hash active config (MUST still == `Hcut`); edit ONLY the three recorded keys; validate COMPLETE byte diff vs the preserved (digest-bound) bytes allowing only those three value changes (exact effective values + re-resolved target); compute `H0` FROM THE VALIDATED BYTES and REQUIRE active-file hash == `H0` before restart (`H0` admitted to Step 9's set ONLY via this bound path; any mismatch = drift, undo-nothing/stop/escalate). Restart ONCE; readiness = Step 7 poll via allowlist entry (1) (`GET …/model-transparency/status`). Allowlist for 8b = (1) status, (2) plugins list, (4) plain, (5) grok. Verification by recorded-trigger class (from `startBackground`, `main.go:296,317`: loop exists iff `sync_on_start || interval>0`; startup sync runs iff `sync_on_start`). RUN IDENTITY (applies to 8b AND Step 9): reports carry NO trigger field (`RunReport` verified: `started_at`/`dry_run`/`ok`/`written`/`backup`/`config_hash_*` only) — identify the startup run by correlation, never by recency: `started_at` ∈ [core-start + `startupSyncDelay`(3 s) − 5 s, core-start + 120 s] (the startup window; `backgroundSync` runs after the delay, `main.go:317-327`) AND hashes/backup correlate to that same run (above). Tick overlap: with `interval_minutes > 0` a scheduled run inside the window is possible only if interval < window (interval is minutes-scale; a 1-minute interval CAN overlap) — if `interval_minutes × 60 < 180` (window+delay), startup-vs-scheduled is INDISTINGUISHABLE: verification FAILS CLOSED (record `unverifiable-overlap`, trigger Step 9) unless `last_run.started_at` lands inside the startup window AND before the first tick deadline (core-start + interval) with correlating hashes. Never accept 'latest last_run' bare.
  - **MANDATORY for EVERY class, after readiness:** allowlist (2) inventory (fork `effective_enabled: true`, both originals not effective) + (4)(5) plain-vs-grok per-model equality. A successful sync NEVER substitutes for these (restart could break interception while sync still works). For a WRITING startup run, DERIVE the expected observation from `last_run` (its per-provider `changes` list) + post-write config BEFORE probing: PER-MODEL FIELD SETS (independent per model — a thinking-only change on model X does not excuse display/context checks on model Y): for EACH changed model, derive its expected post-write field values from its report entry (levels/display-name/max-context-length/modalities as applicable) and require grok convergence on EVERY changed field (≤10 s poll; plain mirror ≤ TTL+reload ~35 s). Also compare EXPOSURE: grok ID set vs the Step 8 pre-activation grok ID set — a changed model that VANISHED is a registration regression (trigger), never auto-classified unobservable. CLASSIFY EACH CHANGED MODEL before probing, by mapping report changes → post-write config entry (`name`/`alias`) → catalog ID the verification client sees (alias if set, else name; provider prefix rules per CPA registration — the mapping is READ from the post-write config + grok listing, never assumed): OBSERVABLE = mapped ID present in grok listing (efforts/context/display checks above apply); UNOBSERVABLE = mapped ID absent from grok AND absent from the pre-activation listing AND explained by post-write config (provider `disabled: true`, no alias/name mapping to any listed ID) — record per-model `unobservable: <config evidence>`; absence WITHOUT config explanation, or disappearance vs pre-activation listing, = Step 9 trigger (ii). Unobservable models NEVER satisfy reload-by-equality. Writes touching NO `thinking.levels` (per-model: models WITH level changes use the field-set rule above; models WITHOUT use this): grok must show new display/context/modalities for OBSERVABLE changed models ≤10 s; if NO changed model is observable, acceptance = `last_run.ok` + hash/backup + inventory + explicit `reload: unobservable (N models, reasons recorded)` — never bare plain==grok equality. Timeout/mismatch → Step 9 trigger (ii).
  - **Startup dry-run** (`sync_on_start: true` AND `dry_run_on_start: true`): poll (1) ≤120 s for a COMPLETED run (`last_run` present, `error==""`, `ok==true`, `last_run.dry_run == true` REQUIRED — mode mismatch = trigger (ii)) with `written == false` REQUIRED and config hash == `H0` exactly; pending `changed_fields > 0` is EXPECTED here (dry run reports, never writes). `written == true` in this class = policy violated → Step 9 trigger (ii) immediately.
  - **Startup sync, non-dry** (`sync_on_start: true`, `dry_run_on_start: false`): poll (1) ≤120 s for a COMPLETED run (`error==""`, `ok==true`, `last_run.dry_run == false` REQUIRED — a dry report here can masquerade as in-sync; mismatch = trigger (ii)), then by `written`: `true` → FULL CORRELATION: pre-restart inventory of `…bak-modeltransparency-…` files captured before this restart; exactly ONE new backup since, named by `last_run.backup`, content hash == `H0`; `last_run.config_hash_before == H0`; observed post-write hash != `H0` AND == `last_run.config_hash_after`; parsed post-write config contains the report's `changes` values (older backups/unrelated edits FAIL). `false` (already in sync) → hash == `H0` AND report invariant `ChangedFields == 0` with `Warnings` empty-or-explained (a non-dry `written:false` with `ChangedFields > 0` is a SUPPRESSED write, not in-sync — reject → trigger (ii); cf. `runSync`: `changedTotal==0` is the only non-dry no-write path, `sync.go:1002-1009`). Error/non-ok or hash/backup mismatch → Step 9 trigger (ii).
  - **Interval-only** (`sync_on_start: false`, `interval_minutes > 0`): verification window = [restart, restart+min(60 s, interval×60 − 10 s)] — if `interval_minutes × 60 < 70` the window cannot close before the first tick: FAIL CLOSED UNCONDITIONALLY (record `unverifiable: tick-before-verification`, Step 9 — there is NO startup run in this class to correlate, and any appearing run is by definition unexpected). Within an admissible window ALL checks must COMPLETE inside it: mandatory checks + hash == `H0` at window end + `last_run` absent throughout (any appearance = trigger (ii)). First scheduled run itself NOT awaited beyond the window.
  - **Both disabled** (`sync_on_start: false`, `interval_minutes: 0`): mandatory checks + config hash == `H0` exactly + `last_run` ABSENT (any completed/unexpected run = unexplained write → trigger (ii)); never flip settings to manufacture a run.


- [ ] **Step 9: Rollback / partial-state recovery (stopped-core; triggers: any Step 6 mutation failure, (i) inventory, (ii) probe/activation failure, (iii) single startup failure/timeout).** Procedure (idempotent — safe from ANY partial state): (1) stop core via launcher; pass Step 4's barrier (fail-closed double enumeration, zero count) — Step 9(1) is where most offline mutations hang, so no shortcut here; if it will not stop, escalate to operator (state remains UNCONFIRMED/RUNNING — leave the process and config untouched, do not force-edit under a possibly-running core; record `escalated-running`). (2) AUTHENTICATE `$BK` BEFORE touching config: `test -r "$BK"` AND `sha256sum "$BK"` == digest recorded in Step 5c (recorded independently at backup time — never recompute-and-compare-to-itself). Missing/unreadable/mismatch → STOP: leave current `config.yaml` UNTOUCHED, core stays DOWN, escalate with both digests. Only on match, ONE LOCKED SEQUENCE (supersedes any classify-then-restore split — no pre-lock capture/classify survives): (0) open destination handle + exclusive `LockFileEx` (Step 6 primitive/range; unobtainable ⇒ STOPPED escalate, zero writes); (i) UNDER LOCK: read active bytes via handle → `Hcur`; (ii) under lock: preserve aside FROM THE HANDLE BYTES (exclusive-create verified side copy, digest == `Hcur`); (iii) UNDER LOCK: CLASSIFY `Hcur` ∈ {`$BK` digest (untouched), `Hcut` Step 6 cutover state (routine pre-activation rollback — Steps 7/8 failure), Step 8b pre-start digest (`H0`, admitted only via the authenticated-edit path above), Step 8b post-activation hash (admitted ONLY if 8b's full correlation for its class SUCCEEDED — a hash observed during failed/incomplete activation is UNCORRELATED and classifies as drift; DECISION CASE: report hash matches current but backup correlation failed → DRIFT (completed report alone authorizes NOTHING; no alternative category admits it))} → EXPLAINED: NO generic 'explained by reports' category exists — admission is ONLY via the enumerated authenticated transitions above, each with ALL its correlation checks satisfied. restore CONTINUING UNDER THE SAME LOCK (no re-acquisition, no unlocked window): (b) load `$BK` into an in-memory byte array (helper-internal; `dg_bytes(array)` — never pathname `dg()`), == Step 5c or STOP; (c) under-lock active-via-handle digest == `Hcur` (from (i), same handle) or STOP-reclassify; (d) write ARRAY bytes via the SAME handle, flush/sync; (e) under-lock re-hash == Step 5c; (f) unlock+close. In-place modification of an on-disk buffer file is impossible by construction (no file); pathname replacement of `$BK` after (b) cannot affect the array. Scratch cases (PENDING proofs, required before rollout authorization): `$BK` pathname replaced after (b) → only authenticated bytes land; buffer-path replacement attempted → no effect (handle-bound); lock unavailable → no-write failure. ∉ set (unexplained drift — incl. Step 6 partial-edit states, which classify here by their intermediate hash) → STOP: current file stays ACTIVE (preserved copy is evidence, not a replacement), core stays DOWN, escalate for operator reconciliation; `$BK` restore only after explanation or explicit operator authorization recorded in Step 11. (3) FORK-DLL DECISION TABLE (`model-transparency-v0.1.0.dll` target; `DLL_SHA` from Step 2): absent → leave (nothing to do). Present + hash == `DLL_SHA` → remove. Present + hash mismatch/unreadable → NEVER delete: move to a collision-checked quarantine OUTSIDE discovery (`plugins/_quarantine/<ts>-model-transparency-v0.1.0.dll`, `test ! -e` first), record observed hash + disposition, escalate (possible substituted artifact — operator forensics decides). Restart barrier (in (5)): discovery dir contains NO `model-transparency*` file in either case. (4) DLL restoration DECISION TABLE, per original (hashes from Step 5a; locations: `amd64/` = A, `_disabled/` = B): A-only + hash matches → leave in place. B-only + hash matches → `mv` B→A (only if A absent — `test ! -e A` first). Both present: hashes equal AND both match Step 5a → remove the `_disabled/` copy (identical duplicate, safe); hashes differ or either mismatches → STOP, core stays DOWN, escalate with both hashes recorded (never overwrite/discard an unverified copy). Neither present, or sole copy hash mismatches → STOP, core stays DOWN, escalate (missing/corrupt original — restoring from `$BK` does not fix DLLs; operator supplies verified copies). (5) RESTART BARRIERS — ALL must pass before starting: `$BK` digest re-verified == Step 5c digest; restored config hash == `$BK` digest; both originals in A with Step 5a hashes; no `model-transparency*.dll` anywhere under `plugins/`; fork subtree absent from restored config. Any barrier fails → STOPPED, escalate, do not start. (6) Start ONCE; post-rollback verification, BASELINE-RELATIVE TO STEP 3b (all four combos defined): readiness+auth control = authenticated `GET /v0/management/plugins` → 200 ≤60 s (host endpoint independent of BOTH originals — never gate readiness on a plugin route). Inventory: each original's `registered`/`effective_enabled` == its Step 3b runtime baseline; no `model-transparency` entry. Route: meta-sync status == baseline outcome (200 iff baseline-effective, else the baseline's exact non-200). Models, STARTUP-WINDOW: classify restored meta-sync by Step 3b baseline-effective + `$BK` settings (`sync_on_start`/`dry_run_on_start`/`interval_minutes`): STARTUP-TRIGGERED (effective AND `sync_on_start:true`): poll status ≤120 s for a COMPLETED run (`last_run` present, `error==""`, `ok==true`, `last_run.dry_run ==` recorded `dry_run_on_start` REQUIRED) BEFORE any snapshot comparison — absent/pending `last_run` is NOT "did not write" (inventory 200 proves registration, not sync completion); timeout/error → verification FAILURE (stop+escalate). Run identity per Step 8b's correlation rule (started_at window + hash/backup correlation; overlap fails closed). Then branch on (`dry_run_on_start`, `written`): dry-run → REQUIRE `written==false` + hash==`$BK` digest + snapshot==baseline (`written==true` here = policy violated → FAILURE); non-dry `written==false` → REQUIRE `ChangedFields==0` + hash==`$BK` digest + snapshot==baseline (already-synchronized restoration — legitimate, NO backup required); non-dry `written==true` → ALL of: pre-restart inventory of `…bak-modelmetasync-…` files (ORIGINAL writer's prefix — fork already removed; `.bak-modeltransparency-` checks belong to fork activation only) shows exactly one NEW backup named by `last_run.backup`, content hash == `$BK` digest; `last_run.config_hash_before` == Step 5c `$BK` digest REQUIRED (missing/mismatch = verification FAILURE); post-run config hash != restored digest AND == `last_run.config_hash_after`, AND per-model field-set convergence per Step 8b's rule AGAINST THE STEP 3b RUNTIME CATALOG (recorded IDs/mappings/observable fields — the comparison baseline for restored-writer rollback in ALL trigger paths incl. Step 6/7 failures where no Step 8 listing exists; Step 8b activation uses the Step 8 pre-activation listing instead) (changed observable fields converge, unchanged efforts preserved, unobservable classified by config evidence; baseline-equivalent efforts ALLOWED when the write didn't touch them); parsed post-write config contains the report's `changes` values — older matching backups or unchanged/reverted configs FAIL. Difference is required ONLY field-wise: fields whose expected post-write values differ from baseline must differ observably; unchanged efforts stay baseline-equal (a display/context-only or entirely-unobservable write legitimately leaves the efforts snapshot baseline-identical — acceptance via Step 8b's field-set + unobservable classification, never via snapshot inequality). CLASSES (explicit, by baseline-effective + `$BK` settings): INEFFECTIVE (not baseline-effective): no run possible; hash==`$BK` + snapshot==baseline. BOTH-DISABLED (effective, `sync_on_start:false`, `interval 0`): no run awaited; hash==`$BK` + `last_run` absent + snapshot==baseline. INTERVAL-ONLY (effective, `sync_on_start:false`, `interval>0`): Step 8b's rule verbatim — window [start, start+min(60 s, interval×60−10 s)], interval×60<70 FAILS CLOSED unconditionally, within window require hash==`$BK` + `last_run` absent + inventory + baseline-relative catalog; record horizon+outcome. STARTUP classes per the dry/no-op/written branches above. Efforts expectations baseline-relative throughout: effective → plain mirrors grok (after derived convergence); ineffective → plain stripped, grok native (never require equality, never require grok stripped). Combos: (meta ON, efforts ON) → both routes+injection as baseline; (ON, OFF) → meta route 200, NO injection required; (OFF, ON) → meta route = baseline non-200, injection required; (OFF, OFF) → neither; inventory+auth control still prove restoration. Any failure → STOP core, escalate with `$BK`+hashes (no restart loops). Record `branch: rolled-back` + trigger + all hashes + verification output in Step 11.

- [ ] **Step 10: Commit (scoped).** Commit diff estimate: **~0 chars of source** (DLL is a build artifact — workspace `.gitignore` covers `plugins/*`; do not `git add` the DLL or any live-host file). If Step 2 required a build-script/doc tweak, commit only that: `git commit -m "build: model-transparency v0.1.0 workspace-local c-shared build"`. Live-host changes (Steps 4–9 incl. 8b) are operator actions on the target host, not repo commits.

- [ ] **Step 11: Judge-gate.** `judge_check` goal "DLL built, isolated smoke passed, live rollout + rollback recorded", test command = Step 1 gate commands, output = `ok` + audit `PASS` lines; notes MUST record, per the ONE branch taken (evidence required ONLY for reached steps; unreached steps recorded `not run: <reason>` — never fabricate):
- `activated`: Step 3 smoke incl `wildcard: passed|skipped(no isolated env)` + `DLL_SHA` deployed-digest equality; Step 8 allowlist results (each numbered check pass/fail); 8b class + recorded settings verbatim; `H0` + post hashes; backup digest iff written; completed-run evidence IFF startup-triggered class (startup-dry/startup-writing), else `no-startup-run: class=<interval-only|both-disabled>, horizon=<interval>`; inventory + derived-convergence results.
- `deferred`: Step 3 + Step 8 results; `8b: not run (not authorized)`; no-write settings proof. NEVER worded as activated.
- `aborted-pre-mutation`: Step 3b/5 failure point + baseline digests; Steps 6–9 `not run: aborted at Step <n>`.
- `rolled-back`: trigger; reached-step results only (Steps 6–8 marked `not run` where unreached); Step 9 hashes + baseline-relative verification.
- `escalated-stopped`: failing barrier + digests/hashes where captured; core-state (down) confirmed; IF a partial backup artifact exists: exact pathname + helper stage + `partial-backup-possible: true`, NOT digest-admitted, reconciliation pending with operator. - `escalated-running`: stop/verify failed at Step <4|8b|9> — observed process state verbatim + CHRONOLOGICAL mutation log (each completed/attempted mutation with digests) + attestation scoped to `no offline edits attempted AFTER the failed stop barrier at Step <n>` (pre-barrier completed mutations listed, never denied) + operator handoff. Digests/hashes required ONLY where their capture step succeeded (Step 5a/5c); failures before Step 3b record `baseline: not captured (<reason>)` — `aborted-pre-mutation` covers both pre-3b and 3b/5 aborts with the failing step named.

---

## Self-review (run before execution handoff)

**1. Spec coverage → task mapping:**
- §1 Intent / §3 Goals (one DLL, both halves, fail-open) → Tasks 1+2 (identity+one bridge) and 3+4 (both halves live).
- §2 facts 1–4 (write half: in-place hash-guarded writes, sync semantics, triggers/routes, config surface) → Task 1 verbatim copy + Task 5 pins; no logic edits anywhere (Tasks 1–4 diffs to `sync.go`/`config.go`/`names.go` are identity strings only).
- §2 facts 5–6,10 (interceptor-only donor, twin fetch, no registrar) → Tasks 3–4 ports; no `ModelRegistrar`, no `RequestInterceptor` declared (Task 2 Step 5 sets exactly the two capabilities).
- §2 fact 7 (independent capability booleans) → Task 2 Step 5 + `TestRegistrationAdvertisesBothCapabilities`.
- §2 facts 8–9 (no host config API / scheduler; in-place write must stay) → Global Constraints + Task 1 verbatim `writeConfigAtomic`/`writeFileInPlace`.
- §2 fact 11 (build: PATH+CC C:/ form, `-trimpath -buildmode=c-shared`, stamp, `.h` removal) → header env line (Global Constraints) + Task 7 Step 2. Verified locally: absent MinGW on `PATH`, `cgo.exe` exits 2 on `runtime/cgo` even for a hello-cgo probe; with `PATH`+`CC` both donor suite and scratch meta-sync suite build/run.
- §4A merge (envelope choice = donor helpers kept; registration dropped; `pluginVersion` var only — donor `const` never ported) → Task 2 Steps 3/6; §4B/§4C/§4D rejections honored (one DLL, twin kept, no registrar).
- §5.1 write data flow → Task 1 copy unchanged; §5.2 broadcast flow (guards, 30 s fresh-only cache, ≤8 MiB intercept / ≤4 MiB twin, per-model independent parse, strict normalize, `data`+`models` merge, rewrite-only-if-changed) → Task 3 port + carried donor tests asserting each guard.
- §5.3 composition (halves share DLL, never read each other's files) → Task 4 Step 6 cross-half test (management answers after intercept on shared `pluginState`).
- §6 identity (name/author/repo/no-logo/0.1.0, DLL filename, route prefix, resource base, history suffix, backup prefix ×3, changelog.js URLs, orphaned old history) → Task 1 Steps 4–7; Q2 logo test deleted rather than weakened.
- §7 layout table → Tasks 1/3/4 file lists match (incl. `shared_library_unix.go` carried per Q8, `cmd/zipdist` **not** ported — store packaging is a non-goal, spec §3/§6; note the deviation: carried `localization_test.go::TestStoreRegistryHasBilingualLocales` reads `../store/registry-entry.json`, so Task 1 Step 1 creates the renamed `store/registry-entry.json` (1335 chars) to keep it green without porting zipdist).
- §7.1.1 symbols + unified host store (Q4) → Task 1 Step 4 renames, Task 2 Step 4 unification + shutdown reset. §7.1.2 one dispatch → Task 2 Step 5. §7.1.3 envelope + 8 MiB ceiling → Task 2 Step 3 + Task 3 `maxInterceptBodySize`. §7.1.4/Q9 cgo-always, no `plugin_nocgo.go` → Global Constraints + Task 3 Step 1 exclusions; donor `!cgo` test cases referencing the stub are dropped with it (donor `plugin_test.go` is `//go:build cgo` throughout — verified, so no case loss beyond the file's own tag).
- §7.2 lifecycle (both capabilities, schema cap 8, quiesce clears cache + ok + loop NOT stopped, RPC shutdown case added, in-flight via `abiState.inFlight` + cache inside `pluginState`) → Task 2 Steps 5–6 (quiesce test asserts cache-clear AND open background `stop` channel) + Task 6 Step 1 (deterministic entered/release barriers under real `fetchLevelsLive`; mandatory generation guard (Step 1a)). Reconfigure-race: covered indirectly — reconfigure swaps `abiState.plugin` under lock while in-flight calls hold the old pointer (`beginPluginCall`/`inFlight`); the quiesce test exercises the same old-state completion path. No separate reconfigure test is claimed.
- §7.3 state (cache + `fetchLevels`/`hostCall` seams inside `pluginState`) → Task 2 Step 6 + Task 3 state-move rule.
- §8 licensing (LICENSE kept + fork line, NOTICE, no upstream-repo claim) → Task 1 Step 8 + `pluginRepo = "local/unpublished"`.
- §9.1 carried suites adapted; `plugin_nocgo.go` cases dropped under Q9 → Task 1 Step 6 (meta-sync suite) + Task 3 Step 4 (donor suite). §9.2 new merged cases: both-capabilities ✓ Task 2; intercept pass-through matrix ✓ Task 3 carried tests; `-race` quiesce-during-intercept ✓ Task 6 Step 1–2 (reconfigure shares the old-state path, see §7.2 line); quiesce-clears-cache ✓ Task 2 (cache + loop-open assertions); management-after-intercept ✓ Task 4 Step 6; backup prefix+prune ✓ Task 1 rename + Task 6 Step 4. §9.3 audit retargeted ✓ Task 6 Step 3 (required=`abi.go`+4 donor files, scan-list guard, `abi.go` function-scoped to the 6 relocated donor funcs, sanity-break must FAIL). §9.4 vet/gofmt/test + cross-build + `-v<semver>` ✓ Task 7 Steps 1–2. §9.5 isolated smoke ✓ Task 7 Step 3 (deterministic stub-upstream fixture: known change, declared+undeclared models, dry-run byte-identity, backup/history existence, wildcard fail-open). §9.6 rollout ✓ Task 7 Steps 4–9 (STOP+verify exit; preflight+hashes; `$BK` backup+digest; offline move-both-DLLs+no-write subtree; ONE bounded startup+inventory; exhaustive live allowlist; separate authorized activation 8b; idempotent stopped-core rollback with post-rollback verification).
- §10 Q1–Q3/Q6 answered identity/placement → header + Task 1; Q4/Q5/Q7/Q8/Q9 builder's calls → Task 2 Step 4 (Q4), Task 2 Step 5 (Q5), Task 4 `debugLog` keeps `MODEL_EFFORTS_DEBUG` (Q7), Task 1 Step 1 carries `shared_library_unix.go` (Q8), Global Constraints (Q9).
- §11 recap → Global Constraints verbatim one-liners.

**2. Step scan:** Every step names one action with a checkable result (test code with spec values, exact signature+file, or exact command+expected output). No `TBD` lines remain. The Task 2 merge_test quiesce test's background assertion is real code (open `stop` channel after quiesce, contrasted by carried `TestShutdownStopsBackgroundLoop` where shutdown closes it). Task 4's auth pin asserts the exact `fetchLevelsFromTwin` guard (`selfAddressFn()==""` ⇒ `errNoHost` before any call) with a verified-loopback positive control — non-loopback rejection lives in discovery (carried listener tests), not in this pin. The remaining conditionals each name their exact condition and edit: Task 6 Step 1a guard is MANDATORY (not conditional); the audit scan-list guard is applied unconditionally; Task 5 Step 3 fixture-shape fix (fix fixture, never `sync.go`).

**3. Type consistency (definition-before-use at every gate):** Task 2 Step 3 lands the donor pure-Go trinity (`mergeReasoningEfforts`, `debugLog`, `simpleError` + 4 sentinel errors) and envelope helpers; Task 2 Step 4 lands `hostCallLive` in `abi.go`; Task 2 Step 6 wires `p.hostCall = hostCallLive` and the ONE temporary `p.fetchLevels` fail-open stub. Task 3 consumes all of the above (defines: `handleResponseIntercept` method, `fetchLevelsLive`/`fetchLevelsFromTwin` methods, `parseLevels`/`valuesOf`/`normalizeLevelsStrict`, `isGrokShellUA`/`cloneHeader`/`mapHeader`, selfaddr trio) and Step 5 deletes both Task 2 seams (stub intercept + stub fetchLevels assignment) exactly once. Task 4 defines NO production symbol (donor `plugin_hostcall.go` never created). `pluginState.levels/now/fetchLevels/hostCall` field types identical in Tasks 2–4. `setABIHostAPI` ≠ donor `setHostcallHostAPI` (superseded). `rpcResponseInterceptRequest` (Task 3, donor `plugin_intercept.go:18-21`) reused by Tasks 4/6 tests via same package; `plainListBody` (Task 3 test copy) reused by Tasks 4/6 — single const.

**4. Review Focus coverage:** #1 → Task 5 `TestSyncClearsRemovedThinkingLevels`; #2 → Task 4 `TestTwinShapeDisappearanceFailsOpen`; #3 → Task 6 `TestQuiesceDuringInFlightIntercept` (`-race`); #4 → Task 5 `TestRunSyncConflictLeavesConcurrentSave` (+ carried unit test); #5 → Task 4 `TestTwinFetchDiscoveryFailureNeverSendsAuth` (+ carried `TestTwinFetchNeverUsesHostHeader`). Each pin lives in its owning task's step style (test-code step with spec values).

**5. Proportion:** Spec 694 lines; this plan measured at handoff (see judge proof) — signatures + assertions, no transcribed production bodies except where carried-over test code is itself the deliverable (Tasks 2/4/5/6 test steps). Per-task commit estimates: T1 ~215k, T2 ~8k, T3 ~47k, T4 ~8k test-only, T5 ~7k test-only, T6 ~28k (incl. ~0.5k production guard), T7 ~0k source chars — every task under the 350k target / 400k hard cap; T1 is the only large one and it is a verbatim copy (reviewable as `diff` against scratch, no new logic).

**Known pre-existing failure (not waived, not hidden):** `TestFailedWriteIsRecordedInStatus` FAILs on this Windows host against the pristine scratch tree (MSYS `chmod 0555` doesn't block the write; the test skips only for euid 0). Every full-suite command in this plan skips exactly that one test by name and says so; Task 7 Step 1 stops the rollout on any *other* failure. Revisit if the suite moves to a POSIX CI host, where it should pass unskipped.
