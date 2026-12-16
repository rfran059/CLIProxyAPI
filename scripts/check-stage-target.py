#!/usr/bin/env python3
"""Fail-closed staging destination guard and handle-bound DLL publisher.

Modes:
  check-stage-target.py check <isolated-root> <live-root>
      Validate original root path and existing ancestors for symlink /
      junction / reparse points before canonicalizing, then validate the
      destination components cpa-core/plugins/windows/amd64. Fails closed
      (inspection errors are not treated as absence). Prints
      "STAGE_TARGET_OK <dest>" on success.

  check-stage-target.py stage <isolated-root> <live-root> <source-dll>
                              <dll-name> <want-sha256>
      Re-run validation, traverse/create the destination directories through
      Windows directory handles opened relative to the validated root handle
      (rejecting reparse points at every level), then create a unique non-DLL
      temp file relative to the final directory handle, write the source bytes,
      flush, read back and verify sha256, and rename it to <dll-name> with
      ReplaceIfExists=0 (fails if any file or directory already has that
      name). All cleanup deletes the exact opened file by handle. On failure
      the temp file (and any final DLL published by this invocation) is
      deleted via that handle; delete failures are reported. Prints
      "staged sha256 match OK: <sha256> -> <path>" on success.

No pre-existing file or directory is overwritten. Callers supply the live
EasyCLI root and the isolated stage root; paths are compared case-insensitively
with Windows path normalization. MSYS-style /c/... paths are accepted.
"""
import contextlib
import ctypes
import ctypes.wintypes as wt
import hashlib
import os
import secrets
import signal
import stat
import sys
import threading

k32 = ctypes.WinDLL("kernel32", use_last_error=True)
ntdll = ctypes.WinDLL("ntdll", use_last_error=True)

HANDLE = ctypes.c_void_p
INVALID_HANDLE = ctypes.c_void_p(-1).value

GENERIC_READ = 0x80000000
GENERIC_WRITE = 0x40000000
DELETE = 0x00010000
SYNCHRONIZE = 0x00100000
FILE_READ_ATTRIBUTES = 0x00000080
FILE_LIST_DIRECTORY = 0x00000001

FILE_SHARE_READ = 0x00000001
FILE_SHARE_WRITE = 0x00000002
FILE_SHARE_DELETE = 0x00000004
DIR_SHARE = FILE_SHARE_READ | FILE_SHARE_WRITE

OPEN_EXISTING = 3
FILE_FLAG_BACKUP_SEMANTICS = 0x02000000
FILE_FLAG_OPEN_REPARSE_POINT = 0x00200000
FILE_ATTRIBUTE_REPARSE_POINT = 0x00000400
FILE_ATTRIBUTE_NORMAL = 0x00000080

FILE_DIRECTORY_FILE = 0x00000001
FILE_NON_DIRECTORY_FILE = 0x00000040
FILE_SYNCHRONOUS_IO_NONALERT = 0x00000020
FILE_OPEN_REPARSE_POINT = 0x00200000

FILE_SUPERSEDE = 0
FILE_OPEN = 1
FILE_CREATE = 2
FILE_OPEN_IF = 3

STATUS_OBJECT_NAME_COLLISION = 0xC0000035
STATUS_OBJECT_NAME_EXISTS = 0x40000000
STATUS_NOT_A_DIRECTORY = 0xC0000103

OBJ_CASE_INSENSITIVE = 0x00000040
FILE_BEGIN = 0
FileBasicInformation = 4
FileDispositionInformation = 13
FileRenameInformation = 10
VOLUME_NAME_DOS = 0

k32.CreateFileW.argtypes = [wt.LPCWSTR, wt.DWORD, wt.DWORD, ctypes.c_void_p,
                            wt.DWORD, wt.DWORD, HANDLE]
k32.CreateFileW.restype = HANDLE
k32.CloseHandle.argtypes = [HANDLE]
k32.CloseHandle.restype = wt.BOOL
k32.GetFinalPathNameByHandleW.argtypes = [HANDLE, wt.LPWSTR, wt.DWORD, wt.DWORD]
k32.GetFinalPathNameByHandleW.restype = wt.DWORD
k32.WriteFile.argtypes = [HANDLE, ctypes.c_void_p, wt.DWORD,
                          ctypes.POINTER(wt.DWORD), ctypes.c_void_p]
k32.WriteFile.restype = wt.BOOL
k32.ReadFile.argtypes = [HANDLE, ctypes.c_void_p, wt.DWORD,
                         ctypes.POINTER(wt.DWORD), ctypes.c_void_p]
k32.ReadFile.restype = wt.BOOL
k32.FlushFileBuffers.argtypes = [HANDLE]
k32.FlushFileBuffers.restype = wt.BOOL
k32.SetFilePointerEx.argtypes = [HANDLE, ctypes.c_longlong, ctypes.c_void_p,
                                 wt.DWORD]
k32.SetFilePointerEx.restype = wt.BOOL


class UNICODE_STRING(ctypes.Structure):
    _fields_ = [("Length", wt.USHORT), ("MaximumLength", wt.USHORT),
                ("Buffer", ctypes.c_void_p)]


