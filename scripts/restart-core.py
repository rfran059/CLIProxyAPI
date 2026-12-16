#!/usr/bin/env python3
"""Restart the verified EasyCLI core listener and confirm plugin registration.

Ownership is bound to one Windows process instance:
- The local listener endpoint is observed with a bounded, status-checked
  netstat query.
- The selected PID is opened once with QUERY_LIMITED_INFORMATION |
  TERMINATE | SYNCHRONIZE; its executable path and creation time are read
  through that handle. An instance created after endpoint observation began
  is rejected.
- While holding that handle, the process is confirmed alive and is still the
  unique listener on the port before TerminateProcess is called on that same
  handle; exit is confirmed by waiting on the handle (no numeric PID re-query).

Replacement verification is tied to the new process instance and its own HTTP
management API on the observed local port (not a shared log file):
- A distinct replacement listener must be alive, uniquely own the port, and
  run the expected executable before and after the check.
- GET /v8/management/plugins on that port must report the exact plugin id
  registered, enabled, at the expected metadata version, and reporting the
  newly installed DLL filename. Credentials are read from <root>/config.toml
  and never printed.
"""
import ctypes, json, os, re, subprocess, sys, time, tomllib, urllib.error, \
    urllib.request
from ctypes import wintypes

ERROR_INVALID_PARAMETER = 87
PROCESS_TERMINATE = 0x0001
PROCESS_QUERY_LIMITED_INFORMATION = 0x1000
SYNCHRONIZE = 0x00100000
WAIT_OBJECT_0 = 0x00000000
WAIT_TIMEOUT = 0x00000102
WAIT_FAILED = 0xFFFFFFFF

k32 = ctypes.WinDLL("kernel32", use_last_error=True)
k32.OpenProcess.argtypes = [wintypes.DWORD, wintypes.BOOL, wintypes.DWORD]
k32.OpenProcess.restype = wintypes.HANDLE
k32.QueryFullProcessImageNameW.argtypes = [wintypes.HANDLE, wintypes.DWORD,
                                            wintypes.LPWSTR,
                                            ctypes.POINTER(wintypes.DWORD)]
k32.QueryFullProcessImageNameW.restype = wintypes.BOOL
k32.GetProcessTimes.argtypes = [wintypes.HANDLE] + [ctypes.POINTER(wintypes.FILETIME)] * 4
k32.GetProcessTimes.restype = wintypes.BOOL
k32.TerminateProcess.argtypes = [wintypes.HANDLE, wintypes.UINT]
k32.TerminateProcess.restype = wintypes.BOOL
k32.WaitForSingleObject.argtypes = [wintypes.HANDLE, wintypes.DWORD]
k32.WaitForSingleObject.restype = wintypes.DWORD
k32.CloseHandle.argtypes = [wintypes.HANDLE]
k32.CloseHandle.restype = wintypes.BOOL

PLUGIN_ID = "pooled-usage"


class ListenerQueryError(Exception):
    pass


def _invalid_handle_values():
    return (wintypes.HANDLE(-1).value, 0, None, -1)


def _handle_bad(h):
    return h in _invalid_handle_values()


def listener_pids(port):
    """Return sorted unique PIDs listening on local :port. Raises on any
    netstat failure, timeout, or unparseable LISTENING row."""
    try:
        cp = subprocess.run(["netstat", "-ano"], capture_output=True, text=True,
                            errors="replace", timeout=5)
    except (OSError, subprocess.TimeoutExpired) as exc:
        raise ListenerQueryError("netstat invocation failed: %s" % exc)
    if cp.returncode != 0:
        raise ListenerQueryError("netstat exited %d: %s" %
                                 (cp.returncode, cp.stderr.strip()[:160]))
    pids = set()
    for line in cp.stdout.splitlines():
        s = line.strip()
        if not s or "LISTENING" not in s:
            continue
        m = re.match(r"^TCP\s+(\S+):(\d+)\s+(\S+):(\d+)\s+LISTENING\s+(\d+)$",
                     s)
        if not m:
            raise ListenerQueryError("unparseable netstat LISTENING row")
        if int(m.group(2)) == int(port):
            pids.add(int(m.group(5)))
    return sorted(pids)


def _filetime_to_unix(ft):
    return ((ft.dwHighDateTime << 32) | ft.dwLowDateTime) / 1e7 - \
        11644473600.0


