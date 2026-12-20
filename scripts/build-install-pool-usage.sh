#!/usr/bin/env bash
# Build, smoke-test and install the pooled-usage plugin DLL.
#
# Version single source of truth: const pluginVersion in
# cmd/pool-usage-plugin/plugin.go. The output/install filename is
# derived from it (pooled-usage-v<pluginVersion>.dll) — NEVER pass a
# hand-typed version here. The CPA pluginhost derives load priority
# and the "plugin loaded" version from the filename and silently
# discards files whose name version != dispatch Version, so filename
# and registration must always agree. To bump: edit pluginVersion in
# plugin.go only, then run this script.
#
# Usage:
#   scripts/build-install-pool-usage.sh              # build + install + restart live core + verify log
#   scripts/build-install-pool-usage.sh --no-install # build + smoke only
#   scripts/build-install-pool-usage.sh --stage <easycli-root>
#       # build + install-copy into an authorized isolated EasyCLI root
#       # (<root>/cpa-core/cli-proxy-api.exe must exist; refuses the live root,
#       # live aliases and live plugin destination overlap/reparse chains, and
#       # symlinks/junctions/reparse points in the stage path or an existing
#       # ancestor; configured live mapping and plugin destination are held with
#       # no-delete directory handles from before the first destination
#       # mutation through commit; the DLL is published through a validated
#       # destination directory handle using a non-DLL temp file, a read-back
#       # sha256 check, and a no-replace rename; cleanup deletes by file handle;
#       # no live core is killed or restarted). Used for isolated pre-release
#       # proof.
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo"

mode="${1:-}"
stage_root="${2:-}"
# Validate the command shape before building or touching either installation.
case "$mode" in
  "")
    [ "$#" -eq 0 ] || { echo "ERROR: unexpected extra arguments" >&2; exit 1; }
    ;;
  --no-install)
    [ "$#" -eq 1 ] || { echo "ERROR: --no-install takes no arguments" >&2; exit 1; }
    ;;
  --stage)
    [ "$#" -eq 2 ] && [ -n "$stage_root" ] || {
      echo "ERROR: --stage requires exactly one isolated EasyCLI root path" >&2
      exit 1
    }
    ;;
  *)
    echo "ERROR: unknown argument '$mode'. Usage: scripts/build-install-pool-usage.sh [--no-install | --stage <easycli-root>]" >&2
    exit 1
    ;;
esac

ver="$(sed -n 's/^const pluginVersion = "\(.*\)"$/\1/p' cmd/pool-usage-plugin/plugin.go)"
[ -n "$ver" ] || { echo "ERROR: could not read pluginVersion from plugin.go" >&2; exit 1; }
dll_name="pooled-usage-v${ver}.dll"
echo "== pluginVersion: $ver  ->  $dll_name"

live_root_default="${EASYCLI_LIVE_ROOT:-}"
if [ -n "$live_root_default" ] && command -v cygpath >/dev/null 2>&1; then
  live_root_default="$(cygpath -m "$live_root_default" 2>/dev/null || echo "$live_root_default")"
fi
if [ "$mode" != "--no-install" ]; then
  [ -n "$live_root_default" ] || { echo "ERROR: set EASYCLI_LIVE_ROOT to the installed EasyCLIProxyAPI root" >&2; exit 1; }
  [ -f "$live_root_default/cpa-core/cli-proxy-api.exe" ] || { echo "ERROR: EASYCLI_LIVE_ROOT does not look like an EasyCLIProxyAPI root: $live_root_default" >&2; exit 1; }
fi
resolved_stage=""
live_resolved=""
stage_guard="$repo/scripts/check-stage-target.py"
stage_guard_win="$(cygpath -m "$stage_guard" 2>/dev/null || echo "$stage_guard")"
if [ "$mode" = "--stage" ] && [ -z "$live_root_default" ]; then
  echo "ERROR: set EASYCLI_LIVE_ROOT to the installed EasyCLIProxyAPI root for staging isolation checks" >&2
  exit 1