class OBJECT_ATTRIBUTES(ctypes.Structure):
    _fields_ = [("Length", wt.ULONG), ("RootDirectory", HANDLE),
                ("ObjectName", ctypes.POINTER(UNICODE_STRING)),
                ("Attributes", wt.ULONG),
                ("SecurityDescriptor", ctypes.c_void_p),
                ("SecurityQualityOfService", ctypes.c_void_p)]


class IO_STATUS_BLOCK(ctypes.Structure):
    _fields_ = [("Status", ctypes.c_void_p), ("Information", ctypes.c_size_t)]


class FILE_BASIC_INFORMATION(ctypes.Structure):
    _fields_ = [("CreationTime", ctypes.c_longlong),
                ("LastAccessTime", ctypes.c_longlong),
                ("LastWriteTime", ctypes.c_longlong),
                ("ChangeTime", ctypes.c_longlong),
                ("FileAttributes", wt.ULONG)]


class FILE_DISPOSITION_INFO(ctypes.Structure):
    _fields_ = [("DeleteFile", ctypes.c_ubyte)]


ntdll.NtCreateFile.argtypes = [
    ctypes.POINTER(HANDLE), wt.DWORD, ctypes.POINTER(OBJECT_ATTRIBUTES),
    ctypes.POINTER(IO_STATUS_BLOCK), ctypes.c_void_p, wt.ULONG, wt.ULONG,
    wt.ULONG, wt.ULONG, ctypes.c_void_p, wt.ULONG]
ntdll.NtCreateFile.restype = ctypes.c_long
ntdll.NtSetInformationFile.argtypes = [
    HANDLE, ctypes.POINTER(IO_STATUS_BLOCK), ctypes.c_void_p, wt.ULONG,
    wt.ULONG]
ntdll.NtSetInformationFile.restype = ctypes.c_long
ntdll.NtQueryInformationFile.argtypes = [
    HANDLE, ctypes.POINTER(IO_STATUS_BLOCK), ctypes.c_void_p, wt.ULONG,
    wt.ULONG]
ntdll.NtQueryInformationFile.restype = ctypes.c_long
ntdll.RtlNtStatusToDosError.argtypes = [ctypes.c_long]
ntdll.RtlNtStatusToDosError.restype = wt.ULONG


def fail(msg):
    print("ERROR: staging: " + msg, file=sys.stderr)
    raise SystemExit(1)


@contextlib.contextmanager
def block_sigint():
    """Defer SIGINT during a native handle operation, its state update, or
    rollback delete/close. A SIGINT observed while guarded is recorded and
    raised only after the guarded operation (including cleanup reporting)
    completes."""
    state = {"hit": False}
    if threading.current_thread() is threading.main_thread():
        old = None
        try:
            old = signal.getsignal(signal.SIGINT)

            def handler(signum, frame):
                state["hit"] = True

            signal.signal(signal.SIGINT, handler)
        except (ValueError, OSError):
            old = None
        try:
            yield
        finally:
            if old is not None:
                try:
                    signal.signal(signal.SIGINT, old)
                except (ValueError, OSError):
                    old = None
                if state["hit"] and old is not None:
                    raise KeyboardInterrupt()
    else:
        yield


def to_win(p):
    if len(p) >= 3 and p[0] == "/" and p[1].isalpha() and p[2] == "/":
        return p[1].upper() + ":/" + p[3:]
    return p


def norm(path):
    return os.path.normcase(os.path.abspath(path))


def within(child, parent):
    if parent is None:
        return False
    c = norm(child)
    p = norm(parent)
    if c == p:
        return True
    # A volume root such as C:\ already ends with a separator; append one only
    # when needed so descendants of a volume-root parent are recognized.
    prefix = p if p.endswith(os.sep) else p + os.sep
    return c.startswith(prefix)


def in_live(path, live):
    """Containment test against one live path or a list of live candidates."""
    if not live:
        return False
    vals = live if isinstance(live, (list, tuple)) else [live]
    return any(within(path, x) for x in vals if x)


def inspect_live_path(live_arg):
    """Return [configured abs path, strictly resolved path if it exists].
    Confirmed absence (FileNotFoundError) is the only allowed missing case;
    any inspection or strict-resolution failure refuses staging."""
    if not live_arg:
        fail("live root path is empty; refusing to establish containment")
    live_raw = os.path.abspath(to_win(live_arg))
    try:
        os.lstat(live_raw)
    except FileNotFoundError:
        return [live_raw]
    except OSError as exc:
        fail("cannot inspect live root %s: %s; refusing staging" %
             (live_raw, exc))
    try:
        live_real = os.path.realpath(live_raw, strict=True)
    except OSError as exc:
        fail("cannot resolve live root %s strictly: %s; refusing staging" %
             (live_raw, exc))
    return [live_raw, live_real]


def live_key(live):
    return tuple(sorted(norm(x) for x in live if x))