def open_verified_process(pid, expected_exe):
    """Return (state, handle, info, creation_unix).
    state: present | absent | error | mismatch."""
    h = k32.OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION | PROCESS_TERMINATE |
                        SYNCHRONIZE, False, int(pid))
    if _handle_bad(h):
        e = ctypes.get_last_error()
        if e == ERROR_INVALID_PARAMETER:
            return "absent", None, "process does not exist", None
        return "error", None, "OpenProcess failed: %s" % ctypes.FormatError(e), None
    buf = ctypes.create_unicode_buffer(32768)
    size = wintypes.DWORD(len(buf))
    ok = k32.QueryFullProcessImageNameW(h, 0, buf, ctypes.byref(size))
    if not ok:
        e = ctypes.get_last_error()
        k32.CloseHandle(h)
        return "error", None, "QueryFullProcessImageNameW failed: %s" % (
            ctypes.FormatError(e)), None
    path = buf.value
    if os.path.normcase(os.path.abspath(path)) != os.path.normcase(
            os.path.abspath(expected_exe)):
        k32.CloseHandle(h)
        return "mismatch", None, path, None
    created = [wintypes.FILETIME(), wintypes.FILETIME(), wintypes.FILETIME(),
               wintypes.FILETIME()]
    if not k32.GetProcessTimes(h, ctypes.byref(created[0]),
                               ctypes.byref(created[1]),
                               ctypes.byref(created[2]),
                               ctypes.byref(created[3])):
        e = ctypes.get_last_error()
        k32.CloseHandle(h)
        return "error", None, "GetProcessTimes failed: %s" % (
            ctypes.FormatError(e)), None
    return "present", h, path, _filetime_to_unix(created[0])


def handle_state(handle):
    """Return ('alive'|'exited'|'error', detail)."""
    wait = k32.WaitForSingleObject(handle, 0)
    if wait == WAIT_TIMEOUT:
        return "alive", None
    if wait == WAIT_OBJECT_0:
        return "exited", "process has exited"
    if wait == WAIT_FAILED:
        return "error", "WaitForSingleObject failed: %s" % ctypes.WinError(
            ctypes.get_last_error())
    return "error", "unexpected wait state %r" % wait


def terminate_verified_handle(handle, pid):
    """Terminate the exact verified process instance. Returns
    (ok, note, exited_at) where exited_at is sampled when the wait signals."""
    st, why = handle_state(handle)
    if st == "exited":
        return False, ("old core PID %d already exited before termination; "
                       "refusing to continue" % pid), None
    if st != "alive":
        return False, ("cannot verify old core PID %d liveness (%s); refusing "
                       "to continue" % (pid, why)), None
    ok = k32.TerminateProcess(handle, 1)
    if not ok:
        e = ctypes.get_last_error()
        wait0 = k32.WaitForSingleObject(handle, 0)
        if wait0 == WAIT_OBJECT_0:
            return False, ("termination failed (%s) and old core PID %d exited "
                           "without confirmed termination; refusing to continue"
                           % (ctypes.FormatError(e), pid)), time.time()
        if wait0 == WAIT_FAILED:
            return False, ("termination failed (%s); liveness query failed: %s"
                           % (ctypes.FormatError(e),
                              ctypes.WinError(ctypes.get_last_error()))), None
        return False, ("failed to terminate core PID %d: %s" %
                       (pid, ctypes.FormatError(e))), None
    wait = k32.WaitForSingleObject(handle, 15000)
    if wait == WAIT_OBJECT_0:
        return True, None, time.time()
    if wait == WAIT_FAILED:
        return False, ("old core PID %d liveness wait failed: %s" %
                       (pid, ctypes.WinError(ctypes.get_last_error()))), None
    return False, ("old core PID %d still running after termination; refusing "
                   "to continue" % pid), None


def read_management_key(root):
    path = os.path.join(root, "config.toml")
    try:
        with open(path, "rb") as f:
            data = tomllib.load(f)
    except (OSError, tomllib.TOMLDecodeError) as exc:
        return None, "cannot read management key file %s: %s" % (path, exc)
    val = data.get("management-secret-key")
    if not isinstance(val, str) or not val.strip():
        return None, "management-secret-key missing or invalid in %s" % path
    return val, None


