#!/usr/bin/env python3
"""Offline developer packager. Importing this module has no process/file effects.

API: package_bundle(output_dir) -> retained Path; main(argv=None) -> exit code.
The parent owns validation; this program never runs a qualification executable.
"""

import argparse
import contextlib
import gzip
import hashlib
import io
import json
import os
from pathlib import Path, PurePosixPath
import re
import selectors
import shutil
import signal
import stat
import struct
import subprocess
import sys
import tarfile
import tempfile
import threading
import time


METADATA = 256 << 10
MEMBER = 32 << 20
BUNDLE = 64 << 20
OUTPUT_LIMIT = 64 << 10
MIN_FREE = 2 << 30
FORMAT = "ygg.destination-qualification.v1"
SOURCE_FORMAT = "ygg.destination-qualification-source.v1"
FIXTURES = (
    "admission", "receive-typescript", "stage-python", "reject-header",
    "reject-grant", "retain-truncated", "retain-trailing", "refuse-replay",
)
NAMES = tuple(sorted(("README.md", "THIRD_PARTY_NOTICES.md", "GO_LICENSE.txt",
                      "SOURCE.json", "qualify-linux-amd64", "qualify-linux-arm64")))
ARCHIVE = "ygg-destination-qualification-linux.tar.gz"
LINK_BLOCK = (
    "[Destination contract](../../docs/architecture/handoff-destination.md) ·\n"
    "[Btrfs candidate](../../docs/architecture/handoff-btrfs.md) ·\n"
    "[Qualification plan](../../docs/plans/destination-native-qualification.md)\n"
)


class Refused(Exception):
    """Bounded, path-free error suitable for the CLI."""


def require(condition, message):
    if not condition:
        raise Refused(message)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def json_bytes(value):
    return (json.dumps(value, sort_keys=True, separators=(",", ":"),
                       ensure_ascii=True) + "\n").encode("ascii")


def strict_json(data):
    require(len(data) <= METADATA, "metadata limit")

    def pairs(items):
        result = {}
        for key, value in items:
            require(key not in result, "duplicate JSON key")
            result[key] = value
        return result

    try:
        return json.loads(data, object_pairs_hook=pairs,
                          parse_constant=lambda _: require(False, "JSON constant"))
    except (ValueError, UnicodeError, RecursionError) as exc:
        raise Refused("invalid JSON") from exc


def keys(value, expected):
    require(type(value) is dict and set(value) == set(expected), "object keys")


def safe_relative(name):
    if not isinstance(name, str) or not 0 < len(name) <= 4096:
        return False
    for part in name.split("/"):
        if (not re.fullmatch(r"[A-Za-z0-9._-]+", part)
                or part in (".", "..") or part.endswith(".")):
            return False
        base = part.split(".")[0].upper()
        if base in ("CON", "PRN", "AUX", "NUL") or re.fullmatch(r"(?:COM|LPT)[0-9]", base):
            return False
    return True


def validate_source(data):
    source = strict_json(data)
    keys(source, ("format", "source_snapshot", "compiler", "inputs"))
    keys(source["source_snapshot"], ("commit", "uncommitted"))
    require(source["format"] == SOURCE_FORMAT, "source format")
    require(isinstance(source["source_snapshot"]["commit"], str)
            and re.fullmatch(r"[0-9a-f]{40}", source["source_snapshot"]["commit"])
            and source["source_snapshot"]["uncommitted"] is True, "WIP source identity")
    compiler = source["compiler"]
    require(isinstance(compiler, str) and len(compiler) <= 256
            and re.fullmatch(r"go version [!-~]+ [a-z0-9]+/[a-z0-9]+", compiler),
            "compiler identity")
    inputs = source["inputs"]
    require(type(inputs) is list and 0 < len(inputs) <= 256, "source count")
    previous = ""
    for item in inputs:
        keys(item, ("path", "size", "sha256"))
        require(safe_relative(item["path"]) and item["path"] > previous, "source order/path")
        require(type(item["size"]) is int and item["size"] >= 0, "source size")
        require(isinstance(item["sha256"], str)
                and re.fullmatch(r"[0-9a-f]{64}", item["sha256"]), "source hash")
        previous = item["path"]
    return source


