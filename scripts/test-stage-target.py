#!/usr/bin/env python3
"""Regression tests for scripts/check-stage-target.py (isolated staging).

Covers: original-root and ancestor alias (junction) rejection, inspection-error
fail-closed behavior, ancestor swap between inspection and root binding,
simple handle-bound staging, no overwrite of an existing DLL, a late-arriving
directory at the DLL name, relocation attempts before file creation and before
rename while directory handles are held, cooperative interruption before and
after rename, post-rename cleanup-failure reporting, cleanup-failure reporting,
and wrong source-hash rejection. Uses disposable directories only.
"""
import builtins
import contextlib
import hashlib
import importlib.util
import io
import os
import signal
import subprocess
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
HELPER = os.path.join(HERE, "check-stage-target.py")
spec = importlib.util.spec_from_file_location("stage_helper", HELPER)
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)

base = tempfile.mkdtemp(prefix="stage-target-test-")
print("BASE", base)
src = os.path.join(base, "source.dll")
payload = b"MZfake-dll-payload-" + os.urandom(1024)
with open(src, "wb") as f:
    f.write(payload)
want = hashlib.sha256(payload).hexdigest()
live = os.path.join(base, "live-root")
os.makedirs(os.path.join(live, "cpa-core", "plugins", "windows", "amd64"),
            exist_ok=True)


def new_root(name):
    root = os.path.join(base, name)
    os.makedirs(os.path.join(root, "cpa-core"), exist_ok=True)
    with open(os.path.join(root, "cpa-core", "cli-proxy-api.exe"), "wb") as f:
        f.write(b"exe")
    return root


def junction(link, target):
    subprocess.run(["cmd.exe", "/c", "mklink", "/J", link, target],
                   check=True, capture_output=True)


def expect_fail(fn, label, needle, exc_type=SystemExit):
    err = io.StringIO()
    try:
        with contextlib.redirect_stderr(err):
            fn()
    except exc_type as exc:
        msg = err.getvalue()
        code = getattr(exc, "code", None)
        tail = msg.strip().splitlines()[-1] if msg.strip() else ""
        print(label, "exit", code if code is not None else type(exc).__name__,
              "OK", tail[:160])
        if exc_type is SystemExit:
            assert code == 1
        assert needle in msg, (label, needle, msg)
        return msg
    raise AssertionError(label + " should have failed")


# 1. simple handle-bound stage
r1 = new_root("r1")
m.stage_install(r1, live, src, "pooled-usage-v0.2.35.dll", want)
dest = os.path.join(r1, "cpa-core", "plugins", "windows", "amd64",
                    "pooled-usage-v0.2.35.dll")
assert open(dest, "rb").read() == payload
print("SIMPLE_STAGE_OK")

# 2. wrong source hash fails before writing
r_bad = new_root("rbadsrc")
expect_fail(lambda: m.stage_install(r_bad, live, src, "pooled-usage-v0.2.35.dll",
                                    "0" * 64), "wrong source hash", "sha256")
assert not os.path.exists(os.path.join(r_bad, "cpa-core", "plugins"))

# 3. pre-existing DLL is not overwritten; no temp left behind
r2 = new_root("r2")
d2 = os.path.join(r2, "cpa-core", "plugins", "windows", "amd64")
os.makedirs(d2, exist_ok=True)
existing = os.path.join(d2, "pooled-usage-v0.2.35.dll")
with open(existing, "wb") as f:
    f.write(b"OLD-DLL")
expect_fail(lambda: m.stage_install(r2, live, src, "pooled-usage-v0.2.35.dll", want),
            "existing DLL", "publish")
assert open(existing, "rb").read() == b"OLD-DLL"
assert os.listdir(d2) == ["pooled-usage-v0.2.35.dll"]
print("NO_OVERWRITE_OK")

# 4. late-arriving directory at the DLL name; temp removed by handle
r3 = new_root("r3")
d3 = os.path.join(r3, "cpa-core", "plugins", "windows", "amd64")
os.makedirs(d3, exist_ok=True)
with open(os.path.join(d3, "keep.txt"), "wb") as f:
    f.write(b"keep")


def mkdir_late(root, dest_dir, temp_name, dll_name):
    os.makedirs(os.path.join(dest_dir, dll_name), exist_ok=True)


expect_fail(lambda: m.stage_install(r3, live, src, "pooled-usage-v0.2.35.dll", want,
                                    hooks={"before_rename": mkdir_late}),
            "late directory", "publish")
assert sorted(os.listdir(d3)) == ["keep.txt", "pooled-usage-v0.2.35.dll"]
assert os.listdir(os.path.join(d3, "pooled-usage-v0.2.35.dll")) == []
print("LATE_DIR_OK")

# 5. destination component swapped (rename + junction) after root handle is
# bound but before traversal: rejected, alternate tree and moved original
# untouched.
r4 = new_root("r4")
alt = os.path.join(base, "alt-plugins")
os.makedirs(os.path.join(alt, "windows", "amd64"), exist_ok=True)
marker = os.path.join(alt, "windows", "amd64", "marker.txt")
with open(marker, "wb") as f:
    f.write(b"ALT-MARKER")
cpa = os.path.join(r4, "cpa-core")
cpa_moved = os.path.join(r4, "cpa-core-moved")


def swap_after_root(root, dest_dir):
    os.rename(cpa, cpa_moved)
    junction(cpa, alt)


expect_fail(lambda: m.stage_install(r4, live, src, "pooled-usage-v0.2.35.dll", want,
                                    hooks={"after_root_handle": swap_after_root}),
            "swap between binding and traversal", "reparse")
