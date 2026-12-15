#!/usr/bin/env bash
set -u
ROOT="$(cd "$(dirname "$0")/../.." && pwd -W 2>/dev/null || pwd)"
cd "$ROOT" || exit 1
# Pinned toolchain defaults (this host); override via environment (GO=..., CC=..., OBJDUMP=...).
GO="${GO:-C:/Users/rbf70/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.10.windows-amd64/bin/go.exe}"
CC="${CC:-C:/msys64/mingw64/bin/x86_64-w64-mingw32-gcc.exe}"
OBJDUMP="${OBJDUMP:-C:/msys64/mingw64/bin/objdump.exe}"
if [ -d /c/msys64/mingw64/bin ]; then export PATH="/c/msys64/mingw64/bin:$PATH"; fi
for tool in "$GO" "$CC" "$OBJDUMP"; do
  if ! command -v "$tool" >/dev/null 2>&1 && [ ! -x "$tool" ]; then
    echo "EXPORT-SMOKE: MISSING TOOL $tool (set GO/CC/OBJDUMP)" >&2
    exit 1
  fi
done
export CC GOTOOLCHAIN="${GOTOOLCHAIN:-local}" CGO_ENABLED="${CGO_ENABLED:-1}" GOOS="${GOOS:-windows}" GOARCH="${GOARCH:-amd64}"
OUTDIR="$(mktemp -d "${TMPDIR:-/tmp}/model-transparency-export-smoke.XXXXXX")" || exit 1
trap 'rm -rf "$OUTDIR"' EXIT
OUT="$OUTDIR/model-transparency-v0.1.0.dll"
"$GO" build -mod=mod -trimpath -buildmode=c-shared -o "$OUT" ./cmd/model-transparency-plugin/ || { echo "EXPORT-SMOKE: BUILD FAILED"; exit 1; }
DUMP="$OUTDIR/export-smoke.txt"
if ! "$OBJDUMP" -p "$OUT" > "$DUMP"; then echo "EXPORT-SMOKE: OBJDUMP FAILED"; exit 1; fi
fail=0
for s in cliproxy_plugin_init ModelTransparencyPluginCall ModelTransparencyPluginFree ModelTransparencyPluginShutdown; do
  if grep -q " $s\$" "$DUMP"; then echo "EXPORT-SMOKE OK $s"; else echo "EXPORT-SMOKE MISSING $s"; fail=1; fi
done
grep -A 8 "Ordinal/Name Pointer" "$DUMP"
if [ "$fail" -eq 0 ]; then echo "EXPORT-SMOKE: PASS all four exports present"; else echo "EXPORT-SMOKE: FAIL"; fi
exit "$fail"