def validate_elf(data, arch):
    require(64 <= len(data) <= MEMBER and data[:7] == b"\x7fELF\x02\x01\x01", "ELF identity")
    kind, machine, version = struct.unpack_from("<HHI", data, 16)
    require(arch in ("amd64", "arm64") and machine == {"amd64": 62, "arm64": 183}[arch]
            and kind in (2, 3) and version == 1, "ELF target/type")
    offset = struct.unpack_from("<Q", data, 32)[0]
    header, entry, count = struct.unpack_from("<HHH", data, 52)
    require(header == 64 and entry == 56 and 0 < count <= 128
            and 64 <= offset <= len(data) and count * entry <= len(data) - offset,
            "ELF program table")
    load = False
    for i in range(count):
        ptype, _, start, _, _, size, _, _ = struct.unpack_from("<IIQQQQQQ", data, offset + i * entry)
        require(ptype not in (2, 3) and start <= len(data) and size <= len(data) - start,
                "ELF dynamic/interpreter/segment")
        load |= ptype == 1
    require(load, "ELF missing load segment")


def fixtures_from_types(data):
    text = data.decode("utf-8")
    matches = re.findall(r"var\s+fixtureIDs\s*=\s*\[\]string\s*\{([^}]+)\}", text)
    require(len(matches) == 1, "fixture declaration")
    body = matches[0]
    ids = tuple(re.findall(r'"([a-z-]+)"', body))
    require(ids == FIXTURES and not re.sub(r'"[a-z-]+"|[\s,]', "", body), "fixture list changed")
    require(re.search(r'const\s+bundleFormat\s*=\s*"' + re.escape(FORMAT) + '"', text), "bundle format changed")
    return list(ids)


def packaged_readme(data):
    text = data.decode("utf-8")
    require(text.endswith("\n" + LINK_BLOCK), "README final link block changed")
    text = text[:-len(LINK_BLOCK)]
    text += ("Repository source references (not bundled):\n\n"
             "`docs/architecture/handoff-destination.md`\n\n"
             "`docs/architecture/handoff-btrfs.md`\n\n"
             "`docs/plans/destination-native-qualification.md`\n")
    return text.encode("utf-8")


def make_manifest(members, fixtures):
    require(set(members) == set(NAMES) and tuple(fixtures) == FIXTURES, "member/fixture set")
    validate_source(members["SOURCE.json"])
    for arch in ("amd64", "arm64"):
        validate_elf(members["qualify-linux-" + arch], arch)
    require(all(len(data) <= MEMBER for data in members.values())
            and sum(map(len, members.values())) <= BUNDLE, "bundle size")
    result = json_bytes({
        "format": FORMAT, "source_digest": digest(members["SOURCE.json"]),
        "fixtures": fixtures, "coordinator_enabled": False,
        "members": [{"name": name, "size": len(members[name]),
                     "sha256": digest(members[name]),
                     "executable": name.startswith("qualify-linux-")} for name in NAMES],
    })
    require(len(result) <= METADATA and sum(map(len, members.values())) + len(result) <= BUNDLE,
            "manifest/bundle size")
    return result


def validate_members(members):
    require(set(members) == set(NAMES) | {"manifest.json"}, "exact bundle membership")
    manifest = strict_json(members["manifest.json"])
    keys(manifest, ("format", "source_digest", "fixtures", "coordinator_enabled", "members"))
    require(manifest["coordinator_enabled"] is False, "coordinator enabled")
    expected = make_manifest({name: members[name] for name in NAMES}, list(FIXTURES))
    require(manifest == strict_json(expected), "manifest mismatch")
    # Equality alone would accept bools as integers in Python.
    require(type(manifest["members"]) is list, "member list")
    for entry in manifest["members"]:
        require(type(entry["size"]) is int and type(entry["executable"]) is bool, "member types")


def write_archive(fileobj, members):
    validate_members(members)
    with gzip.GzipFile(fileobj=fileobj, mode="wb", filename="", mtime=0) as zipped:
        with tarfile.open(fileobj=zipped, mode="w", format=tarfile.USTAR_FORMAT) as archive:
            for name in sorted(members):
                info = tarfile.TarInfo(name)
                info.size = len(members[name])
                info.mode = 0o700 if name.startswith("qualify-linux-") else 0o600
                archive.addfile(info, io.BytesIO(members[name]))


