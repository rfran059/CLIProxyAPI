# Model Transparency plugin

A CLIProxyAPI (CPA) plugin that combines two predecessor plugins:

- **Model metadata sync** (formerly `model-meta-sync`): fills per-provider
  model metadata (`display-name`, `max-context-length`, `input-modalities`,
  `output-modalities`, `thinking`) in your CPA config from each provider's own
  `/v1/models` endpoint.
- **Response interceptor** (formerly `model-efforts`): injects each model's
  `reasoning_efforts` into CPA model-list responses — `/v1/models` (including
  the `?client_version=...` Codex/CPA catalog variant) and `/v1beta/models` —
  fetched live from CPA's own grok-shell twin endpoint (30s cache, fresh-only,
  fail-open).

The sync half works on the CPA config YAML in place: reads it, matches
configured models against the upstream catalogue, writes the missing metadata,
keeps a backup of the original file, and records a change history you can
browse from the management UI.

## Build

Requires Go 1.26+ and a C toolchain (cgo).

Windows (DLL):

    GOOS=windows GOARCH=amd64 CGO_ENABLED=1 \
      go build -trimpath -buildmode=c-shared \
      -o model-transparency-v0.1.0.dll ./cmd/model-transparency-plugin

Linux (shared object): same command with `GOOS=linux` and `-o model-transparency-v0.1.0.so`.

## Install

Either install through the CPA plugin store (management API/UI, a registry
entry whose `artifacts` point at the built archive), or drop the built library
at `<plugins.dir>/<os>/<arch>/model-transparency-v0.1.0.dll` (e.g.
`installed/windows/amd64/...`) and restart the host.

## Host configuration

Add a `model-transparency` entry under `plugins.configs` in the CPA host
config. Field names are snake_case and must match the plugin's declared
fields — unknown keys are dropped by the host, and `enabled: true` is
required or the plugin is not loaded.

    plugins:
      enabled: true
      dir: "C:/path/to/installed"
      configs:
        model-transparency:
          enabled: true
          config_path: "C:/path/to/config.yaml"
          sync_on_start: true

Restart the host after changing plugin config.

## Options

| field | default | meaning |
| --- | --- | --- |
| `config_path` | host `-config` / `./config.yaml` | CPA config YAML to sync |
| `providers` | all enabled | provider name filter |
| `include_disabled` | `false` | also sync disabled providers |
| `mode` | `missing` | `missing`: fill empty fields (overwrite only `overwrite_fields`); `always`: recompute |
| `fields` | `display-name, max-context-length, input-modalities, output-modalities, thinking` | fields to sync |
| `overwrite_fields` | none | fields that may be overwritten in `missing` mode |
| `timeout_seconds` | `20` | upstream request timeout |
| `backup_keep` | `10` | backups retained (`deploy-*` never pruned) |
| `sync_on_start` | `true` | run one sync when the plugin loads |
| `intercept_responses` | `false` | OPT-IN response interceptor: omitted or `false` keeps sync-only behavior (no advertised `response_interceptor` capability and no dispatch, so upgrading an existing config never starts a second interceptor alongside `model-efforts`); `true` enables interception |
| `dry_run_on_start` | `false` | startup run is a preview only |
| `interval_minutes` | `0` | repeat sync every N minutes (0 = off) |
| `models_paths` | auto | per-provider models path override |
| `api_keys` | first configured key | per-provider key override |

## Management API

Routes are rooted at `/v0/management` (host auth as configured), except the
last row which is a resource endpoint at `/v0/resource/plugins/...`:

| method | path | purpose |
| --- | --- | --- |
| GET | `/model-transparency/status` | plugin config + last run report |
| GET | `/model-transparency/config` | effective config (secrets redacted) |
| GET | `/model-transparency/preview` | dry-run: show the patch without writing |
| POST | `/model-transparency/sync` | sync now (`?provider=` filters one provider) |
| GET | `/model-transparency/changelog` | change history page |
| GET | `/v0/resource/plugins/model-transparency/changelog` | history resource |

`POST .../sync?dry_run=true` behaves like preview.

## Behaviour notes

### Dashboard credential persistence

