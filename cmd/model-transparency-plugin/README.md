# Model Transparency plugin

A CLIProxyAPI (CPA) plugin that fills per-provider model metadata
(`display-name`, `max-context-length`, `input-modalities`,
`output-modalities`, `thinking`) in your CPA config from each provider's own
`/v1/models` endpoint.

It works on the CPA config YAML in place: reads it, matches configured models
against the upstream catalogue, writes the missing metadata, keeps a backup of
the original file, and records a change history you can browse from the
management UI.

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

- Backups are written next to the config as
  `<config>.bak-modeltransparency-<timestamp>` before any in-place write;
  `backup_keep` prunes old ones, `deploy-*` backups are never pruned.
- History is appended to `<config>.model-transparency-history.json`.
- The config is rewritten in place only after the original is backed up and
  re-verified; the write is verified against the live file afterwards.
- Model entries given as a bare `name:` are expanded with `alias` +
  `display-name`; a warning lists them in the run report.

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