def parse_plugins_payload(data, version, expected_dll):
    """Pure validation of /v8/management/plugins payload."""
    if not isinstance(data, dict) or not isinstance(data.get("plugins"), list):
        return False, "management API returned unexpected plugin list shape"
    entries = [p for p in data["plugins"] if isinstance(p, dict) and
               p.get("id") == PLUGIN_ID]
    if len(entries) != 1:
        return False, ("management API reported %d %s entries" %
                       (len(entries), PLUGIN_ID))
    p = entries[0]
    if p.get("registered") is not True:
        return False, "management API reports pooled-usage not registered"
    if p.get("effective_enabled") is not True:
        return False, "management API reports pooled-usage not effective_enabled"
    meta = p.get("metadata")
    if not isinstance(meta, dict):
        return False, "management API reports no metadata for pooled-usage"
    if meta.get("version") != version:
        return False, ("management API reports pooled-usage version %r, "
                       "expected %r" % (meta.get("version"), version))
    path = p.get("path")
    if not isinstance(path, str) or os.path.basename(
            path.replace("\\", "/")).lower() != expected_dll.lower():
        return False, ("management API reports pooled-usage path %r, expected "
                       "DLL %r" % (path, expected_dll))
    return True, p


def verify_plugin_via_api(port, version, dll_name, key):
    """Returns (status, info): status ok | retry | fatal."""
    url = "http://127.0.0.1:%d/v8/management/plugins" % int(port)
    req = urllib.request.Request(url, headers={"Authorization": "Bearer " + key})
    class _RejectRedirects(urllib.request.HTTPRedirectHandler):
        def redirect_request(self, req, fp, code, msg, headers, newurl):
            return None
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}),
                                         _RejectRedirects())
    try:
        with opener.open(req, timeout=6) as resp:
            if resp.status != 200:
                return "retry", "management API status %s" % resp.status
            raw = resp.read()
    except urllib.error.HTTPError as e:
        if e.code in (401, 403):
            return "fatal", "management API rejected the configured key (%d)" % e.code
        if e.code >= 500:
            return "retry", "management API status %d" % e.code
        return "fatal", "management API returned status %d" % e.code
    except (urllib.error.URLError, OSError, TimeoutError) as exc:
        return "retry", "management API not reachable yet: %s" % exc
    try:
        data = json.loads(raw.decode("utf-8", "replace"))
    except (ValueError, UnicodeError) as exc:
        return "retry", "management API returned invalid JSON: %s" % exc
    ok, info = parse_plugins_payload(data, version, dll_name)
    if not ok:
        return "retry", info
    return "ok", info


def fail(msg):
    print("ERROR: " + msg, file=sys.stderr)
    return 1