def pin_path_chain(path_arg, allow_reparse, label, owner):
    """Open and hold directory handles along a path from the volume anchor
    (share READ|WRITE, no DELETE) so no component can be renamed/deleted or a
    reparse entry retargeted while staging proceeds. Every opened handle is
    appended to `owner` inside block_sigint before the helper can return."""
    path = os.path.abspath(to_win(path_arg))
    drive, rest = os.path.splitdrive(path)
    if not drive or not rest:
        fail("%s must be an absolute drive path: %s" % (label, path))
    anchor_path = drive + "\\"
    with block_sigint():
        anchor = k32.CreateFileW(
            anchor_path,
            FILE_LIST_DIRECTORY | FILE_READ_ATTRIBUTES | SYNCHRONIZE,
            DIR_SHARE, None, OPEN_EXISTING,
            FILE_FLAG_BACKUP_SEMANTICS | FILE_FLAG_OPEN_REPARSE_POINT, None)
        if not anchor or anchor == INVALID_HANDLE:
            fail("cannot open volume anchor %s: %s" %
                 (anchor_path, ctypes.WinError(ctypes.get_last_error())))
        owner.append(anchor)
    if file_attributes(anchor) & FILE_ATTRIBUTE_REPARSE_POINT:
        fail("volume anchor is a reparse point: " + anchor_path)
    anchor_final = final_path(anchor)
    if norm(anchor_final) != norm(anchor_path):
        fail("volume anchor resolved unexpectedly: " + anchor_final)
    cur = anchor
    cur_path = anchor_final
    parts = [p for p in rest.split("\\") if p]
    for idx, part in enumerate(parts):
        expected = os.path.join(cur_path, part)
        with block_sigint():
            status, h, _ = _nt_open(
                cur, part,
                FILE_LIST_DIRECTORY | FILE_READ_ATTRIBUTES | SYNCHRONIZE,
                DIR_SHARE, FILE_OPEN,
                FILE_DIRECTORY_FILE | FILE_OPEN_REPARSE_POINT |
                FILE_SYNCHRONOUS_IO_NONALERT, 0)
            if status < 0 or not h or h == INVALID_HANDLE:
                fail("cannot pin %s component %s: %s" %
                     (label, expected, status_text(status)))
            owner.append(h)
        if file_attributes(h) & FILE_ATTRIBUTE_REPARSE_POINT:
            if not allow_reparse:
                fail("%s contains a symlink/junction/reparse point: %s" %
                     (label, expected))
            if idx != len(parts) - 1:
                fail("%s has a reparse ancestor that cannot be pinned: %s" %
                     (label, expected))
            return h
        got = final_path(h)
        if norm(got) != norm(expected):
            fail("%s component resolved elsewhere: expected %s got %s" %
                 (label, expected, got))
        cur = h
        cur_path = got
    return cur


def pin_live_mapping(live_arg, live, owner):
    if not live or len(live) < 2:
        fail("configured live root does not resolve to an existing tree; "
             "cannot hold live mapping stable; refusing staging")
    current = inspect_live_path(live_arg)
    if live_key(current) != live_key(live):
        fail("live root mapping changed before pinning; refusing staging")
    # Reject an alias configured live root: a reparse entry's target cannot be
    # safely held stable in place, so fail closed and require a real path.
    pin_path_chain(live[0], False, "configured live root", owner)
    pin_path_chain(live[1], False, "resolved live root", owner)


def validate_live_destination(live, stage_dest):
    """Inspect the effective live plugin destination under the configured live
    root. Reject reparse entries, non-directories, inspection errors and any
    overlap with the staging destination. Returns None if the chain is not
    fully present (stage mode refuses that case when pinning)."""
    if not live:
        return None
    cur = live[0]
    for part in ("cpa-core", "plugins", "windows", "amd64"):
        cur = os.path.join(cur, part)
        try:
            st = os.lstat(cur)
        except FileNotFoundError:
            return None
        except OSError as exc:
            fail("cannot inspect live plugin destination %s: %s; refusing "
                 "staging" % (cur, exc))
        if is_reparse(st):
            fail("live plugin destination path contains a symlink/junction/"
                 "reparse point (cannot safely resolve and hold): " + cur)
        if not stat.S_ISDIR(st.st_mode):
            fail("live plugin destination path component is not a directory: "
                 + cur)
        real = os.path.realpath(cur)
        if stage_dest and (within(real, stage_dest) or
                           within(stage_dest, real)):
            fail("live plugin destination overlaps staging destination: "
                 "live %s stage %s" % (real, stage_dest))
    return os.path.realpath(cur)


def verify_live_stable(live_arg, expected_live, stage_dest=None):
    """Re-inspect the ORIGINAL configured live path and refuse staging if its
    mapping (alias spelling or resolved target) changed since validation;
    when stage_dest is given also revalidate the live plugin destination."""
    current = inspect_live_path(live_arg)
    if live_key(current) != live_key(expected_live):
        fail("live root mapping changed during staging; refusing "
             "(expected %s, now %s)" %
             (", ".join(live_key(expected_live)), ", ".join(live_key(current))))
    if stage_dest is not None:
        validate_live_destination(current, stage_dest)


def is_reparse(st):
    attrs = getattr(st, "st_file_attributes", 0)
    flag = getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0)
    return stat.S_ISLNK(st.st_mode) or bool(attrs & flag)