def validate_archive(fileobj, expected):
    seen = {}
    total = 0
    offset = 0
    with tarfile.open(fileobj=fileobj, mode="r|gz") as archive:
        for entry in archive:
            require(entry.name in expected and entry.name not in seen
                    and PurePosixPath(entry.name).name == entry.name
                    and entry.type == tarfile.REGTYPE and not entry.linkname
                    and not entry.pax_headers and entry.uid == entry.gid == 0
                    and not entry.uname and not entry.gname
                    and entry.offset == offset and entry.offset_data == offset + 512,
                    "unsafe archive member")
            mode = 0o700 if entry.name.startswith("qualify-linux-") else 0o600
            require(entry.mode == mode and 0 <= entry.size <= MEMBER
                    and entry.size == len(expected[entry.name]), "archive member metadata")
            total += entry.size
            offset += 512 + ((entry.size + 511) // 512) * 512
            require(total <= BUNDLE, "archive size")
            stream = archive.extractfile(entry)
            require(stream is not None, "archive stream")
            with stream:
                data = stream.read(entry.size + 1)
            require(data == expected[entry.name], "archive hash/bytes")
            seen[entry.name] = data
    validate_members(seen)


def checked_directory(path, private=False):
    path = Path(path)
    require(path.is_absolute() and str(path) == os.path.normpath(str(path)), "absolute directory required")
    for part in reversed((path, *path.parents)):
        st = part.lstat()
        require(stat.S_ISDIR(st.st_mode) and st.st_uid in (0, os.geteuid())
                and not st.st_mode & 0o7022, "unsafe directory ancestry")
    if private:
        st = path.lstat()
        require(st.st_uid == os.geteuid() and stat.S_IMODE(st.st_mode) == 0o700, "private directory required")
    return path


def selected_toolchain_directory(path):
    """Existing active package-manager compiler is a caller trust input.

    Its ancestors can be group-managed (unlike source/output/operator roots).
    Never modify their permissions or treat this as compiler authenticity proof.
    """
    path = Path(path)
    st = path.lstat()
    require(path.is_absolute() and str(path) == os.path.normpath(str(path))
            and path.resolve(strict=True) == path and stat.S_ISDIR(st.st_mode)
            and st.st_uid in (0, os.geteuid()) and not st.st_mode & 0o7002,
            "selected existing toolchain unavailable")
    return path


def read_regular(path, limit):
    # O_NOFOLLOW plus before/after identity checks reject replacement and links.
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as stream:
        before = os.fstat(stream.fileno())
        require(stat.S_ISREG(before.st_mode) and before.st_nlink == 1
                and 0 <= before.st_size <= limit, "unsafe/oversized input")
        data = stream.read(limit + 1)
        after = os.fstat(stream.fileno())
        require(file_stamp(before) == file_stamp(after)
                and file_stamp(path.lstat()) == file_stamp(after) and len(data) == before.st_size,
                "input changed")
        return data


def file_stamp(st):
    # Reads may update atime; all identity/content-affecting metadata is pinned.
    return (st.st_dev, st.st_ino, st.st_mode, st.st_nlink, st.st_uid, st.st_gid,
            st.st_size, st.st_mtime_ns, st.st_ctime_ns)


@contextlib.contextmanager
def cleanup_signals_blocked():
    previous = signal.pthread_sigmask(signal.SIG_BLOCK,
                                      {signal.SIGINT, signal.SIGTERM, signal.SIGHUP})
    try:
        yield
    finally:
        signal.pthread_sigmask(signal.SIG_SETMASK, previous)


def write_new(path, data, executable=False):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                 0o700 if executable else 0o600)
    with os.fdopen(fd, "wb") as stream:
        stream.write(data)