assert open(marker, "rb").read() == b"ALT-MARKER"
assert "pooled-usage-v0.2.35.dll" not in os.listdir(os.path.join(alt, "windows", "amd64"))
assert os.listdir(cpa_moved) == ["cli-proxy-api.exe"]
print("SWAP_BOUND_HANDLE_OK")

# 5b. cpa-core must exist (never created in stage mode) and cli-proxy-api.exe
# must be revalidated relative to the bound cpa-core handle before any plugin
# directory is created, even after wrapper preflight.
r_nocore = os.path.join(base, "no-core")
os.makedirs(r_nocore)
expect_fail(lambda: m.stage_install(r_nocore, live, src, "pooled-usage-v0.2.35.dll", want),
            "missing cpa-core", "missing cpa-core")
assert not os.path.exists(os.path.join(r_nocore, "cpa-core"))
r_exe = new_root("exe-removed")


def remove_core_exe(root_pre, dest_pre):
    os.remove(os.path.join(root_pre, "cpa-core", "cli-proxy-api.exe"))


expect_fail(lambda: m.stage_install(r_exe, live, src, "pooled-usage-v0.2.35.dll", want,
                                    hooks={"after_preflight": remove_core_exe}),
            "core exe removed after preflight", "cli-proxy-api.exe")
assert not os.path.exists(os.path.join(r_exe, "cpa-core", "plugins"))
# The cpa-core handle must already be registered and released on this failure:
# the same process can rename the directory immediately afterwards.
cpa_exe_dir = os.path.join(r_exe, "cpa-core")
os.rename(cpa_exe_dir, cpa_exe_dir + "-closed")
assert os.path.isdir(cpa_exe_dir + "-closed")
r_repl = new_root("cpa-core-replaced")
cpa_rep = os.path.join(r_repl, "cpa-core")
cpa_rep_old = os.path.join(r_repl, "cpa-core-old")


def replace_core_dir(root_pre, dest_pre):
    os.rename(cpa_rep, cpa_rep_old)
    os.makedirs(cpa_rep)


expect_fail(lambda: m.stage_install(r_repl, live, src, "pooled-usage-v0.2.35.dll", want,
                                    hooks={"after_preflight": replace_core_dir}),
            "core dir replaced after preflight", "cli-proxy-api.exe")
assert not os.path.exists(os.path.join(cpa_rep, "plugins"))
assert os.path.isfile(os.path.join(cpa_rep_old, "cli-proxy-api.exe"))
# Replaced cpa-core dir handle also released on failure.
os.rename(cpa_rep, cpa_rep + "-closed")
assert os.path.isdir(cpa_rep + "-closed")
print("CORE_EXE_REVALIDATION_OK")

# 6. an ancestor swapped between pathname inspection and binding the original
# root through the volume-anchored handle chain: rejected, alternate untouched.
r_anc = os.path.join(base, "chain-parent", "isolated")
os.makedirs(os.path.join(r_anc, "cpa-core"), exist_ok=True)
with open(os.path.join(r_anc, "cpa-core", "cli-proxy-api.exe"), "wb") as f:
    f.write(b"exe")
alt_anc = os.path.join(base, "alt-anc")
os.makedirs(os.path.join(alt_anc, "isolated", "cpa-core"), exist_ok=True)
anc_marker = os.path.join(alt_anc, "isolated", "marker.txt")
with open(anc_marker, "wb") as f:
    f.write(b"ANC-ALT")
chain_parent = os.path.join(base, "chain-parent")
chain_moved = os.path.join(base, "chain-parent-moved")


def swap_ancestor_before_bind(root_pre, dest_pre):
    os.rename(chain_parent, chain_moved)
    junction(chain_parent, alt_anc)


expect_fail(lambda: m.stage_install(r_anc, live, src, "pooled-usage-v0.2.35.dll",
                                    want, hooks={"after_preflight": swap_ancestor_before_bind}),
            "ancestor swapped before root binding", "reparse")
assert open(anc_marker, "rb").read() == b"ANC-ALT"
assert not os.path.exists(os.path.join(alt_anc, "isolated", "cpa-core", "plugins"))
print("ANCESTOR_SWAP_BEFORE_BIND_OK")

# 7. relocation attempts at pre-create and pre-rename boundaries are blocked
# by the held no-delete-share directory handles; writes/publish stay in the
# authorized tree and never reach a relocation target.
for phase in ("before_file_create", "before_rename"):
    rr = new_root("reloc-" + phase)
    record = {"blocked": False, "err": 0}

    def make_hook(phase=phase, record=record):
        def hook(root, dest_dir, *rest):
            target = dest_dir + "-relocated"
            try:
                os.rename(dest_dir, target)
                record["blocked"] = False
            except OSError as exc:
                record["blocked"] = True
                record["err"] = (exc.winerror or exc.errno or 0)
        return hook

    m.stage_install(rr, live, src, "pooled-usage-v0.2.35.dll", want,
                    hooks={phase: make_hook()})
    ddest = os.path.join(rr, "cpa-core", "plugins", "windows", "amd64",
                         "pooled-usage-v0.2.35.dll")
    assert record["blocked"], (phase, "relocation was not blocked")
    assert os.path.isfile(ddest) and open(ddest, "rb").read() == payload
    assert not os.path.exists(ddest + "-relocated")
    assert os.listdir(os.path.join(rr, "cpa-core", "plugins", "windows")) == ["amd64"]
    print("RELOCATION_BLOCKED_" + phase.upper() + "_OK", record)

