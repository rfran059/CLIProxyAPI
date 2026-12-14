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
#   scripts/build-install-pool-usage.sh            # build + install + restart core + verify log
#   scripts/build-install-pool-usage.sh --no-install   # build + smoke only
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
cd "$repo"

ver="$(sed -n 's/^const pluginVersion = "\(.*\)"$/\1/p' cmd/pool-usage-plugin/plugin.go)"
[ -n "$ver" ] || { echo "ERROR: could not read pluginVersion from plugin.go" >&2; exit 1; }
dll_name="pooled-usage-v${ver}.dll"
echo "== pluginVersion: $ver  ->  $dll_name"

export PATH="/c/msys64/mingw64/bin:$PATH"
export CC="C:/msys64/mingw64/bin/x86_64-w64-mingw32-gcc.exe"
go_bin='C:/Users/rbf70/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.10.windows-amd64/bin/go.exe'
[ -x "$go_bin" ] || { echo "ERROR: go toolchain not at $go_bin" >&2; exit 1; }
[ -x "/c/msys64/mingw64/bin/x86_64-w64-mingw32-gcc.exe" ] || { echo "ERROR: MSYS2 gcc not found" >&2; exit 1; }

echo "== fmt + vet + test"
GOTOOLCHAIN=local CGO_ENABLED=1 "$go_bin" fmt ./cmd/pool-usage-plugin >/dev/null
GOTOOLCHAIN=local CGO_ENABLED=1 "$go_bin" vet ./cmd/pool-usage-plugin
GOTOOLCHAIN=local CGO_ENABLED=1 "$go_bin" test ./cmd/pool-usage-plugin -count=1 | tail -1

out_dir="C:/Users/rbf70/AppData/Local/hermes/cache/scratch/pool-build-out"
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
echo "built sha256: $want_hash"

if [ "${1:-}" = "--no-install" ]; then
  echo "== --no-install: stopping after build"
  exit 0
fi

dest_dir="/c/Users/rbf70/Downloads/EasyCLIProxyAPI-v0.3.139-Windows-amd64/cpa-core/plugins/windows/amd64"
log="/c/Users/rbf70/Downloads/EasyCLIProxyAPI-v0.3.139-Windows-amd64/oauth/logs/core-start-output.log"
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

echo "== restart core (kill the :8888 listener owner only; GUI respawns)"
pid="$(netstat -ano | grep ':8888' | grep LISTENING | head -1 | awk '{print $NF}')"
[ -n "$pid" ] || { echo "ERROR: no :8888 listener found" >&2; exit 1; }
echo "killing core PID $pid"
taskkill //PID "$pid" //F >/dev/null 2>&1 || true

echo "== wait for load + verify (loaded and registered versions must both equal $ver)"
line=""
for _ in 1 2 3 4 5 6 7 8 9 10 11 12; do
  sleep 2
  loaded="$(grep -a "pluginhost: plugin loaded plugin_id=pooled-usage" "$log" | tail -1 || true)"
  registered="$(grep -a "pluginhost: plugin registered plugin_id=pooled-usage" "$log" | tail -1 || true)"
  case "$loaded" in *"version=$ver "*) load_ok=1;; *) load_ok=0;; esac
  case "$registered" in *"version=$ver "*) reg_ok=1;; *) reg_ok=0;; esac
  if [ "$load_ok" = 1 ] && [ "$reg_ok" = 1 ]; then line=ok; break; fi
  # respawn can lag a few seconds; also new core must hold :8888
  netstat -ano 2>/dev/null | grep ':8888' | grep -q LISTENING || true
done
[ -n "$line" ] || { echo "ERROR: pooled-usage v$ver not confirmed loaded+registered; check $log" >&2; exit 1; }
echo "VERIFIED: $loaded"
echo "VERIFIED: $registered"
echo "== done: $dll_name installed and live at version $ver"