The dashboard's "Remember on this device" option stores the management key
only in browser localStorage, atomically as `{key, gen, unlockStartedAt,
writtenAt, storageGeneration}` under an origin lock, paired with a separate
storage generation marker. A transient 401/403 during startup or refresh locks
the in-memory tab UI but does not erase the remembered device credential;
explicit Logout/Forget and cross-tab revocation markers are the deletion
paths. A legacy raw-key value saved by an older dashboard build
with no generation marker is migrated under the acquired origin lock on the
first load: an applicable revocation tombstone is checked and cleaned before
any marker creation, otherwise the storage generation marker is written and
then the generation-bound JSON record is written as one atomic credential
write. The origin lock serializes cooperating tabs, though the marker and
record are two separate storage writes; the obsolete legacy metadata entry is
removed after a successful record write, and the session restores and
dispatches authenticated dashboard requests without re-entry. On any
marker/record write failure the page stays locked, the original raw key and
metadata remain byte-for-byte untouched (unless an applicable tombstone
applies, in which case the revoked credential and metadata are cleaned), and
a marker created solely for that failed migration is removed (best-effort;
the status reports an unconfirmed cleanup and any surviving marker is safely
reused by the next legacy migration). For modern records the generation binding is validated
before any tombstone is applied: a modern generation-bound record with a
missing or mismatched marker is never auto-migrated, deleted, or replaced and
stays locked byte-for-byte even when an applicable tombstone is present;
storage mutations never run without an acquired origin lock.

### Dashboard settings editing (live fields only)

The dashboard can edit only live-applying fields: `providers`,
`include_disabled`, `mode`, `fields`, `overwrite_fields`, `timeout_seconds`,
`backup_keep`. The redacted effective configuration is rendered alongside
those controls as read-only rows, including lifecycle/safety settings such as
`intercept_responses`, `sync_on_start`, `dry_run_on_start`,
`interval_minutes`, `config_path` and credential-bearing fields
(`***`-masked); read-only rows are never controls and never enter save
payloads. If any provider identity is masked or the effective view is
incomplete, provider selection is exposed explicitly as
`providers_read_only: true` with no editable providers list/placeholders, the
dashboard shows it read-only, and any provider update attempt is rejected
until the selection can be represented safely; timeout/other editable-only
saves still persist and host provider selection survives reload. Changes apply at runtime and are persisted to plugin-side
overrides at `<config_path>.model-transparency-settings.json` (or
`<pluginDir>/model-transparency-settings.json` when `config_path` is unset);
only fields the operator actually changed are sent/persisted, and the sidecar
is reapplied at load after host YAML. **Operator-controlled lifecycle/safety
settings are never editable or persisted by the dashboard and cannot be
overridden from the sidecar:** `config_path`, `sync_on_start`,
`dry_run_on_start`, `interval_minutes`, `intercept_responses`, `api_key`,
`api_keys`, `upstream_models_path`, `models_paths`. A sidecar containing those
keys is ignored (fail closed to host YAML). Credential scope is bound to the
original validated config: when a legacy global `api_key` or credential-bearing
`upstream_models_path` is present, `providers` cannot be replaced or widened;
per-provider `api_keys`/`models_paths` are keyed by provider name and are never
retargeted. To clear dashboard overrides: stop the host, delete
`<config_path>.model-transparency-settings.json`, restart (verify effective
settings). During cutover/fallback/rollback, inspect and delete that sidecar
while writers are stopped so host YAML safety settings are authoritative; if
the sidecar is intentionally left in place during rollback, record its
contents, note that predecessor plugins ignore it, and expect a later
re-enable of Model Transparency to reapply it unless it is removed.