# 8. cooperative interruption before rename cleans the temp file
r_int = new_root("interrupt-before")


def raise_interrupt_before(root, dest_dir, temp_name, dll_name):
    raise KeyboardInterrupt()


expect_fail(lambda: m.stage_install(r_int, live, src, "pooled-usage-v0.2.35.dll",
                                    want, hooks={"before_rename": raise_interrupt_before}),
            "KeyboardInterrupt before rename", "", exc_type=KeyboardInterrupt)
dint = os.path.join(r_int, "cpa-core", "plugins", "windows", "amd64")
assert os.listdir(dint) == [], os.listdir(dint)
print("INTERRUPT_BEFORE_RENAME_OK")

# 8b. interruption at native temp-create return boundary (before caller
# assignment): tracker holds the handle, temp is cleaned.
r_tn = new_root("native-temp")


def interrupt_after_temp_native(status, handle, name):
    raise KeyboardInterrupt()


expect_fail(lambda: m.stage_install(r_tn, live, src, "pooled-usage-v0.2.35.dll",
                                    want, hooks={"after_temp_native": interrupt_after_temp_native}),
            "KeyboardInterrupt at native temp boundary", "", exc_type=KeyboardInterrupt)
dtn = os.path.join(r_tn, "cpa-core", "plugins", "windows", "amd64")
assert os.listdir(dtn) == [], os.listdir(dtn)
print("INTERRUPT_AT_TEMP_NATIVE_BOUNDARY_OK")

# 8c. interruption at native rename-return boundary BEFORE publication state:
# cleanup identifies the published DLL from the held handle (basename), not
# the stale temp name, and removes it.
r_rn = new_root("native-rename")


def interrupt_after_rename_native_before_state(status, handle, new_name):
    raise KeyboardInterrupt()


expect_fail(lambda: m.stage_install(r_rn, live, src, "pooled-usage-v0.2.35.dll", want,
                                    hooks={"after_rename_native_before_state":
                                           interrupt_after_rename_native_before_state}),
            "KeyboardInterrupt at native rename boundary", "", exc_type=KeyboardInterrupt)
drn = os.path.join(r_rn, "cpa-core", "plugins", "windows", "amd64")
assert os.listdir(drn) == [], os.listdir(drn)
print("INTERRUPT_AT_RENAME_NATIVE_BOUNDARY_OK")

# 8d. same boundary with failed deletion: diagnostic must name the real
# published DLL (from handle), not the temp name, and state artifact remains.
r_rn2 = new_root("native-rename-cleanup-fail")
orig_delete_rn2 = m._delete_handle
m._delete_handle = lambda handle: (False, "simulated delete failure")
try:
    msg_rn2 = expect_fail(lambda: m.stage_install(r_rn2, live, src, "pooled-usage-v0.2.35.dll", want,
                                                  hooks={"after_rename_native_before_state":
                                                         interrupt_after_rename_native_before_state}),
                          "native rename boundary cleanup failure",
                          "cleanup failed for pooled-usage-v0.2.35.dll",
                          exc_type=KeyboardInterrupt)
finally:
    m._delete_handle = orig_delete_rn2
assert "artifact may remain" in msg_rn2
drn2 = os.path.join(r_rn2, "cpa-core", "plugins", "windows", "amd64")
assert os.listdir(drn2) == ["pooled-usage-v0.2.35.dll"], os.listdir(drn2)
print("RENAME_NATIVE_CLEANUP_REPORTED_OK")

# 9. cooperative interruption after rename deletes the published DLL by handle
r_int2 = new_root("interrupt-after")


def raise_interrupt_after(root, dest_dir, dll_name):
    raise KeyboardInterrupt()


expect_fail(lambda: m.stage_install(r_int2, live, src, "pooled-usage-v0.2.35.dll",
                                    want, hooks={"after_rename": raise_interrupt_after}),
            "KeyboardInterrupt after rename", "", exc_type=KeyboardInterrupt)
dint2 = os.path.join(r_int2, "cpa-core", "plugins", "windows", "amd64")
assert os.listdir(dint2) == [], os.listdir(dint2)
print("INTERRUPT_AFTER_RENAME_OK")

# 10. post-rename cleanup failure is reported and the artifact state is
# accurately named; simulated delete failure leaves the published DLL behind.
r_int3 = new_root("cleanup-after-rename")
orig_delete = m._delete_handle
m._delete_handle = lambda handle: (False, "simulated delete failure")
try:
    msg = expect_fail(lambda: m.stage_install(r_int3, live, src, "pooled-usage-v0.2.35.dll",
                                              want, hooks={"after_rename": raise_interrupt_after}),
                      "post-rename cleanup failure", "cleanup failed for pooled-usage-v0.2.35.dll",
                      exc_type=KeyboardInterrupt)
finally:
    m._delete_handle = orig_delete
assert "artifact may remain" in msg
dint3 = os.path.join(r_int3, "cpa-core", "plugins", "windows", "amd64")
assert os.listdir(dint3) == ["pooled-usage-v0.2.35.dll"], os.listdir(dint3)
print("POST_RENAME_CLEANUP_REPORTED_OK")

# 11. cleanup failure after a temp-only failure is reported; temp remains.
r6 = new_root("r6")
d6 = os.path.join(r6, "cpa-core", "plugins", "windows", "amd64")
os.makedirs(d6, exist_ok=True)
m._delete_handle = lambda handle: (False, "simulated delete failure")
try:
    msg2 = expect_fail(lambda: m.stage_install(r6, live, src, "pooled-usage-v0.2.35.dll", want,
                                               hooks={"before_rename": mkdir_late}),
                       "cleanup failure", "cleanup failed for .pooled-usage-stage-")