def restart(root, port, version, timeout=28.0):
    root = os.path.abspath(root)
    expected_exe = os.path.join(root, "cpa-core", "cli-proxy-api.exe")
    dll_name = "pooled-usage-v%s.dll" % version
    key, key_err = read_management_key(root)
    if key is None:
        return fail(key_err + "; refusing to restart without verification")

    observed_at = time.time()
    try:
        pids = listener_pids(port)
    except ListenerQueryError as exc:
        return fail("listener query failed before restart: %s" % exc)
    if not pids:
        return fail("no :%d listener found" % port)
    if len(pids) != 1:
        return fail("ambiguous :%d listener PIDs: %s; refusing to kill anything"
                    % (port, ",".join(str(p) for p in pids)))
    old_pid = pids[0]
    state, old_h, info, created = open_verified_process(old_pid, expected_exe)
    if state == "absent":
        return fail("listener PID %d exited before process identity could be "
                    "verified; refusing to kill anything" % old_pid)
    if state == "error":
        return fail("cannot query executable path for :%d PID %d (%s); "
                    "refusing to kill" % (port, old_pid, info))
    if state == "mismatch":
        return fail(":%d PID %d runs '%s', expected '%s'; refusing to kill" %
                    (port, old_pid, info, expected_exe))
    try:
        if created is None or created > observed_at + 0.05:
            return fail("listener PID %d process instance was created after "
                        "endpoint observation began; refusing to terminate" %
                        old_pid)
        alive, why = handle_state(old_h)
        if alive != "alive":
            return fail("listener PID %d not confirmed alive after identity "
                        "check (%s); refusing to terminate" % (old_pid, why))
        try:
            owner_now = listener_pids(port)
        except ListenerQueryError as exc:
            return fail("listener ownership query failed before termination: %s; "
                        "refusing to terminate" % exc)
        if owner_now != [old_pid]:
            return fail("listener :%d ownership changed before termination (now "
                        "%s); refusing to terminate" %
                        (port, ",".join(str(p) for p in owner_now) or "none"))
        print("killing core PID %d (%s)" % (old_pid, info))
        ok, note, killed_at = terminate_verified_handle(old_h, old_pid)
        if note:
            print(note)
        if not ok:
            return fail(note or ("failed to terminate core PID %d; refusing to "
                                 "continue load verification" % old_pid))
        old_exit_at = killed_at if killed_at is not None else time.time()
    finally:
        if old_h and not _handle_bad(old_h):
            k32.CloseHandle(old_h)

    deadline = time.time() + timeout
    last_why = "replacement listener not observed"
    while time.time() < deadline:
        try:
            pids = listener_pids(port)
        except ListenerQueryError as exc:
            return fail("listener query failed while awaiting replacement: %s" %
                        exc)
        if len(pids) > 1:
            return fail("ambiguous :%d listener PIDs during respawn: %s; refusing "
                        "verification" % (port,
                                          ",".join(str(p) for p in pids)))
        if len(pids) == 1:
            new_pid = pids[0]
            nstate, new_h, ninfo, ncreated = open_verified_process(
                new_pid, expected_exe)
            try:
                if nstate == "present":
                    if ncreated is None or ncreated < old_exit_at - 0.25:
                        return fail("replacement listener PID %d predates the "
                                    "verified old core exit; refusing to "
                                    "attribute startup" % new_pid)
                    alive, why = handle_state(new_h)
                    if alive != "alive":
                        last_why = ("replacement listener PID %d not alive (%s)"
                                    % (new_pid, why))
                    else:
                        try:
                            now = listener_pids(port)
                        except ListenerQueryError as exc:
                            return fail("listener ownership query failed for "
                                        "replacement: %s; refusing to verify" %
                                        exc)
                        if now != [new_pid]:
                            return fail("replacement listener :%d changed before "
                                        "verification (now %s); refusing to "
                                        "verify" % (new_pid,
                                                    ",".join(str(p) for p in now)
                                                    or "none"))
                        api_status, api_info = verify_plugin_via_api(
                            port, version, dll_name, key)
                        if api_status == "fatal":
                            return fail(api_info + "; refusing to verify")
                        if api_status == "ok":
                            alive2, why2 = handle_state(new_h)
                            try:
                                now2 = listener_pids(port)
                            except ListenerQueryError as exc:
                                return fail("listener ownership query failed "
                                            "at final verification: %s; "
                                            "refusing to verify" % exc)
                            if (alive2 != "alive" or now2 != [new_pid]):
                                return fail("replacement listener :%d changed "
                                            "during verification; refusing to "
                                            "verify" % new_pid)
                            print("VERIFIED: management API on :%d PID %d reports "
                                  "plugin_id=%s registered=true "
                                  "effective_enabled=true version=%s path=%s" %
                                  (port, new_pid, PLUGIN_ID, version,
                                   api_info.get("path")))
                            return 0
                        last_why = api_info
                elif nstate == "error":
                    return fail("cannot query replacement PID %d (%s); refusing "
                                "to verify" % (new_pid, ninfo))
                elif nstate == "mismatch":
                    return fail("replacement :%d PID %d runs '%s', expected '%s'; "
                                "refusing to verify" %
                                (port, new_pid, ninfo, expected_exe))
                else:
                    last_why = ("replacement listener PID %d disappeared before "
                                "identity verification" % new_pid)
            finally:
                if new_h and not _handle_bad(new_h):
                    k32.CloseHandle(new_h)
        time.sleep(0.5)
    return fail("pooled-usage v%s not confirmed registered via management API on "
                "a verified replacement listener (%s); refusing to report "
                "success" % (version, last_why))


def main(argv):
    if len(argv) != 4:
        return fail("usage: restart-core.py <easycli-root> <port> <version>")
    try:
        port = int(argv[2])
    except ValueError:
        return fail("invalid port argument %r; usage: restart-core.py "
                    "<easycli-root> <port> <version>" % argv[2])
    if port < 1 or port > 65535:
        return fail("port out of range: %d" % port)
    return restart(argv[1], port, argv[3])


if __name__ == "__main__":
    sys.exit(main(sys.argv))