- The plugin always advertises `management_api`; it advertises
  `response_interceptor` (and dispatches interceptor calls) ONLY when
  `intercept_responses` is explicitly `true`. The default is `false` so an
  existing/upgraded config stays sync-only and never races `model-efforts`.
  The plugin itself enforces no URL allowlist: CPA may invoke the response
  interceptor for model-list responses on `/v1/models` (including the
  `?client_version=...` Codex/CPA catalog variant), `/v1beta/models`, and
  `/v1/models/{id}` detail responses, and the plugin rewrites any response the
  host presents with an explicit `kind: model_list` AND `status: 200` whose
  body is ONE complete JSON object with at least one top-level model-list
  member (`data` and/or `models`) whose value is an array and no trailing
  content; every other kind, empty kind, non-200 (including 0), oversized/empty
  body, truncated/trailing/malformed body, non-array `data` or `models`
  (including `null`), duplicate member name ANYWHERE in the body (top-level
  including duplicate `data`/`models`, unrelated siblings, or a list entry that
  would be rewritten), or a body exceeding the structural bounds (max 4096
  total `data`+`models` entries, 4096 array elements, 1024 members per object,
  nesting depth 64, 1 MiB JSON tokens) is passed through BEFORE any fetch;
  those ineligible responses trigger no outbound request. Invalid UTF-8 bodies are rejected the same way,
  and structural scanning uses `UseNumber` so valid JSON numbers outside the
  float64 range pass through losslessly to the merge decoder. A body within
  structural bounds still has an aggregate merge work/output budget (8 MiB;
  retained document bytes + conservative re-encoding overhead + generated
  efforts are charged BEFORE expanding entries or marshaling output); an
  over-budget merge is detected after its twin fetch and fails open. Matched
  `data` entries are identified by `id`; `models` entries accept `id`, `slug`
  (Codex catalog) or `name` (Gemini catalog, optional `models/` prefix), so real
  host catalog shapes are injected too. Unrelated siblings and numeric fields
  round-trip losslessly. The twin catalogue parser enforces the same
  entry/member/array/depth/token limits and rejects duplicate top-level
  members before sizing any map, failing open (original response).