finally:
    m._delete_handle = orig_delete
assert "artifact may remain" in msg2
temps = [n for n in os.listdir(d6) if n.endswith(".tmp")]
assert len(temps) == 1, os.listdir(d6)
print("CLEANUP_FAILURE_REPORTED_OK", temps)

# 12. root alias (junction) is rejected before canonicalization
alias_root = os.path.join(base, "root-alias")
junction(alias_root, r1)
p = subprocess.run([sys.executable, HELPER, "check", alias_root, live],
                   capture_output=True, text=True)
assert p.returncode == 1 and "symlink/junction/reparse" in p.stderr
print("ROOT_ALIAS_REJECTED_OK")

# 13. ancestor alias (junction in an existing ancestor) is rejected
real_parent = os.path.join(base, "real-parent")
os.makedirs(os.path.join(real_parent, "isolated"), exist_ok=True)
alias_parent = os.path.join(base, "alias-parent")
junction(alias_parent, real_parent)
p2 = subprocess.run([sys.executable, HELPER, "check",
                     os.path.join(alias_parent, "isolated"), live],
                    capture_output=True, text=True)
assert p2.returncode == 1 and "ancestor" in p2.stderr
print("ANCESTOR_ALIAS_REJECTED_OK")

# 14. inspection error is fail-closed, not treated as absence
orig_lstat = m.os.lstat
m.os.lstat = lambda path: (_ for _ in ()).throw(PermissionError(5, "simulated", path))
err = io.StringIO()
try:
    with contextlib.redirect_stderr(err):
        try:
            m.validate_paths(r1, live)
            raise AssertionError("inspection error must fail")
        except SystemExit as exc:
            assert exc.code == 1
finally:
    m.os.lstat = orig_lstat
assert "cannot inspect" in err.getvalue()
print("INSPECTION_ERROR_FAIL_CLOSED_OK")

# 15. Windows containment: volume roots and other drives; live root and
# descendants refused without creating destination dirs or artifacts.
assert m.within(r"C:\Users\x", "C:\\") is True
assert m.within(r"D:\Users\x", "C:\\") is False
assert m.within(r"C:\Users2\x", r"C:\Users") is False
live_fix = os.path.join(base, "live-fixture")
live_plugins = os.path.join(live_fix, "cpa-core", "plugins", "windows", "amd64")
os.makedirs(live_plugins, exist_ok=True)
with open(os.path.join(live_plugins, "marker.txt"), "wb") as f:
    f.write(b"LIVE")
expect_fail(lambda: m.stage_install(live_fix, live_fix, src, "pooled-usage-v0.2.35.dll", want),
            "live root refused", "live")
assert os.listdir(live_plugins) == ["marker.txt"]
live_desc = os.path.join(live_fix, "isolated")
os.makedirs(os.path.join(live_desc, "cpa-core"), exist_ok=True)
with open(os.path.join(live_desc, "cpa-core", "cli-proxy-api.exe"), "wb") as f:
    f.write(b"exe")
expect_fail(lambda: m.stage_install(live_desc, live_fix, src, "pooled-usage-v0.2.35.dll", want),
            "live descendant refused", "live")
assert not os.path.exists(os.path.join(live_desc, "cpa-core", "plugins"))
r_vol = new_root("volume-live")
expect_fail(lambda: m.stage_install(r_vol, "C:\\", src, "pooled-usage-v0.2.35.dll", want),
            "volume-root live refused", "live")
assert not os.path.exists(os.path.join(r_vol, "cpa-core", "plugins"))
print("LIVE_ROOT_CONTAINMENT_OK")

# 16. wrapper-level CLI validation: malformed invocations exit nonzero before
# building, copying, or restarting anything.
BASH = r"C:\Program Files\Git\bin\bash.exe"
BUILD = os.path.join(HERE, "build-install-pool-usage.sh")
live_real_plugins = r"C:\Users\rbf70\Downloads\EasyCLIProxyAPI-v0.3.139-Windows-amd64\cpa-core\plugins\windows\amd64"
live_before = sorted(os.listdir(live_real_plugins)) if os.path.isdir(live_real_plugins) else []
bad_args = [
    ["--stage=" + live_fix],
    ["--bogus"],
    ["--stage", live_fix, "extra"],
    ["--no-install", "extra"],
    ["--stage"],
]
for args in bad_args:
    pr = subprocess.run([BASH, BUILD] + args, capture_output=True, text=True,
                        timeout=20, cwd=os.path.dirname(HERE))
    out = pr.stdout + pr.stderr
    assert pr.returncode == 1, (args, pr.returncode, out)
    assert "ERROR:" in pr.stderr, (args, out)
    for forbidden in ("pluginVersion", "fmt + vet", "== build", "install copy",
                      "restart core", "killing core"):
        assert forbidden not in out, (args, forbidden, out)
    assert not os.path.exists(os.path.join(live_fix, "cpa-core", "plugins",
                                           "windows", "amd64",
                                           "pooled-usage-v0.2.35.dll"))
    if os.path.isdir(live_real_plugins):
        assert sorted(os.listdir(live_real_plugins)) == live_before
print("WRAPPER_ARGUMENT_VALIDATION_OK")