def inspect_original_root(root_arg):
    """Inspect the original (not yet canonicalized) stage root and existing
    ancestors with Windows-aware reparse checks. Confirmed absence is the only
    non-failure result; inspection errors fail closed."""
    if not root_arg:
        fail("isolated root path is empty")
    path = os.path.abspath(to_win(root_arg))
    try:
        st = os.lstat(path)
    except FileNotFoundError:
        fail("isolated root does not exist: " + path)
    except OSError as exc:
        fail("cannot inspect isolated root %s: %s" % (path, exc))
    if is_reparse(st):
        fail("isolated root itself is a symlink/junction/reparse point: " + path)
    if not stat.S_ISDIR(st.st_mode):
        fail("isolated root is not a directory: " + path)
    cur = os.path.dirname(path)
    while cur and cur != os.path.dirname(cur):
        try:
            ast = os.lstat(cur)
        except FileNotFoundError:
            break  # no higher ancestor can exist either
        except OSError as exc:
            fail("cannot inspect ancestor %s: %s" % (cur, exc))
        if is_reparse(ast):
            fail("stage root has a symlink/junction/reparse ancestor: " + cur)
        cur = os.path.dirname(cur)


def validate_paths(root_arg, live_arg):
    inspect_original_root(root_arg)
    root_path = os.path.abspath(to_win(root_arg))
    root = os.path.realpath(root_path)
    live = inspect_live_path(live_arg)
    if in_live(root, live):
        fail("isolated root equals or resolves into the live EasyCLI root: " + root)

    comp = root
    for name in ("cpa-core", "plugins", "windows", "amd64"):
        p = os.path.join(comp, name)
        try:
            st = os.lstat(p)
        except FileNotFoundError:
            comp = p
            continue
        except OSError as exc:
            fail("cannot inspect destination component %s: %s" % (p, exc))
        if is_reparse(st):
            fail("destination path contains a symlink/junction/reparse point "
                 "(isolation cannot be established): " + p)
        if not stat.S_ISDIR(st.st_mode):
            fail("destination path component is not a directory: " + p)
        real = os.path.realpath(p)
        if not within(real, root):
            fail("destination component escapes the isolated root: %s -> %s" % (p, real))
        if in_live(real, live):
            fail("destination component resolves into the live installation: %s -> %s" % (p, real))
        comp = real
    if in_live(comp, live):
        fail("destination resolves into the live installation: " + comp)
    validate_live_destination(live, comp)
    return root, live, comp


def status_text(status):
    code = int(status) & 0xFFFFFFFF
    dos = ntdll.RtlNtStatusToDosError(ctypes.c_long(int(status)))
    return "NTSTATUS 0x%08X (Windows error %d)" % (code, dos)


def final_path(handle):
    buf = ctypes.create_unicode_buffer(32768)
    n = k32.GetFinalPathNameByHandleW(handle, buf, len(buf), VOLUME_NAME_DOS)
    if n == 0 or n >= len(buf):
        raise OSError(ctypes.get_last_error(), "GetFinalPathNameByHandleW failed")
    p = buf.value
    if p.startswith("\\\\?\\UNC\\"):
        p = "\\\\" + p[8:]
    elif p.startswith("\\\\?\\"):
        p = p[4:]
    return os.path.normpath(p)


def close_handle(handle):
    if handle and handle != INVALID_HANDLE:
        k32.CloseHandle(handle)


def _nt_open(parent_handle, name, desired, share, disposition, options,
              file_attributes=0):
    buf = ctypes.create_unicode_buffer(name)
    us = UNICODE_STRING(len(name) * 2, len(name) * 2 + 2,
                        ctypes.cast(buf, ctypes.c_void_p))
    oa = OBJECT_ATTRIBUTES()
    oa.Length = ctypes.sizeof(OBJECT_ATTRIBUTES)
    oa.RootDirectory = parent_handle
    oa.ObjectName = ctypes.pointer(us)
    oa.Attributes = OBJ_CASE_INSENSITIVE
    handle = HANDLE()
    iosb = IO_STATUS_BLOCK()
    status = ntdll.NtCreateFile(ctypes.byref(handle), desired, ctypes.byref(oa),
                                ctypes.byref(iosb), None, file_attributes,
                                share, disposition, options, None, 0)
    return status, handle.value, iosb


def file_attributes(handle):
    iosb = IO_STATUS_BLOCK()
    basic = FILE_BASIC_INFORMATION()
    status = ntdll.NtQueryInformationFile(handle, ctypes.byref(iosb),
                                          ctypes.byref(basic),
                                          ctypes.sizeof(basic),
                                          FileBasicInformation)
    if status < 0:
        fail("cannot query handle attributes: " + status_text(status))
    return basic.FileAttributes


def verify_dir_handle(handle, expected_path, root, live, what):
    try:
        got = final_path(handle)
    except OSError as exc:
        fail("cannot resolve %s handle: %s" % (what, exc))
    if file_attributes(handle) & FILE_ATTRIBUTE_REPARSE_POINT:
        fail("%s is a symlink/junction/reparse point: %s" % (what, got))
    if norm(got) != norm(expected_path):
        fail("%s resolves to a different path: expected %s got %s" %
             (what, expected_path, got))
    if not within(got, root) or in_live(got, live):
        fail("%s escapes the isolated root or enters the live installation: %s" %
             (what, got))
    return got