class Runner:
    """Bounded merged output; keep leader unreaped until its group is stopped."""

    def __init__(self):
        self.groups_stopped = True

    def run(self, args, *, cwd, env, timeout=120):
        proc = None
        output = bytearray()
        deadline = time.monotonic() + timeout
        try:
            # Deliver a pending signal only after the owned process is registered.
            blocked = signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGINT, signal.SIGTERM, signal.SIGHUP})
            try:
                proc = subprocess.Popen(args, cwd=cwd, env=env, stdin=subprocess.DEVNULL,
                                        stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                        start_new_session=True, close_fds=True)
                self.groups_stopped = False
            finally:
                signal.pthread_sigmask(signal.SIG_SETMASK, blocked)
            with selectors.DefaultSelector() as selector:
                os.set_blocking(proc.stdout.fileno(), False)
                selector.register(proc.stdout, selectors.EVENT_READ)
                while selector.get_map():
                    require(time.monotonic() < deadline, "child timeout")
                    for key, _ in selector.select(min(0.1, max(0, deadline - time.monotonic()))):
                        chunk = os.read(key.fd, min(8192, OUTPUT_LIMIT + 1 - len(output)))
                        if not chunk:
                            selector.unregister(key.fileobj)
                        else:
                            require(len(output) + len(chunk) <= OUTPUT_LIMIT, "child output limit")
                            output.extend(chunk)
                while os.waitid(os.P_PID, proc.pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is None:
                    require(time.monotonic() < deadline, "child timeout")
                    time.sleep(0.02)
        finally:
            if proc is not None:
                original_error = sys.exc_info()[0]
                # Never poll()/wait() before group termination: no recycled PGID.
                with cleanup_signals_blocked():
                    try:
                        for sig in (signal.SIGTERM, signal.SIGKILL):
                            try:
                                os.killpg(proc.pid, sig)
                            except ProcessLookupError:
                                pass
                            if sig == signal.SIGTERM:
                                time.sleep(0.1)
                        deadline = time.monotonic() + 5
                        try:
                            while not group_stopped(proc.pid):
                                require(time.monotonic() < deadline, "child group stop unconfirmed")
                                time.sleep(0.02)
                        finally:
                            proc.wait(timeout=5)
                        self.groups_stopped = True
                    except Exception:
                        print("owned child group stop/reap unconfirmed; scratch must be retained", file=sys.stderr)
                        if original_error is None:
                            raise
                    finally:
                        proc.stdout.close()
        require(proc.returncode == 0, "child failed (output withheld; may contain private paths)")
        return bytes(output)


def group_stopped(pgid):
    # A killed compiler may have compiler/linker descendants. Keep the zombie
    # leader pinned until every remaining group member is dead, not merely until
    # killpg returned. Never signal a group after reaping its leader.
    with os.scandir("/proc") as entries:
        count = 0
        for entry in entries:
            count += 1
            require(count <= 65536, "process inspection limit")
            if not entry.name.isdecimal():
                continue
            try:
                with open(entry.path + "/stat", "rb") as stream:
                    data = stream.read(8193)
            except FileNotFoundError:
                continue
            require(len(data) <= 8192, "process metadata limit")
            fields = data[data.rfind(b")") + 2:].split()
            require(len(fields) >= 3, "process metadata unavailable")
            if int(fields[2]) == pgid and fields[0] not in (b"Z", b"X", b"x"):
                return False
    return True


def verify_disk(path, runner, env):
    checked_directory(path)
    require(not any(path == forbidden or forbidden in path.parents
                    for forbidden in (Path("/tmp"), Path("/dev/shm"))), "bulk temporary location refused")
    kind = runner.run(["stat", "-f", "-c", "%T", "--", str(path)], cwd=path, env=env).strip()
    require(kind in (b"ext2/ext3", b"ext4", b"xfs", b"btrfs", b"zfs", b"f2fs"),
            "unverified disk filesystem (memory/unknown backing refused)")
    require(shutil.disk_usage(path).free >= MIN_FREE, "less than 2 GiB free")


def source_inputs(root):
    names = {"go.mod", "go.sum", "THIRD_PARTY_NOTICES.md",
             "tools/destination-qualify/package.py", "tools/destination-qualify/README.md",
             "internal/handoff/coordinator/execute.go", "internal/handoff/coordinator/types.go"}
    for directory in ("internal/handoff", "internal/handoff/destination", "internal/handoff/transfer",
                      "internal/strictjson", "tools/destination-qualify"):
        checked_directory(root / directory)
        found = list((root / directory).glob("*.go"))
        require(bool(found), "missing source domain")
        names.update(p.relative_to(root).as_posix() for p in found)
    require(len(names) <= 256, "source count")
    records, contents = [], {}
    for name in sorted(names):
        require(safe_relative(name), "source path")
        checked_directory((root / name).parent)
        data = read_regular(root / name, MEMBER)
        if name in ("tools/destination-qualify/types.go", "tools/destination-qualify/README.md",
                    "THIRD_PARTY_NOTICES.md"):
            contents[name] = data
        records.append({"path": name, "size": len(data), "sha256": digest(data)})
    return records, contents


def git_identity(root, runner, env):
    command = ["git", "--no-optional-locks", "-c", "core.fsmonitor=false",
               "-c", "core.untrackedCache=false", "-C", str(root)]
    commit = runner.run(command + ["rev-parse", "--verify", "HEAD"],
                        cwd=root, env=env).decode("ascii").strip()
    require(re.fullmatch(r"[0-9a-f]{40}", commit), "Git HEAD identity")
    status = runner.run(command + ["status", "--porcelain=v1", "--untracked-files=normal",
                                   "--ignore-submodules=all"], cwd=root, env=env)
    require(bool(status.strip()), "selected source must be uncommitted WIP")
    return {"commit": commit, "uncommitted": True}


def remove_owned(path, identity):
    st = path.lstat()
    require((st.st_dev, st.st_ino) == identity and stat.S_ISDIR(st.st_mode)
            and st.st_uid == os.geteuid(), "cleanup identity changed")
    require(shutil.rmtree.avoids_symlink_attacks, "descriptor-safe cleanup unavailable")
    shutil.rmtree(path)


def package_bundle(output_dir, *, runner=None, root=None, environ=None):
    """Main-thread API; guard the entire operation and restore caller handlers.

    SIGINT/SIGTERM/SIGHUP raise SystemExit(128 + signal) after owned cleanup.
    Worker-thread calls are refused before any operation or handler change.
    """
    require(threading.current_thread() is threading.main_thread(),
            "package_bundle requires the main thread for signal cleanup")
    previous = {sig: signal.getsignal(sig)
                for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP)}

    def interrupted(number, _frame):
        # A second catchable signal must not interrupt child reaping/cleanup.
        for sig in previous:
            signal.signal(sig, signal.SIG_IGN)
        raise SystemExit(128 + number)

    try:
        with cleanup_signals_blocked():
            for sig in previous:
                signal.signal(sig, interrupted)
        return _package_bundle(output_dir, runner=runner, root=root, environ=environ)
    finally:
        with cleanup_signals_blocked():
            for sig, handler in previous.items():
                signal.signal(sig, handler)