# 18. cooperative interruption during rollback cleanup is deferred until
# delete/close and artifact reporting complete; directory handles close in an
# outer finally even when the deferred interrupt is then raised.
def make_sigint_delete(orig, fail=False):
    def delete_fn(handle):
        handler = signal.getsignal(signal.SIGINT)
        if callable(handler):
            handler(signal.SIGINT, None)
        if fail:
            return False, "simulated delete failure"
        return orig(handle)
    return delete_fn


r_rb = new_root("rollback-deferred-sigint")
orig_del = m._delete_handle
m._delete_handle = make_sigint_delete(orig_del, False)
try:
    expect_fail(lambda: m.stage_install(r_rb, live, src, "pooled-usage-v0.2.35.dll", want,
                                        hooks={"before_rename": raise_interrupt_before}),
                "deferred SIGINT during rollback cleanup", "",
                exc_type=KeyboardInterrupt)
finally:
    m._delete_handle = orig_del
drb = os.path.join(r_rb, "cpa-core", "plugins", "windows", "amd64")
assert os.listdir(drb) == [], os.listdir(drb)
moved_rb = drb + "-closed"
os.rename(drb, moved_rb)
assert os.path.isdir(moved_rb)
print("ROLLBACK_INTERRUPT_GUARDED_OK")

r_rb2 = new_root("rollback-interrupt-cleanup-fail")
m._delete_handle = make_sigint_delete(orig_del, True)
try:
    msg_rb = expect_fail(lambda: m.stage_install(r_rb2, live, src, "pooled-usage-v0.2.35.dll", want,
                                                 hooks={"before_rename": raise_interrupt_before}),
                         "interrupted rollback cleanup failure",
                         "cleanup failed for .pooled-usage-stage-",
                         exc_type=KeyboardInterrupt)
finally:
    m._delete_handle = orig_del
assert "artifact may remain" in msg_rb
drb2 = os.path.join(r_rb2, "cpa-core", "plugins", "windows", "amd64")
assert len([n for n in os.listdir(drb2) if n.endswith(".tmp")]) == 1, os.listdir(drb2)
moved_rb2 = drb2 + "-closed"
os.rename(drb2, moved_rb2)
assert os.path.isdir(moved_rb2)
print("ROLLBACK_INTERRUPT_REPORTED_OK")

# 19. live-root inspection, strict resolution, and alias target containment
# fail closed without creating any destination directories or artifacts.
live_bad = os.path.join(base, "live-inspection")
os.makedirs(live_bad)
r_lb = new_root("live-inspection-root")
orig_lstat2 = m.os.lstat


def lstat_live_denied(path):
    if m.norm(path) == m.norm(live_bad):
        raise PermissionError(5, "simulated live denial", path)
    return orig_lstat2(path)


m.os.lstat = lstat_live_denied
try:
    expect_fail(lambda: m.stage_install(r_lb, live_bad, src, "pooled-usage-v0.2.35.dll", want),
                "live inspection failure", "cannot inspect live root")
finally:
    m.os.lstat = orig_lstat2
assert not os.path.exists(os.path.join(r_lb, "cpa-core", "plugins"))

orig_realpath = m.os.path.realpath


def strict_fail_live(path, *args, **kwargs):
    if m.norm(path) == m.norm(live_bad):
        raise OSError(1921, "simulated unresolved live path", path)
    return orig_realpath(path, *args, **kwargs)


m.os.path.realpath = strict_fail_live
try:
    expect_fail(lambda: m.stage_install(r_lb, live_bad, src, "pooled-usage-v0.2.35.dll", want),
                "live strict resolution failure", "cannot resolve live root")
finally:
    m.os.path.realpath = orig_realpath
assert not os.path.exists(os.path.join(r_lb, "cpa-core", "plugins"))

live_real2 = os.path.join(base, "live-real2")
live_real_plugins = os.path.join(live_real2, "cpa-core", "plugins", "windows", "amd64")
os.makedirs(live_real_plugins, exist_ok=True)
with open(os.path.join(live_real_plugins, "marker.txt"), "wb") as f:
    f.write(b"LIVE2")
live_alias2 = os.path.join(base, "live-alias2")
junction(live_alias2, live_real2)
stage_in_live = os.path.join(live_real2, "isolated")
os.makedirs(os.path.join(stage_in_live, "cpa-core"), exist_ok=True)
with open(os.path.join(stage_in_live, "cpa-core", "cli-proxy-api.exe"), "wb") as f:
    f.write(b"exe")
expect_fail(lambda: m.stage_install(stage_in_live, live_alias2, src, "pooled-usage-v0.2.35.dll", want),
            "live alias descendant refused", "live")
assert os.listdir(live_real_plugins) == ["marker.txt"]
assert not os.path.exists(os.path.join(stage_in_live, "cpa-core", "plugins"))
print("LIVE_INSPECTION_FAILCLOSED_OK")

# 20. live mapping changed after validation (alias swapped to a new target
# containing the stage root): helper refuses before plugin dirs/writes.
alias_live3 = os.path.join(base, "live-alias3")
old_live3 = os.path.join(base, "live-old3")
new_live3 = os.path.join(base, "live-new3")
os.makedirs(old_live3)
os.makedirs(os.path.join(new_live3, "staged"), exist_ok=True)
stage_in_new = os.path.join(new_live3, "staged")
os.makedirs(os.path.join(stage_in_new, "cpa-core"), exist_ok=True)
with open(os.path.join(stage_in_new, "cpa-core", "cli-proxy-api.exe"), "wb") as f:
    f.write(b"exe")
junction(alias_live3, old_live3)


def swap_live_alias(root_pre, dest_pre):
    os.rmdir(alias_live3)
    junction(alias_live3, new_live3)