- Interception is **Windows + cgo only**: the twin fetch dials the CPA
  listener derived from `server.host`/`server.port` (legacy `host`/`port`) in
  the config file the plugin syncs (wildcard/empty bind normalizes to
  `127.0.0.1`; concrete non-loopback binds are rejected). Before ANY
  `Authorization` bytes are written, the plugin verifies the actual
  connection against the OS TCP table: the connected peer must equal that
  endpoint, a concrete-loopback LISTEN socket at that endpoint must be owned
  by this PID, and the SERVER-SIDE established row of this connection
  (local = that endpoint, remote = our dialer's local endpoint) must be owned
  by this PID — a CPA-owned client-side row alone is not accepted. A replaced
  listener, a connection to a different listener, a foreign-owned server
  socket, or incomplete enumeration closes the connection without sending the
  request. Redirects are never followed (the request is written by hand on
  the verified connection). One 5s timeout budget covers discovery + dial +
  verification + HTTP I/O. Discovery and post-dial verification are waited on
  only until that deadline/context cancels, and at most one non-cancelable
  worker each (config read + TCP-table enumeration; ownership check) may be
  outstanding, so a stalled worker makes new fetches fail open immediately
  instead of accumulating goroutines. Response headers are capped at 64 KiB;
  the DECODED body is capped at 4 MiB (applied after HTTP transfer decoding,
  so chunk framing never consumes the JSON allowance) with a separate 16 MiB
  wire/framing cap. Invocation and generation cancellation abort discovery,
  verification and I/O. Non-Windows builds always fail open (unit-tested), and
  the metadata sync half is unaffected.
- The levels cache (30s TTL, fresh-only) is scoped to a hash of the caller's
  `Authorization`; a request without `Authorization` never reads/writes it,
  another credential never sees a previous caller's levels, and the cache is
  cleared on reconfigure/shutdown.
- Requests whose User-Agent contains `grok-shell` are never rewritten
  (recursion guard). `MODEL_TRANSPARENCY_DEBUG=1` logs fixed stage names only
  (never headers, bodies, ids, ports, URLs or status codes).
- Backups are written next to the config as
  `<config>.bak-modeltransparency-<timestamp>` before any in-place write;
  `backup_keep` prunes old ones, `deploy-*` backups are never pruned.
- History is appended to `<config>.model-transparency-history.json`.
- The config is rewritten in place only after the original is backed up and
  re-verified; the write is verified against the live file afterwards.
- Model entries given as a bare `name:` are expanded with `alias` +
  `display-name`; a warning lists them in the run report.

## Cutover from model-meta-sync / model-efforts

Do all pre-cutover verification on an isolated host (a copy of the config and
a separate port), never by running the new plugin's sync alongside the
predecessor writer on the live host: while `model-meta-sync` is still enabled
it can satisfy a sync check by itself, and while `model-efforts` is still
enabled it can satisfy a `reasoning_efforts` check by itself.

**Prerequisite for disabling `model-efforts`:** successful interception MUST
first be demonstrated with the exact candidate DLL on an isolated copy of the
intended listener configuration (same `server.host` / `server.port` shape as
live). Interception only works when the config resolves to a CONCRETE loopback
address (`127.0.0.1`, `127.x.y.z`, `::1`, or `localhost`) and the OS listener
is owned by CPA on such a concrete address. A wildcard bind (`""`, `0.0.0.0`,
`::` in `server.host`, which is CPA's default) is rejected by the verifier
even though discovery normalizes it for dialing, and a concrete non-loopback
bind is rejected too. On such hosts `model-transparency` cannot inject:
**keep `model-efforts` enabled as the sole interceptor and set
`intercept_responses: false` on `model-transparency`** (this suppresses both
its advertised interceptor capability and dispatch). Do not disable
`model-efforts` on a wildcard/non-loopback host unless the isolated copy of
that exact listener configuration has proven injection.
**Wildcard predecessor limitation (rehearsed):** on the isolated wildcard
listener fixture, predecessor `model-efforts` ALONE also returned
`reasoning_efforts`-free responses (same baseline as Path B with sync-only
Model Transparency), i.e. the predecessor cannot inject on that wildcard
configuration either; Path B therefore preserves that baseline and is NOT a
proven injection fallback there. Injection in Path B requires a concrete
loopback listener where the predecessor itself injects; document this
limitation instead of treating an unchanged wildcard response as preserved
efforts.

Pre-cutover rehearsal (isolated host, predecessors not running):
1. Copy the DLL to a scratch `<plugins.dir>/windows/amd64/`, write a copy of
   the config, add `plugins.configs.model-transparency` mirroring the
   `model-meta-sync` settings (same `fields`, `overwrite_fields`, `providers`,
   `mode`, `config_path` = that config copy), `enabled: true`,
   `sync_on_start: false`, `intercept_responses: true`.
2. Start the isolated host; confirm `pluginhost: plugin loaded/registered`,
   both capabilities, `GET /v0/management/model-transparency/preview` matches
   expectations, `POST .../sync` writes with backup/history, a plain client
   `GET /v1/models` shows `reasoning_efforts`, and a `User-Agent: ...grok-shell...`
   request passes through unchanged. Record these results and the active
   writer/interceptor identities. If injection fails on this listener config
   (e.g. wildcard bind), record that and rehearse the fallback instead: capture
   a predecessor-only baseline first (same wildcard listener with
   `model-efforts` enabled and Model Transparency disabled/absent), then set
   `intercept_responses: false` on `model-transparency` alongside
   `model-efforts`. Path B proof must record: the exact installed candidate DLL
   sha256, host identity and process start time, listener configuration,
   loaded/registered plugin identities, `GET .../config`
   (`capabilities.response_interceptor: false`), pre-sync metadata count plus
   existing backup filenames/count and history file/entry count, then the
   specific NEW backup filename + sha256 and the history file path with the
   NEW entry's `written_at`, `changed_fields`, `providers`/changes correlated
   with that same exact-candidate sync, and plain/grok-shell responses
   compared to the predecessor baseline; if this
   Path B rehearsal was not run, mark Path B unverified in the record rather
   than presenting it as proven.
3. Rehearse rollback on the isolated host as ONE offline sequence and record
   each artifact: (a) BEFORE any sync, record the pre-sync metadata count,
   sha256 of the current config and active plugin identities; (a2) immediately
   AFTER sync record the generated backup path and sha256; (b) stop and drain
   all writers (disable sync plugins/intervals, stop the host); (c) disable `model-transparency`, restore the intended metadata from
   `<config>.bak-modeltransparency-<ts>` while writers are stopped, and
   compare the restored config's sha256 to the recorded backup; (d) apply the
   rollback plugin settings (re-enable `model-meta-sync` and `model-efforts`)
   in VERIFICATION-ONLY mode: disable predecessor startup sync and interval
   sync, prohibit manual and triggered sync until restored metadata is
   verified, record those settings and confirm no sync ran; (e) inspect the
   Model Transparency sidecar while writers are stopped: either delete it for
   a host-YAML-authoritative rollback, or leave it untouched and record its
   contents noting predecessors ignore it and a later re-enable would reapply
   it; (f) restart with the predecessor plugins in that verification-only
   mode and verify from host logs the active plugin identities plus restored
   metadata count AND content match the pre-sync record/backup digest,
   recorded separately from the next step; then if the sidecar was left in
   place, re-enable Model Transparency and verify the effective settings show
   the recorded sidecar overrides; resume normal predecessor scheduling only
   as a separate post-verification step. Clean up the isolated host/DLL copy.

Live cutover (one coordinated edit + restart; choose the path matching the
rehearsal that succeeded):
4. Before changing anything record active plugin identities, the pre-sync
   metadata count and content digest, and identify explicitly the host plugin
   settings file versus the synced YAML file when they are separate
   (`config_path`).
5. Path A (isolated injection proven): in a single edit disable
   `model-meta-sync` AND `model-efforts`, enable `model-transparency` with the
   mirrored settings, `sync_on_start: false`, `intercept_responses: true`.
   Path B (fails on wildcard/non-loopback/listener mismatch): in a single edit
   disable `model-meta-sync` only, keep `model-efforts` ENABLED as the sole
   interceptor, enable `model-transparency` with `intercept_responses: false`,
   `sync_on_start: false`. Never enable two config writers or two response
   interceptors.
6. Restart (or reload), verify the active plugin list shows exactly the
   intended writer and interceptor identities, then `GET .../preview` and one
   `POST .../sync`; set `sync_on_start: true` and restart when satisfied;
   verify a plain `/v1/models` request carries `reasoning_efforts` (Path A) or
   is unchanged and still served by `model-efforts` (Path B); record active
   plugin identities plus `GET .../config` capabilities alongside baseline vs
   candidate plain/grok-shell responses.
7. Rollback (restores exclusivity) as ONE offline sequence and record the
   same artifacts as rehearsal: BEFORE rollback record the current metadata
   count, current config sha256 and generated backup path + sha256 after the
   sync that created it; stop and drain ALL writers first
   (disable sync plugins and any interval, wait for in-flight syncs to drain;
   stop the host if needed); disable `model-transparency`; while writers are
   stopped restore the intended metadata from
   `<config>.bak-modeltransparency-<ts>` (or restore the whole backup and then
   re-apply the rollback plugin settings so the restored file has the right
   plugins). FIRST compare the restored synced YAML file sha256 to the backup
   and verify its metadata count/content digest while writers are stopped;
   THEN apply rollback plugin settings (re-enable `model-meta-sync` and
   `model-efforts`) in verification-only mode: keep predecessor startup sync
   and interval sync disabled and prohibit manual sync/triggered sync until
   verification is complete, recording those settings — if plugin settings
   live inside the restored file, record that this edit changes the full-file
   sha256 while metadata content must not change, and if host settings are a
   separate file, record both files separately; decide
   and record sidecar disposition (delete for host-YAML-authoritative rollback,
   or leave untouched and record contents/effect on later re-enable); only
   THEN restart in that verification-only mode (predecessor startup sync and
   intervals disabled, no manual sync) and verify from host logs active
   writer/interceptor identities plus restart-time restored metadata
   count/content digest (matching the pre-sync baseline), recording those
   interval/startup settings and digest; resume normal predecessor scheduling
   only as a separate post-verification step, and record any later re-enable
   check of sidecar-applied effective settings separately.

## Example run

With a provider at `http://127.0.0.1:20799` serving `/v1/models`, a sync
report looks like this (abbreviated — the real report also lists
`auto/model-b` and a bare-name warning):

    POST /v0/management/model-transparency/sync
    {"ok":true,"written":true,"changed_fields":4,
     "providers":[{"name":"DemoGateway","upstream_models":2,"configured_models":2,
       "matched":2,"changed_models":2,"changes":[
         {"name":"auto/model-a","fields":[
           {"field":"display-name","before":"","after":"Aurora Alpha"},
           {"field":"alias","before":"","after":"auto/model-a"}]}]}],
     "backup":".../config.yaml.bak-modeltransparency-20261214-190448.955106"}

and the config models become:

    - alias: auto/model-a
      display-name: Aurora Alpha
      name: auto/model-a