def bind_root_chain(root_arg, owner):
    """Open the ORIGINAL stage root by walking its components relative to a
    trusted volume-root directory handle. Every opened handle is appended to
    `owner` inside block_sigint immediately; reparse points are rejected and
    handles share no DELETE access so the chain cannot be renamed away."""
    path = os.path.abspath(to_win(root_arg))
    drive, rest = os.path.splitdrive(path)
    if not drive or not rest:
        fail("stage root must be an absolute path with a drive: " + path)
    anchor_path = drive + "\\"
    with block_sigint():
        anchor = k32.CreateFileW(
            anchor_path,
            FILE_LIST_DIRECTORY | FILE_READ_ATTRIBUTES | SYNCHRONIZE,
            DIR_SHARE, None, OPEN_EXISTING,
            FILE_FLAG_BACKUP_SEMANTICS | FILE_FLAG_OPEN_REPARSE_POINT, None)
        if not anchor or anchor == INVALID_HANDLE:
            fail("cannot open volume anchor %s: %s" %
                 (anchor_path, ctypes.WinError(ctypes.get_last_error())))
        owner.append(anchor)
    if file_attributes(anchor) & FILE_ATTRIBUTE_REPARSE_POINT:
        fail("volume anchor is a reparse point: " + anchor_path)
    try:
        anchor_final = final_path(anchor)
    except OSError as exc:
        fail("cannot resolve volume anchor: %s" % exc)
    if norm(anchor_final) != norm(anchor_path):
        fail("volume anchor resolved unexpectedly: %s" % anchor_final)
    cur_handle = anchor
    cur_path = anchor_final
    for part in [p for p in rest.split("\\") if p]:
        expected = os.path.join(cur_path, part)
        with block_sigint():
            status, h, _ = _nt_open(
                cur_handle, part,
                FILE_LIST_DIRECTORY | FILE_READ_ATTRIBUTES | SYNCHRONIZE,
                DIR_SHARE, FILE_OPEN,
                FILE_DIRECTORY_FILE | FILE_OPEN_REPARSE_POINT |
                FILE_SYNCHRONOUS_IO_NONALERT, 0)
            if status < 0 or not h or h == INVALID_HANDLE:
                fail("cannot bind stage root component %s: %s" %
                     (expected, status_text(status)))
            owner.append(h)
        if file_attributes(h) & FILE_ATTRIBUTE_REPARSE_POINT:
            fail("stage root path contains a symlink/junction/reparse "
                 "component during binding: " + expected)
        try:
            got = final_path(h)
        except OSError as exc:
            fail("cannot resolve bound stage root component %s: %s" %
                 (expected, exc))
        if norm(got) != norm(expected):
            fail("stage root component resolved to a different path: "
                 "expected %s got %s" % (expected, got))
        cur_handle = h
        cur_path = got
    return cur_handle, cur_path


def open_root_dir(root_path):
    h = k32.CreateFileW(
        root_path,
        FILE_LIST_DIRECTORY | FILE_READ_ATTRIBUTES | SYNCHRONIZE,
        DIR_SHARE,
        None, OPEN_EXISTING,
        FILE_FLAG_BACKUP_SEMANTICS | FILE_FLAG_OPEN_REPARSE_POINT, None)
    if not h or h == INVALID_HANDLE:
        fail("cannot open isolated root directory %s: %s" %
             (root_path, ctypes.WinError(ctypes.get_last_error())))
    return h


def open_or_create_child_dir(parent_handle, name, expected_path, root, live,
                             owner, hooks=None):
    desired = FILE_LIST_DIRECTORY | FILE_READ_ATTRIBUTES | SYNCHRONIZE
    share = DIR_SHARE
    h = None
    registered = False
    transferred = False
    try:
        with block_sigint():
            # Try to create; collision means open the existing entry with
            # FILE_OPEN_REPARSE_POINT so a junction/bind point is rejected
            # instead of being followed.
            status, h, _ = _nt_open(parent_handle, name, desired, share,
                                    FILE_CREATE,
                                    FILE_DIRECTORY_FILE |
                                    FILE_SYNCHRONOUS_IO_NONALERT,
                                    FILE_ATTRIBUTE_NORMAL)
            if status < 0:
                if (int(status) & 0xFFFFFFFF) not in (
                        STATUS_OBJECT_NAME_COLLISION, STATUS_OBJECT_NAME_EXISTS):
                    fail("cannot create destination component %s: %s" %
                         (expected_path, status_text(status)))
                status, h, _ = _nt_open(parent_handle, name, desired, share,
                                        FILE_OPEN,
                                        FILE_DIRECTORY_FILE |
                                        FILE_OPEN_REPARSE_POINT |
                                        FILE_SYNCHRONOUS_IO_NONALERT, 0)
                if status < 0:
                    fail("cannot open destination component %s: %s" %
                         (expected_path, status_text(status)))
            if not h or h == INVALID_HANDLE:
                fail("invalid handle for destination component: " +
                     expected_path)
            # Register ownership immediately inside the signal guard, before
            # verification or any return boundary.
            owner.append(h)
            registered = True
            if hooks and hooks.get("during_dir_verify"):
                hooks["during_dir_verify"](h, name)
            verify_dir_handle(h, expected_path, root, live,
                              "destination component " + name)
        transferred = True
        return h
    except BaseException:
        if h and h != INVALID_HANDLE and not transferred and not registered:
            close_handle(h)
        raise