expect_fail(lambda: m.stage_install(stage_in_new, alias_live3, src, "pooled-usage-v0.2.35.dll", want,
                                    hooks={"after_preflight": swap_live_alias}),
            "live alias changed after validation", "live root mapping changed")
assert not os.path.exists(os.path.join(stage_in_new, "cpa-core", "plugins"))
print("LIVE_MAPPING_STABILITY_OK")

# 21. commit boundary: errors after commit retain and report the exact path;
# errors before commit roll back. Handles close even on post-commit failure.
import builtins as _builtins


r_cb = new_root("commit-boundary-interrupt")


def interrupt_at_commit(root, dest_dir, expected_file):
    raise KeyboardInterrupt()


msg_cb = expect_fail(lambda: m.stage_install(r_cb, live, src, "pooled-usage-v0.2.35.dll", want,
                                             hooks={"at_commit_boundary": interrupt_at_commit}),
                     "KeyboardInterrupt at commit boundary",
                     "published DLL retained at", exc_type=KeyboardInterrupt)
dcb = os.path.join(r_cb, "cpa-core", "plugins", "windows", "amd64")
assert "pooled-usage-v0.2.35.dll" in msg_cb
assert os.listdir(dcb) == ["pooled-usage-v0.2.35.dll"]
moved_dcb = dcb + "-closed"
os.rename(dcb, moved_dcb)
assert os.path.isdir(moved_dcb)
print("COMMIT_BOUNDARY_RETAINED_OK")

r_cb2 = new_root("commit-report-failure")
had_print = "print" in m.__dict__
orig_print_attr = m.__dict__.get("print")


def failing_success_print(*args, **kwargs):
    if args and str(args[0]).startswith("staged sha256 match OK"):
        raise OSError("simulated stdout failure")
    return _builtins.print(*args, **kwargs)


m.print = failing_success_print
try:
    msg_cb2 = expect_fail(lambda: m.stage_install(r_cb2, live, src, "pooled-usage-v0.2.35.dll", want),
                          "failure while reporting success",
                          "published DLL retained at", exc_type=OSError)
finally:
    if had_print:
        m.print = orig_print_attr
    else:
        del m.print
dcb2 = os.path.join(r_cb2, "cpa-core", "plugins", "windows", "amd64")
assert "pooled-usage-v0.2.35.dll" in msg_cb2
assert os.listdir(dcb2) == ["pooled-usage-v0.2.35.dll"]
assert open(os.path.join(dcb2, "pooled-usage-v0.2.35.dll"), "rb").read() == payload
moved_dcb2 = dcb2 + "-closed"
os.rename(dcb2, moved_dcb2)
assert os.path.isdir(moved_dcb2)
print("COMMIT_REPORT_FAILURE_RETAINED_OK")

# 22. wrapper-level regression: disposable roots via EASYCLI_LIVE_ROOT, live
# alias swapped to a new tree containing the stage root AFTER wrapper preflight
# (during the build). Stage publisher receives original alias, sees new target
# containing stage root, refuses before destination writes.
repo_root = os.path.dirname(HERE)
w_old_live = os.path.join(base, "wrapper-live-old")
w_new_live = os.path.join(base, "wrapper-live-new")
os.makedirs(w_old_live)
w_stage = os.path.join(w_new_live, "staged-root")
os.makedirs(os.path.join(w_stage, "cpa-core"), exist_ok=True)
with open(os.path.join(w_stage, "cpa-core", "cli-proxy-api.exe"), "wb") as f:
    f.write(b"exe")
w_marker = os.path.join(w_new_live, "marker.txt")
with open(w_marker, "wb") as f:
    f.write(b"NEW-LIVE")
w_alias = os.path.join(base, "wrapper-live-alias")
junction(w_alias, w_old_live)
w_env = os.environ.copy()
w_env["EASYCLI_LIVE_ROOT"] = w_alias
w_proc = subprocess.Popen([BASH, BUILD, "--stage", w_stage], stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, text=True, bufsize=1,
                          cwd=repo_root, env=w_env)
w_out_lines = []
w_swapped = False
for line in w_proc.stdout:
    w_out_lines.append(line)
    if not w_swapped and line.startswith("== build "):
        os.rmdir(w_alias)
        junction(w_alias, w_new_live)
        w_swapped = True
w_err = w_proc.stderr.read()
w_rc = w_proc.wait(timeout=120)
w_out = "".join(w_out_lines) + w_err
assert w_swapped, "wrapper never reached build before swap"
assert w_rc == 1, (w_rc, w_out)
assert ("isolated root equals or resolves into the live EasyCLI root" in w_err
        or "live root mapping changed" in w_err), w_out
assert open(w_marker, "rb").read() == b"NEW-LIVE"
assert not os.path.exists(os.path.join(w_stage, "cpa-core", "plugins"))
assert sorted(os.listdir(os.path.join(w_stage, "cpa-core"))) == ["cli-proxy-api.exe"]
assert not os.path.exists(os.path.join(w_stage, "cpa-core", "plugins", "windows"))
print("WRAPPER_LIVE_ALIAS_SWAP_REFUSED_OK")

# 23. an alias configured live root is rejected (cannot hold reparse mapping
# stable in place); no destination dirs or artifacts are written. Then a
# normal live root is pinned, and a remap attempt at the final publication
# boundary (before rename) is blocked with winerror 32; the DLL lands only in
# the isolated root.
r_la = new_root("live-alias-refused")
real_live_simple = os.path.join(base, "live-simple-real")
os.makedirs(os.path.join(real_live_simple, "cpa-core", "plugins", "windows",
                         "amd64"), exist_ok=True)