fi
stage_dest_guard() {
  # Always pass the ORIGINAL configured live path (an alias may be resolved
  # differently later); the helper retains configured + strictly resolved
  # candidates and re-verifies mapping stability through publication.
  python3 "$stage_guard_win" check "$stage_root" "$live_root_default" >/dev/null || {
    echo "ERROR: staging destination isolation check failed; refusing to write into $stage_root" >&2
    exit 1
  }
}
if [ "$mode" = "--stage" ]; then
  [ -n "$stage_root" ] || { echo "ERROR: --stage needs an isolated EasyCLI root path" >&2; exit 1; }
  [ -d "$stage_root" ] || { echo "ERROR: --stage root is not a directory: $stage_root" >&2; exit 1; }
  command -v python3 >/dev/null 2>&1 || { echo "ERROR: python3 is required for the staging destination guard" >&2; exit 1; }
  [ -f "$stage_guard" ] || { echo "ERROR: missing staging destination guard script: $stage_guard" >&2; exit 1; }
  live_resolved="$(cd "$live_root_default" 2>/dev/null && pwd -P || echo "$live_root_default")"
  # Inspect the original stage path and its existing ancestors (reparse
  # points, junction/symlink aliases) BEFORE canonicalizing it; fail closed
  # if isolation cannot be established.
  stage_dest_guard
  resolved_stage="$(cd "$stage_root" && pwd -P)"
  # Refuse the configured live EasyCLI root and any alias/descendant of it
  # (canonical paths, case-insensitive on Windows) before building anything.
  case "${resolved_stage,,}" in
    "${live_resolved,,}"|"${live_resolved,,}"/*)
      echo "ERROR: refusing to stage into the configured live EasyCLI root: $resolved_stage" >&2
      exit 1
      ;;
  esac
  [ -f "$resolved_stage/cpa-core/cli-proxy-api.exe" ] || { echo "ERROR: isolated root missing cpa-core/cli-proxy-api.exe: $resolved_stage" >&2; exit 1; }
  stage_dest_guard
fi

mingw_bin="${MINGW_BIN:-/c/msys64/mingw64/bin}"
if command -v cygpath >/dev/null 2>&1; then
  case "$mingw_bin" in [A-Za-z]:*) mingw_bin="$(cygpath -u "$mingw_bin" 2>/dev/null || echo "$mingw_bin")" ;; esac
fi
export PATH="$mingw_bin:$PATH"
export CC="${CC:-$mingw_bin/x86_64-w64-mingw32-gcc.exe}"
go_bin="${GO_BIN:-}"
if [ -z "$go_bin" ]; then
  if command -v go >/dev/null 2>&1; then
    go_bin="$(command -v go)"
  else
    go_bin="$(ls "$HOME"/go/pkg/mod/golang.org/toolchain@*/bin/go.exe 2>/dev/null | sort -V | tail -1 || true)"
  fi
fi
[ -n "$go_bin" ] && [ -x "$go_bin" ] || { echo "ERROR: go not found; set GO_BIN or install Go" >&2; exit 1; }
if command -v cygpath >/dev/null 2>&1; then
  case "$CC" in
    [A-Za-z]:*) CC="$(cygpath -u "$CC" 2>/dev/null || echo "$CC")" ;;
  esac