def open_existing_child_dir(parent_handle, name, expected_path, root, live,
                            owner):
    """Open an existing directory component only (never create it)."""
    h = None
    registered = False
    transferred = False
    try:
        with block_sigint():
            status, h, _ = _nt_open(
                parent_handle, name,
                FILE_LIST_DIRECTORY | FILE_READ_ATTRIBUTES | SYNCHRONIZE,
                DIR_SHARE, FILE_OPEN,
                FILE_DIRECTORY_FILE | FILE_OPEN_REPARSE_POINT |
                FILE_SYNCHRONOUS_IO_NONALERT, 0)
            if status < 0 or not h or h == INVALID_HANDLE:
                fail("isolated root missing %s directory under bound root: %s" %
                     (name, status_text(status)))
            owner.append(h)
            registered = True
            verify_dir_handle(h, expected_path, root, live,
                              "existing destination component " + name)
        transferred = True
        return h
    except BaseException:
        if h and h != INVALID_HANDLE and not transferred and not registered:
            close_handle(h)
        raise


def verify_core_executable(cpa_handle, root, live, owner):
    """Revalidate cpa-core/cli-proxy-api.exe relative to the retained
    cpa-core directory handle before any plugin directories are created."""
    expected = os.path.join(root, "cpa-core", "cli-proxy-api.exe")
    h = None
    registered = False
    try:
        with block_sigint():
            status, h, _ = _nt_open(
                cpa_handle, "cli-proxy-api.exe",
                FILE_READ_ATTRIBUTES | SYNCHRONIZE,
                FILE_SHARE_READ | FILE_SHARE_WRITE, FILE_OPEN,
                FILE_NON_DIRECTORY_FILE | FILE_OPEN_REPARSE_POINT |
                FILE_SYNCHRONOUS_IO_NONALERT, 0)
            if status < 0 or not h or h == INVALID_HANDLE:
                fail("isolated root missing cpa-core/cli-proxy-api.exe under "
                     "bound cpa-core handle: %s" % status_text(status))
            owner.append(h)
            registered = True
            if file_attributes(h) & FILE_ATTRIBUTE_REPARSE_POINT:
                fail("cpa-core/cli-proxy-api.exe is a reparse point: " +
                     expected)
            try:
                got = final_path(h)
            except OSError as exc:
                fail("cannot resolve cpa-core/cli-proxy-api.exe handle: %s" %
                     exc)
            if norm(got) != norm(expected):
                fail("cpa-core/cli-proxy-api.exe resolves elsewhere: "
                     "expected %s got %s" % (expected, got))
            if in_live(got, live):
                fail("cpa-core/cli-proxy-api.exe enters live installation: " +
                     got)
    except BaseException:
        if h and h != INVALID_HANDLE and not registered:
            close_handle(h)
        raise


def create_relative_file(dir_handle, name, tracker=None, hooks=None):
    with block_sigint():
        status, h, _ = _nt_open(dir_handle, name,
                                GENERIC_READ | GENERIC_WRITE | DELETE |
                                SYNCHRONIZE | FILE_READ_ATTRIBUTES,
                                0, FILE_CREATE,
                                FILE_NON_DIRECTORY_FILE |
                                FILE_SYNCHRONOUS_IO_NONALERT,
                                FILE_ATTRIBUTE_NORMAL)
        if status >= 0 and h and h != INVALID_HANDLE and tracker is not None:
            tracker["handle"] = h
            tracker["temp_name"] = name
            tracker["temp_created"] = True
        # Test hook at the native-return boundary (still inside the brief
        # signal guard); the tracker already holds the handle.
        if hooks and hooks.get("after_temp_native"):
            hooks["after_temp_native"](status, h, name)
    if status < 0 or not h or h == INVALID_HANDLE:
        fail("cannot create staging temp file %s: %s" %
             (name, status_text(status)))
    return h


def write_all(handle, data):
    offset = 0
    size = len(data)
    while offset < size:
        chunk = data[offset:offset + 1024 * 1024]
        buf = ctypes.create_string_buffer(chunk, len(chunk))
        written = wt.DWORD()
        ok = k32.WriteFile(handle, buf, len(chunk), ctypes.byref(written), None)
        if not ok:
            fail("write failed: " + str(ctypes.WinError(ctypes.get_last_error())))
        if written.value == 0:
            fail("write made no progress")
        offset += written.value


def flush_handle(handle):
    if not k32.FlushFileBuffers(handle):
        fail("flush failed: " + str(ctypes.WinError(ctypes.get_last_error())))


def read_back_hash(handle):
    if not k32.SetFilePointerEx(handle, 0, None, FILE_BEGIN):
        fail("seek failed: " + str(ctypes.WinError(ctypes.get_last_error())))
    digest = hashlib.sha256()
    buf = ctypes.create_string_buffer(1024 * 1024)
    while True:
        got = wt.DWORD()
        ok = k32.ReadFile(handle, buf, len(buf), ctypes.byref(got), None)
        if not ok:
            fail("read-back failed: " + str(ctypes.WinError(ctypes.get_last_error())))
        if got.value == 0:
            break
        digest.update(buf.raw[:got.value])
    return digest.hexdigest()