alias_live_simple = os.path.join(base, "live-simple-alias")
junction(alias_live_simple, real_live_simple)
expect_fail(lambda: m.stage_install(r_la, alias_live_simple, src,
                                    "pooled-usage-v0.2.35.dll", want),
            "live root alias refused", "reparse")
assert not os.path.exists(os.path.join(r_la, "cpa-core", "plugins"))
print("LIVE_ALIAS_REFUSED_OK")

r_pin = new_root("live-pin-remap")
pin_live = os.path.join(base, "livepin-live")
os.makedirs(os.path.join(pin_live, "cpa-core", "plugins", "windows", "amd64"),
            exist_ok=True)
pin_new = os.path.join(base, "livepin-new")
os.makedirs(pin_new)
pin_marker = os.path.join(pin_new, "marker.txt")
with open(pin_marker, "wb") as f:
    f.write(b"PIN-NEW")
pin_moved = pin_live + "-moved"
pin_rec = {"attempted": False, "blocked": False, "err": 0}


def hook_remap_at_publish(root, dest_dir, temp_name, dll_name):
    pin_rec["attempted"] = True
    try:
        os.rename(pin_live, pin_moved)
        junction(pin_live, pin_new)
        pin_rec["blocked"] = False
    except OSError as exc:
        pin_rec["blocked"] = True
        pin_rec["err"] = (exc.winerror or exc.errno or 0)


m.stage_install(r_pin, pin_live, src, "pooled-usage-v0.2.35.dll", want,
                hooks={"before_rename": hook_remap_at_publish})
assert pin_rec["attempted"] and pin_rec["blocked"], pin_rec
pin_dest = os.path.join(r_pin, "cpa-core", "plugins", "windows", "amd64",
                        "pooled-usage-v0.2.35.dll")
assert open(pin_dest, "rb").read() == payload
assert open(pin_marker, "rb").read() == b"PIN-NEW"
assert os.listdir(pin_new) == ["marker.txt"]
print("LIVE_PIN_BLOCKS_PUBLISH_REMAP_OK", pin_rec)

# 23b. live plugin destination must exist and must not alias/overlap the
# staging destination; refusal happens before any destination mutation.
r_miss = new_root("live-dest-missing")
live_miss = os.path.join(base, "live-missing-dest")
os.makedirs(live_miss)
expect_fail(lambda: m.stage_install(r_miss, live_miss, src,
                                    "pooled-usage-v0.2.35.dll", want),
            "live plugin destination missing", "live plugin destination does not exist")
assert not os.path.exists(os.path.join(r_miss, "cpa-core", "plugins"))

r_over = new_root("live-dest-overlap")
stage_dest_over = os.path.join(r_over, "cpa-core", "plugins", "windows",
                               "amd64")
os.makedirs(stage_dest_over, exist_ok=True)
with open(os.path.join(stage_dest_over, "keep.txt"), "wb") as f:
    f.write(b"KEEP")
live_over = os.path.join(base, "live-overlap")
os.makedirs(os.path.join(live_over, "cpa-core", "plugins", "windows"),
            exist_ok=True)
junction(os.path.join(live_over, "cpa-core", "plugins", "windows", "amd64"),
         stage_dest_over)
expect_fail(lambda: m.stage_install(r_over, live_over, src,
                                    "pooled-usage-v0.2.35.dll", want),
            "live plugin destination aliases stage destination",
            "live plugin destination")
assert os.listdir(stage_dest_over) == ["keep.txt"]
print("LIVE_DEST_OVERLAP_REFUSED_OK")

# 24. commit-state transition interruption (SIGINT delivered after committed is
# set but before the diagnostic block completes) and stdout flush failure both
# retain the DLL and report its exact path; handles close.
r_cs = new_root("commit-state-sigint")


def signal_at_commit_state(root, dest_dir, expected_file):
    handler = signal.getsignal(signal.SIGINT)
    if callable(handler):
        handler(signal.SIGINT, None)


msg_cs = expect_fail(lambda: m.stage_install(r_cs, live, src, "pooled-usage-v0.2.35.dll", want,
                                             hooks={"at_commit_state": signal_at_commit_state}),
                     "SIGINT at commit state transition",
                     "published DLL retained at", exc_type=KeyboardInterrupt)
dcs = os.path.join(r_cs, "cpa-core", "plugins", "windows", "amd64")
assert "pooled-usage-v0.2.35.dll" in msg_cs
assert os.listdir(dcs) == ["pooled-usage-v0.2.35.dll"]
os.rename(dcs, dcs + "-closed")
print("COMMIT_STATE_INTERRUPT_REPORTED_OK")

r_sf = new_root("commit-stdout-flush-fail")


class FailingFlushStdout:
    def write(self, s):
        return len(s)

    def flush(self):
        raise OSError("simulated stdout flush failure")


orig_stdout_obj = m.sys.stdout
m.sys.stdout = FailingFlushStdout()
try:
    msg_sf = expect_fail(lambda: m.stage_install(r_sf, live, src, "pooled-usage-v0.2.35.dll", want),
                         "stdout flush failure at commit",
                         "published DLL retained at", exc_type=OSError)
finally:
    m.sys.stdout = orig_stdout_obj