def _package_bundle(output_dir, *, runner=None, root=None, environ=None):
    """Build sequentially using existing caches. Return only after scratch cleanup."""
    runner = Runner() if runner is None else runner
    require(sys.platform == "linux", "Linux packaging host required")
    original = dict(os.environ if environ is None else environ)
    root = Path(__file__).resolve().parents[2] if root is None else Path(root)
    checked_directory(root)
    output = checked_directory(output_dir, private=True)
    home = checked_directory(original.get("HOME", ""))
    cache = checked_directory(original.get("XDG_CACHE_HOME") or home / ".cache")
    # Construct, rather than inherit, the tool environment: no GOFLAGS, wrappers,
    # Git configuration, per-user Go config, cgo, workspace or network fallbacks.
    env = {"PATH": original.get("PATH", os.defpath), "LANG": "C", "LC_ALL": "C",
           "GOTOOLCHAIN": "local", "GOENV": "off", "GOWORK": "off",
           "GOPROXY": "off", "GOSUMDB": "off", "GONOPROXY": "none",
           "GONOSUMDB": "none", "GOVCS": "*:off", "CGO_ENABLED": "0",
           "GOTELEMETRY": "off",
           "GOFLAGS": "-mod=readonly -buildvcs=false -p=2", "GOMAXPROCS": "2",
           "GIT_OPTIONAL_LOCKS": "0", "GIT_CONFIG_NOSYSTEM": "1",
           "GIT_CONFIG_GLOBAL": os.devnull, "GIT_TERMINAL_PROMPT": "0"}
    verify_disk(output, runner, env)
    verify_disk(cache, runner, env)
    runs = cache / "agent-test-runs"
    if not runs.exists():
        runs.mkdir(mode=0o700)
    # This is an existing shared cache parent, not an owned run. Safe owner-only
    # writes suffice; never chmod an operator's pre-existing cache directory.
    checked_directory(runs)
    verify_disk(runs, runner, env)
    scratch = retained = None
    scratch_id = retained_id = None
    published = False
    try:
        with cleanup_signals_blocked():
            scratch = Path(tempfile.mkdtemp(prefix="destination-package-", dir=runs))
            st = scratch.lstat()
            scratch_id = (st.st_dev, st.st_ino)
        for name in ("tmp", "home", "config", "cache"):
            (scratch / name).mkdir(mode=0o700)
        env.update({"TMPDIR": str(scratch / "tmp"), "GOTMPDIR": str(scratch / "tmp"),
                    "HOME": str(scratch / "home"), "XDG_CONFIG_HOME": str(scratch / "config"),
                    "XDG_CACHE_HOME": str(scratch / "cache"), "GOOS": "linux", "GOARCH": "amd64",
                    "GOAMD64": "v1", "GOARM64": "v8.0"})
        gocache = checked_directory(original.get("GOCACHE") or cache / "go-build")
        gopath = checked_directory(original.get("GOPATH") or home / "go")
        modcache = checked_directory(original.get("GOMODCACHE") or gopath / "pkg/mod")
        for location in (gocache, gopath, modcache):
            verify_disk(location, runner, env)
        env.update({"GOCACHE": str(gocache), "GOPATH": str(gopath), "GOMODCACHE": str(modcache)})
        active = shutil.which("go", path=env["PATH"])
        require(active is not None, "existing Go compiler required")
        # A package-manager launcher can differ from the actual GOROOT binary.
        # Query only the already-active local compiler, then pin its native path.
        active_root = runner.run([str(Path(active).resolve(strict=True)), "env", "GOROOT"],
                                 cwd=root, env=env).decode("utf-8").strip()
        goroot = selected_toolchain_directory(active_root)
        go = (goroot / "bin/go").resolve(strict=True)
        require(go == goroot / "bin/go" and go.is_file() and os.access(go, os.X_OK), "active GOROOT/bin/go required")
        env["GOROOT"] = str(goroot)
        compiler = runner.run([str(go), "version"], cwd=root, env=env).decode("ascii").strip()
        records, contents = source_inputs(root)
        fixtures = fixtures_from_types(contents["tools/destination-qualify/types.go"])
        snapshot = git_identity(root, runner, env)
        source = json_bytes({"format": SOURCE_FORMAT, "source_snapshot": snapshot,
                             "compiler": compiler, "inputs": records})
        validate_source(source)
        source_hash = digest(source)
        # Some existing package-manager distributions keep the Go license one
        # level above libexec/GOROOT. Never download or fabricate missing notices.
        license_path = next((p for p in (goroot / "LICENSE", goroot.parent / "LICENSE")
                             if p.exists()), None)
        require(license_path is not None, "existing Go distribution license missing")
        license_data = read_regular(license_path, METADATA)
        require(b"The Go Authors" in license_data and b"Redistribution and use" in license_data,
                "selected Go distribution license unrecognized")
        members = {"SOURCE.json": source,
                   "README.md": packaged_readme(contents["tools/destination-qualify/README.md"]),
                   "THIRD_PARTY_NOTICES.md": contents["THIRD_PARTY_NOTICES.md"],
                   "GO_LICENSE.txt": license_data}
        for arch in ("amd64", "arm64"):
            require(source_inputs(root)[0] == records, "source changed before build")
            name = "qualify-linux-" + arch
            env["GOARCH"] = arch
            runner.run([str(go), "build", "-trimpath", "-ldflags",
                        "-X main.expectedSourceDigest=" + source_hash,
                        "-o", str(scratch / name), "./tools/destination-qualify"],
                       cwd=root, env=env, timeout=240)
            require(source_inputs(root)[0] == records and git_identity(root, runner, env) == snapshot,
                    "source changed after build")
            members[name] = read_regular(scratch / name, MEMBER)
            validate_elf(members[name], arch)
        require(read_regular(license_path, METADATA) == license_data, "Go license changed")
        members["manifest.json"] = make_manifest(members, fixtures)
        validate_members(members)
        with cleanup_signals_blocked():
            retained = Path(tempfile.mkdtemp(prefix="destination-qualification-", dir=output))
            st = retained.lstat()
            retained_id = (st.st_dev, st.st_ino)
        bundle = retained / "bundle"
        bundle.mkdir(mode=0o700)
        for name, data in members.items():
            write_new(bundle / name, data, name.startswith("qualify-linux-"))
        archive_path = retained / ARCHIVE
        fd = os.open(archive_path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
        with os.fdopen(fd, "wb") as stream:
            write_archive(stream, members)
        archive_data = read_regular(archive_path, BUNDLE + (1 << 20))
        validate_archive(io.BytesIO(archive_data), members)
        archive_hash = digest(archive_data)
        write_new(retained / "SHA256SUMS", (archive_hash + "  " + ARCHIVE + "\n").encode("ascii"))
        receipt = json_bytes({"format": "ygg.destination-qualification-build.v1",
                              "compiler": compiler, "source_digest": source_hash,
                              "source_snapshot": snapshot,
                              "artifact": {"name": ARCHIVE, "size": len(archive_data), "sha256": archive_hash}})
        require(len(receipt) <= OUTPUT_LIMIT, "build receipt limit")
        write_new(retained / "BUILD.json", receipt)
        # Review deliverables outside scratch before deleting any build inputs.
        require({p.name for p in retained.iterdir()} == {"bundle", ARCHIVE, "SHA256SUMS", "BUILD.json"},
                "retained output set")
        require({p.name for p in bundle.iterdir()} == set(members), "bundle output set")
        for name, data in members.items():
            path = bundle / name
            require(read_regular(path, MEMBER) == data and stat.S_IMODE(path.lstat().st_mode)
                    == (0o700 if name.startswith("qualify-linux-") else 0o600), "retained member mismatch")
        require(read_regular(retained / "BUILD.json", OUTPUT_LIMIT) == receipt
                and read_regular(retained / "SHA256SUMS", OUTPUT_LIMIT)
                == (archive_hash + "  " + ARCHIVE + "\n").encode("ascii"), "sidecar mismatch")
        require(digest(read_regular(archive_path, BUNDLE + (1 << 20))) == archive_hash,
                "retained archive changed")
        for name in (ARCHIVE, "SHA256SUMS", "BUILD.json"):
            require(stat.S_IMODE((retained / name).lstat().st_mode) == 0o600, "sidecar/archive mode")
        require(source_inputs(root)[0] == records and git_identity(root, runner, env) == snapshot,
                "source changed before publication")
        # Publication is the successful return, after scratch has been removed.
        with cleanup_signals_blocked():
            require(runner.groups_stopped, "owned child groups must stop before publication cleanup")
            remove_owned(scratch, scratch_id)
            scratch = None
            published = True
        return retained
    finally:
        failures = []
        if sys.exc_info()[0] is not None:
            published = False
        with cleanup_signals_blocked():
            for path, identity in ((scratch, scratch_id), (retained if not published else None, retained_id)):
                if path is not None:
                    if not runner.groups_stopped:
                        failures.append(path)
                        continue
                    try:
                        remove_owned(path, identity)
                    except Exception:
                        failures.append(path)
            if failures:
                # Only diagnostics may disclose local retained locations, never metadata.
                print("cleanup incomplete; inspect exact owned directories: " +
                      ", ".join(str(path) for path in failures), file=sys.stderr)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output-dir", required=True,
                        help="existing absolute private disk-backed parent (mode 0700)")
    args = parser.parse_args(argv)

    try:
        path = package_bundle(args.output_dir)
        print(path)
        return 0
    except (Refused, OSError, ValueError, UnicodeError, tarfile.TarError, subprocess.TimeoutExpired):
        print("packaging refused; no published output (private command output withheld)", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