def rename_relative(dir_handle, handle, new_name, tracker=None, hooks=None):
    class FILE_RENAME_INFORMATION(ctypes.Structure):
        _fields_ = [("ReplaceIfExists", ctypes.c_ubyte),
                    ("RootDirectory", HANDLE),
                    ("FileNameLength", wt.ULONG),
                    ("FileName", ctypes.c_wchar * (len(new_name) + 1))]
    info = FILE_RENAME_INFORMATION()
    info.ReplaceIfExists = 0
    info.RootDirectory = dir_handle
    info.FileNameLength = len(new_name) * 2
    info.FileName = new_name
    iosb = IO_STATUS_BLOCK()
    with block_sigint():
        status = ntdll.NtSetInformationFile(handle, ctypes.byref(iosb),
                                            ctypes.byref(info),
                                            ctypes.sizeof(info),
                                            FileRenameInformation)
        # Fault-injection hook at the native-return boundary BEFORE the
        # publication flag transition; cleanup must derive the real artifact
        # name from the held handle.
        if hooks and hooks.get("after_rename_native_before_state"):
            hooks["after_rename_native_before_state"](status, handle, new_name)
        if status >= 0 and tracker is not None:
            tracker["published"] = True
    return status


def _delete_handle(handle):
    """Mark the exact file opened as `handle` for deletion on close.
    Returns (ok, error-text)."""
    info = FILE_DISPOSITION_INFO(DeleteFile=1)
    iosb = IO_STATUS_BLOCK()
    status = ntdll.NtSetInformationFile(handle, ctypes.byref(iosb),
                                        ctypes.byref(info),
                                        ctypes.sizeof(info),
                                        FileDispositionInformation)
    if status < 0:
        return False, status_text(status)
    return True, None


def delete_artifact_handle(handle, name):
    ok, err = _delete_handle(handle)
    closed = k32.CloseHandle(handle)
    if not ok:
        fail("cleanup failed for %s: %s; artifact may remain" % (name, err))
    if not closed:
        fail("cleanup close failed for %s: %s; artifact may remain" %
             (name, ctypes.WinError(ctypes.get_last_error())))
    return True


def hash_source(path, want_hash):
    digest = hashlib.sha256()
    try:
        with open(path, "rb") as f:
            for chunk in iter(lambda: f.read(1024 * 1024), b""):
                digest.update(chunk)
    except OSError as exc:
        fail("cannot read source DLL %s: %s" % (path, exc))
    got = digest.hexdigest()
    if got.lower() != want_hash.lower():
        fail("source DLL sha256 mismatch (%s != %s)" % (got, want_hash))
    return got


def artifact_name_from_handle(handle, fallback):
    """Identify the current name of the opened artifact from the held file
    handle; falls back to the recorded name if resolution fails."""
    try:
        return os.path.basename(final_path(handle))
    except OSError:
        return fallback