dsf = os.path.join(r_sf, "cpa-core", "plugins", "windows", "amd64")
assert "pooled-usage-v0.2.35.dll" in msg_sf
assert os.listdir(dsf) == ["pooled-usage-v0.2.35.dll"]
os.rename(dsf, dsf + "-closed")
print("COMMIT_FLUSH_FAILURE_REPORTED_OK")

# 25. interruption during destination-directory verification closes the
# not-yet-transferred no-delete-share directory handle and the cpa-core handle;
# same-process rename succeeds immediately after rejection.
r_dv = new_root("dir-verify-interrupt")


def hook_during_dir_verify(handle, name):
    if name == "plugins":
        raise KeyboardInterrupt()


expect_fail(lambda: m.stage_install(r_dv, live, src, "pooled-usage-v0.2.35.dll", want,
                                    hooks={"during_dir_verify": hook_during_dir_verify}),
            "KeyboardInterrupt during destination directory verification", "",
            exc_type=KeyboardInterrupt)
cpa_dv = os.path.join(r_dv, "cpa-core")
assert not os.path.exists(os.path.join(cpa_dv, "plugins", "windows"))
os.rename(cpa_dv, cpa_dv + "-closed")
assert os.path.isdir(cpa_dv + "-closed")
print("DIR_VERIFY_INTERRUPT_HANDLE_RELEASED_OK")

# 26. teardown interruption after commit: close loop completes inside deferral,
# all handles release, and stderr names the exact retained DLL path.
r_td = new_root("teardown-interrupt")


def hook_during_teardown(handles):
    handler = signal.getsignal(signal.SIGINT)
    if callable(handler):
        handler(signal.SIGINT, None)


msg_td = expect_fail(lambda: m.stage_install(r_td, live, src, "pooled-usage-v0.2.35.dll", want,
                                             hooks={"during_teardown": hook_during_teardown}),
                     "SIGINT during teardown after commit",
                     "published DLL retained at", exc_type=KeyboardInterrupt)
assert "post-commit teardown failure" in msg_td
dtd = os.path.join(r_td, "cpa-core", "plugins", "windows", "amd64")
assert os.listdir(dtd) == ["pooled-usage-v0.2.35.dll"]
os.rename(dtd, dtd + "-closed")
assert os.path.isdir(dtd + "-closed")
print("TEARDOWN_INTERRUPT_RETAINED_OK")

# 27. native-open to registration boundary interruptions: root binding, live
# chain pinning, and executable revalidation. Deferred SIGINT fires at the
# block exit after the handle is registered; finally closes every handle, so
# the affected directories can be renamed immediately in this process.
orig_nt_open = m._nt_open


def make_interrupt_nt_open(target_name):
    state = {"fired": False}

    def wrapper(parent, name, *args, **kwargs):
        status, h, iosb = orig_nt_open(parent, name, *args, **kwargs)
        if name == target_name and not state["fired"]:
            state["fired"] = True
            handler = signal.getsignal(signal.SIGINT)
            if callable(handler):
                handler(signal.SIGINT, None)
        return status, h, iosb
    return wrapper, state


r_rbnd = new_root("root-bind-gap")
w_rbnd, st_rbnd = make_interrupt_nt_open("root-bind-gap")
m._nt_open = w_rbnd
try:
    expect_fail(lambda: m.stage_install(r_rbnd, live, src, "pooled-usage-v0.2.35.dll", want),
                "SIGINT at root binding native open", "", exc_type=KeyboardInterrupt)
finally:
    m._nt_open = orig_nt_open
assert st_rbnd["fired"]
assert not os.path.exists(os.path.join(r_rbnd, "cpa-core", "plugins"))
os.rename(r_rbnd, r_rbnd + "-closed")
assert os.path.isdir(r_rbnd + "-closed")
print("ROOT_BIND_INTERRUPT_HANDLE_RELEASED_OK")

live_gap = os.path.join(base, "live-gap-root")
os.makedirs(os.path.join(live_gap, "cpa-core", "plugins", "windows", "amd64"),
            exist_ok=True)
r_lgap = new_root("live-pin-gap")
w_lgap, st_lgap = make_interrupt_nt_open("live-gap-root")
m._nt_open = w_lgap
try:
    expect_fail(lambda: m.stage_install(r_lgap, live_gap, src, "pooled-usage-v0.2.35.dll", want),
                "SIGINT at live chain pin native open", "", exc_type=KeyboardInterrupt)
finally:
    m._nt_open = orig_nt_open
assert st_lgap["fired"]
assert not os.path.exists(os.path.join(r_lgap, "cpa-core", "plugins"))
os.rename(live_gap, live_gap + "-closed")
assert os.path.isdir(live_gap + "-closed")
print("LIVE_CHAIN_INTERRUPT_HANDLE_RELEASED_OK")

r_egap = new_root("exe-validate-gap")
w_egap, st_egap = make_interrupt_nt_open("cli-proxy-api.exe")
m._nt_open = w_egap
try:
    expect_fail(lambda: m.stage_install(r_egap, live, src, "pooled-usage-v0.2.35.dll", want),
                "SIGINT at executable validation native open", "",
                exc_type=KeyboardInterrupt)
finally:
    m._nt_open = orig_nt_open
assert st_egap["fired"]
assert not os.path.exists(os.path.join(r_egap, "cpa-core", "plugins"))
os.rename(os.path.join(r_egap, "cpa-core"),
          os.path.join(r_egap, "cpa-core-closed"))
assert os.path.isdir(os.path.join(r_egap, "cpa-core-closed"))
print("EXE_VALIDATE_INTERRUPT_HANDLE_RELEASED_OK")

print("ALL_STAGE_TARGET_TESTS_OK")