fi
case "$CC" in
  */*)
    [ -x "$CC" ] || { echo "ERROR: C compiler path is not executable: $CC" >&2; exit 1; }
    ;;
  *)
    resolved_cc="$(command -v "$CC" 2>/dev/null || true)"
    [ -n "$resolved_cc" ] || { echo "ERROR: C compiler not found on PATH: $CC; set CC/MINGW_BIN" >&2; exit 1; }
    CC="$resolved_cc"
    ;;
esac
case "$CC" in
  /*) : ;;
  *) CC="$PWD/$CC" ;;
esac
if command -v cygpath >/dev/null 2>&1; then
  CC="$(cygpath -m "$CC" 2>/dev/null || echo "$CC")"
fi
case "$CC" in
  *[[:space:]]*) export CC="\"$CC\"" ;;
  *) export CC ;;
esac

echo "== fmt + vet + test"
GOTOOLCHAIN=local CGO_ENABLED=1 "$go_bin" fmt ./cmd/pool-usage-plugin >/dev/null
GOTOOLCHAIN=local CGO_ENABLED=1 "$go_bin" vet ./cmd/pool-usage-plugin
GOTOOLCHAIN=local CGO_ENABLED=1 "$go_bin" test ./cmd/pool-usage-plugin -count=1 | tail -1

out_dir="$(mktemp -d "${TMPDIR:-/tmp}/pool-build.XXXXXX")/pool-build-out"
if command -v cygpath >/dev/null 2>&1; then
  out_dir="$(cygpath -m "$out_dir" 2>/dev/null || echo "$out_dir")"
fi
mkdir -p "$out_dir"
out="$out_dir/$dll_name"
echo "== build $dll_name"
GOTOOLCHAIN=local GOOS=windows GOARCH=amd64 CGO_ENABLED=1 "$go_bin" build -trimpath -buildmode=c-shared -o "$out" ./cmd/pool-usage-plugin

echo "== export smoke (objdump)"
exports="$(objdump -p "$out" | grep -oE 'cliproxy_plugin_init|cliproxyPluginCall|cliproxyPluginFree|cliproxyPluginShutdown' | sort -u)"
for sym in cliproxy_plugin_init cliproxyPluginCall cliproxyPluginFree cliproxyPluginShutdown; do
  echo "$exports" | grep -qx "$sym" || { echo "ERROR: missing export $sym" >&2; exit 1; }
done
echo "exports OK: $exports"
want_hash="$(sha256sum "$out" | cut -d' ' -f1)"
[ -n "$want_hash" ] || { echo "ERROR: built sha256 is empty" >&2; exit 1; }
echo "built sha256: $want_hash"

if [ "${1:-}" = "--no-install" ]; then
  echo "== --no-install: stopping after build"
  exit 0
fi

if [ "$mode" = "--stage" ]; then
  echo "== stage install copy into isolated root (no live restart)"
  python3 "$stage_guard_win" stage "$stage_root" "$live_root_default" "$out" "$dll_name" "$want_hash" || {
    echo "ERROR: staging failed; see diagnostics above for artifact state" >&2
    exit 1
  }
  echo "== staged (isolated pre-release): no live restart"
  exit 0
fi

if [ -n "$mode" ]; then
  echo "ERROR: unrecognized mode '$mode'; refusing to touch the live installation" >&2
  exit 1
fi

if [ -z "$mode" ] && [ -z "$live_root_default" ]; then
  echo "ERROR: set EASYCLI_LIVE_ROOT to the installed EasyCLIProxyAPI root" >&2
  exit 1
fi
dest_dir="$live_root_default/cpa-core/plugins/windows/amd64"
log="$live_root_default/oauth/logs/core-start-output.log"
mkdir -p "$dest_dir"

echo "== install copy (never overwrite the loaded filename)"
if [ -f "$dest_dir/$dll_name" ]; then
  echo "ERROR: $dll_name already installed (same version). Bump pluginVersion in plugin.go first, or restart the core before reinstalling." >&2
  exit 1
fi
cp "$out" "$dest_dir/$dll_name"
got_hash="$(sha256sum "$dest_dir/$dll_name" | cut -d' ' -f1)"
[ "$got_hash" = "$want_hash" ] || { echo "ERROR: installed hash mismatch ($got_hash != $want_hash)" >&2; exit 1; }
echo "installed sha256 match OK"

port="${EASYCLI_PORT:-8888}"
live_win="$(cygpath -w "$live_root_default" 2>/dev/null || echo "$live_root_default")"
restart_helper="$repo/scripts/restart-core.py"
restart_helper_win="$(cygpath -m "$restart_helper" 2>/dev/null || echo "$restart_helper")"
[ -f "$restart_helper" ] || { echo "ERROR: missing restart helper: $restart_helper" >&2; exit 1; }
echo "== restart core (verified :$port listener handle; GUI respawns)"
python3 "$restart_helper_win" "$live_win" "$port" "$ver" || {
  echo "ERROR: restart verification failed; see diagnostics above" >&2
  exit 1
}
echo "== done: $dll_name installed and live at version $ver"