def stage_install(root_arg, live_arg, source_path, dll_name, want_hash, hooks=None):
    if not dll_name.lower().endswith(".dll"):
        fail("destination name must be a .dll file name: " + dll_name)
    if "/" in dll_name or "\\" in dll_name:
        fail("destination name must not contain path separators")
    live_arg_used = live_arg
    root_pre, live, dest_pre = validate_paths(root_arg, live_arg_used)
    hash_source(to_win(source_path), want_hash)
    if hooks and hooks.get("after_preflight"):
        hooks["after_preflight"](root_pre, dest_pre)

    handles = []
    tracker = {"handle": None, "temp_name": "", "temp_created": False,
               "published": False}
    committed = False
    root = None
    dest_dir = None
    expected_file = ""
    try:
        # Bind the ORIGINAL root path by walking components relative to the
        # volume-root handle; this is the authorization and traversal base.
        root_handle, bound_root = bind_root_chain(root_arg, handles)
        root = bound_root
        if norm(root) != norm(root_pre):
            fail("bound stage root differs from validated root: %s vs %s" %
                 (root_pre, root))
        if in_live(root, live):
            fail("bound stage root enters the live installation: " + root)
        dest_dir = os.path.join(root, "cpa-core", "plugins", "windows",
                                "amd64")
        # Hold the configured live path, its resolved target, and the effective
        # live plugin destination stable before any destination mutation.
        pin_live_mapping(live_arg_used, live, handles)
        live_plugin = validate_live_destination(live, dest_dir)
        if live_plugin is None:
            fail("live plugin destination does not exist; cannot hold live "
                 "destination stable; refusing staging")
        pin_path_chain(live_plugin, False, "live plugin destination",
                       handles)
        if hooks and hooks.get("after_root_handle"):
            hooks["after_root_handle"](root, dest_dir)

        cur_handle = root_handle
        cur_path = root
        for idx, name in enumerate(("cpa-core", "plugins", "windows", "amd64")):
            expected = os.path.join(cur_path, name)
            if idx == 0:
                child = open_existing_child_dir(cur_handle, name, expected,
                                                root, live, handles)
                verify_core_executable(child, root, live, handles)
                verify_live_stable(live_arg_used, live, dest_dir)
            else:
                child = open_or_create_child_dir(cur_handle, name, expected,
                                                 root, live, handles, hooks)
            cur_handle = child
            cur_path = expected

        dir_handle = cur_handle
        verify_dir_handle(dir_handle, dest_dir, root, live, "destination directory")
        verify_live_stable(live_arg_used, live, dest_dir)
        if hooks and hooks.get("before_file_create"):
            hooks["before_file_create"](root, dest_dir)

        with open(to_win(source_path), "rb") as f:
            payload = f.read()
        if hashlib.sha256(payload).hexdigest().lower() != want_hash.lower():
            fail("source DLL changed or does not match expected sha256")

        temp_name = ".pooled-usage-stage-%d-%s.tmp" % (
            os.getpid(), secrets.token_hex(6))
        create_relative_file(dir_handle, temp_name, tracker, hooks)
        if hooks and hooks.get("after_temp_create"):
            hooks["after_temp_create"](root, dest_dir, temp_name)
        file_handle = tracker["handle"]
        write_all(file_handle, payload)
        flush_handle(file_handle)
        got = read_back_hash(file_handle)
        if got.lower() != want_hash.lower():
            fail("staged hash mismatch (%s != %s); cleaning temp file" %
                 (got, want_hash))
        verify_dir_handle(dir_handle, dest_dir, root, live, "destination directory")
        verify_live_stable(live_arg_used, live, dest_dir)
        if hooks and hooks.get("before_rename"):
            hooks["before_rename"](root, dest_dir, temp_name, dll_name)
        status = rename_relative(dir_handle, file_handle, dll_name, tracker, hooks)
        if status < 0:
            fail("cannot publish %s (destination may already exist or be a "
                 "directory): %s" % (dll_name, status_text(status)))
        if hooks and hooks.get("after_rename"):
            hooks["after_rename"](root, dest_dir, dll_name)
        verify_dir_handle(dir_handle, dest_dir, root, live,
                          "destination directory after publish")
        verify_live_stable(live_arg_used, live, dest_dir)
        try:
            published_path = final_path(file_handle)
        except OSError as exc:
            fail("cannot resolve published DLL handle: %s" % exc)
        expected_file = os.path.join(dest_dir, dll_name)
        if norm(published_path) != norm(expected_file):
            fail("published DLL path mismatch: expected %s got %s" %
                 (expected_file, published_path))
        if not within(published_path, root) or in_live(published_path, live):
            fail("published DLL escapes isolated root/live boundary: " +
                 published_path)
        try:
            with block_sigint():
                committed = True
                if hooks and hooks.get("at_commit_state"):
                    hooks["at_commit_state"](root, dest_dir, expected_file)
                if hooks and hooks.get("at_commit_boundary"):
                    hooks["at_commit_boundary"](root, dest_dir, expected_file)
                close_handle(tracker["handle"])
                tracker["handle"] = None
                print("staged sha256 match OK: %s -> %s" %
                      (want_hash.lower(), expected_file))
                sys.stdout.flush()
        except BaseException as exc:
            # Publication is already committed: never roll back here; report
            # the exact retained path and let the outer finally close handles.
            if committed:
                try:
                    print("ERROR: staging: post-commit failure; published DLL "
                          "retained at %s: %s" % (expected_file, exc),
                          file=sys.stderr)
                    try:
                        sys.stderr.flush()
                    except BaseException:
                        pass
                except BaseException:
                    pass
            raise
        return want_hash.lower()
    except BaseException:
        raise
    finally:
        # Runs for SystemExit, Exception, KeyboardInterrupt and any other
        # BaseException; exact-handle cleanup until publication is committed.
        # Cleanup delete/close, arm release and artifact-state reporting are
        # guarded against cooperative interruption; all remaining handles are
        # closed inside the same deferral scope.
        try:
            with block_sigint():
                if hooks and hooks.get("during_teardown"):
                    hooks["during_teardown"](handles)
                held = tracker["handle"]
                if not committed and held is not None and held != INVALID_HANDLE:
                    fallback = dll_name if tracker["published"] else (
                        tracker["temp_name"] or "temp file")
                    target_name = artifact_name_from_handle(held, fallback)
                    ok, err = _delete_handle(held)
                    closed = k32.CloseHandle(held)
                    tracker["handle"] = None
                    if not ok:
                        print("ERROR: staging: cleanup failed for %s: %s; "
                              "artifact may remain" %
                              (target_name, err), file=sys.stderr)
                    elif not closed:
                        print("ERROR: staging: cleanup close failed for %s: %s; "
                              "artifact may remain" %
                              (target_name,
                               ctypes.WinError(ctypes.get_last_error())),
                              file=sys.stderr)
                elif held is not None and held != INVALID_HANDLE:
                    close_handle(held)
                    tracker["handle"] = None
                for h in reversed(handles):
                    close_handle(h)
        except BaseException as exc:
            if committed and expected_file:
                try:
                    print("ERROR: staging: post-commit teardown failure; "
                          "published DLL retained at %s: %s" %
                          (expected_file, exc), file=sys.stderr)
                    try:
                        sys.stderr.flush()
                    except BaseException:
                        pass
                except BaseException:
                    pass
            raise


def main(argv):
    if len(argv) < 2:
        fail("usage: check-stage-target.py check|stage ...")
    mode = argv[1]
    if mode == "check":
        if len(argv) != 4:
            fail("usage: check-stage-target.py check <isolated-root> <live-root>")
        _, _, dest = validate_paths(argv[2], argv[3])
        print("STAGE_TARGET_OK " + dest)
        return 0
    if mode == "stage":
        if len(argv) != 7:
            fail("usage: check-stage-target.py stage <isolated-root> <live-root> "
                 "<source-dll> <dll-name> <want-sha256>")
        stage_install(argv[2], argv[3], argv[4], argv[5], argv[6])
        return 0
    fail("unknown mode: " + mode)


if __name__ == "__main__":
    sys.exit(main(sys.argv))
