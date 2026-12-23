"""Parent-run synthetic tests. No Go, Git, stat subprocess or native probes.

Run with an explicitly selected private disk-backed TMPDIR; no /tmp fallback.
"""

import copy
import contextlib
import importlib.util
import io
import os
from pathlib import Path
import stat
import struct
import tarfile
import tempfile
import unittest
from unittest import mock


SPEC = importlib.util.spec_from_file_location("destination_package", Path(__file__).with_name("package.py"))
pkg = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(pkg)


def elf(arch="amd64", ptype=1):
    data = bytearray(120)
    data[:7] = b"\x7fELF\x02\x01\x01"
    struct.pack_into("<HHI", data, 16, 2, {"amd64": 62, "arm64": 183}[arch], 1)
    struct.pack_into("<Q", data, 32, 64)
    struct.pack_into("<HHH", data, 52, 64, 56, 1)
    struct.pack_into("<IIQQQQQQ", data, 64, ptype, 5, 0, 0, 0, 120, 120, 4096)
    return bytes(data)


def source():
    return {"format": pkg.SOURCE_FORMAT,
            "source_snapshot": {"commit": "a" * 40, "uncommitted": True},
            "compiler": "go version go1.26.0 linux/amd64",
            "inputs": [{"path": "go.mod", "size": 1, "sha256": "b" * 64}]}


def members():
    result = {"SOURCE.json": pkg.json_bytes(source()), "README.md": b"operator contract\n",
              "THIRD_PARTY_NOTICES.md": b"notices\n", "GO_LICENSE.txt": b"license\n",
              "qualify-linux-amd64": elf(), "qualify-linux-arm64": elf("arm64")}
    result["manifest.json"] = pkg.make_manifest(result, list(pkg.FIXTURES))
    return result


@contextlib.contextmanager
def fake_signals():
    previous = {sig: object() for sig in (pkg.signal.SIGINT, pkg.signal.SIGTERM, pkg.signal.SIGHUP)}
    active = dict(previous)

    def replace(number, handler):
        old = active[number]
        active[number] = handler
        return old

    with mock.patch.object(pkg.signal, "getsignal", side_effect=active.__getitem__), \
            mock.patch.object(pkg.signal, "signal", side_effect=replace), \
            mock.patch.object(pkg.signal, "pthread_sigmask", return_value=set()):
        yield active, previous


class MemoryTests(unittest.TestCase):
    def test_api_restores_handlers_on_success_and_failure(self):
        for error in (None, pkg.Refused("synthetic failure")):
            with self.subTest(error=error), fake_signals() as (active, previous):
                def operation(*args, **kwargs):
                    self.assertTrue(all(callable(handler) for handler in active.values()))
                    if error is not None:
                        raise error
                    return Path("/synthetic/retained")

                with mock.patch.object(pkg, "_package_bundle", side_effect=operation):
                    if error is None:
                        self.assertEqual(pkg.package_bundle("/synthetic"), Path("/synthetic/retained"))
                    else:
                        with self.assertRaises(pkg.Refused):
                            pkg.package_bundle("/synthetic")
                self.assertEqual(active, previous)

    def test_api_guards_initial_operation_for_all_signals(self):
        for number in (pkg.signal.SIGINT, pkg.signal.SIGTERM, pkg.signal.SIGHUP):
            with self.subTest(number=number), fake_signals() as (active, previous):
                def operation(*args, **kwargs):
                    active[number](number, None)

                with mock.patch.object(pkg, "_package_bundle", side_effect=operation):
                    with self.assertRaises(SystemExit) as caught:
                        pkg.package_bundle("/synthetic")
                self.assertEqual(caught.exception.code, 128 + number)
                self.assertEqual(active, previous)

    def test_api_refuses_worker_thread_before_operation(self):
        with mock.patch.object(pkg.threading, "current_thread", return_value=object()), \
                mock.patch.object(pkg, "_package_bundle") as operation, \
                mock.patch.object(pkg.signal, "signal") as install:
            with self.assertRaisesRegex(pkg.Refused, "main thread"):
                pkg.package_bundle("/synthetic")
        operation.assert_not_called()
        install.assert_not_called()

    def test_signal_stops_owned_runner_before_deletion_and_never_signals_after_wait(self):
        events = []
        proc = mock.Mock(pid=12345, returncode=0)
        proc.stdout.fileno.return_value = 100
        selector = mock.MagicMock()
        selector.__enter__.return_value = selector
        selector.get_map.return_value = {100: True}
        runner = pkg.Runner()

        def reaped(**kwargs):
            events.append("wait")

        def stopped(pgid):
            self.assertEqual(pgid, proc.pid)
            events.append("last_child_stop")
            return True

        def kill(pgid, number):
            self.assertEqual(pgid, proc.pid)
            self.assertNotIn("wait", events)
            events.append(number)

        def operation(*args, **kwargs):
            try:
                runner.run(["inert"], cwd=Path("/synthetic"), env={})
            finally:
                self.assertTrue(runner.groups_stopped)
                events.append("delete")

        proc.wait.side_effect = reaped
        with fake_signals() as (active, previous), \
                mock.patch.object(pkg, "_package_bundle", side_effect=operation), \
                mock.patch.object(pkg.subprocess, "Popen", return_value=proc), \
                mock.patch.object(pkg.selectors, "DefaultSelector", return_value=selector), \
                mock.patch.object(pkg.os, "set_blocking"), \
                mock.patch.object(pkg.os, "killpg", side_effect=kill), \
                mock.patch.object(pkg, "group_stopped", side_effect=stopped), \
                mock.patch.object(pkg.time, "sleep"):
            selector.select.side_effect = lambda _: active[pkg.signal.SIGTERM](pkg.signal.SIGTERM, None)
            with self.assertRaises(SystemExit) as caught:
                pkg.package_bundle("/synthetic")
            self.assertEqual(caught.exception.code, 128 + pkg.signal.SIGTERM)
            self.assertEqual(active, previous)
        self.assertEqual(events, [pkg.signal.SIGTERM, pkg.signal.SIGKILL, "last_child_stop", "wait", "delete"])
        proc.wait.assert_called_once_with(timeout=5)

    def test_exact_schema_and_manifest(self):
        data = members()
        pkg.validate_members(data)
        manifest = pkg.strict_json(data["manifest.json"])
        self.assertEqual(set(manifest), {"format", "source_digest", "fixtures", "coordinator_enabled", "members"})
        self.assertEqual([m["name"] for m in manifest["members"]], sorted(pkg.NAMES))
        self.assertEqual(manifest["source_digest"], pkg.digest(data["SOURCE.json"]))
        for key, value in (("coordinator_enabled", True), ("extra", 1), ("fixtures", [])):
            changed = copy.deepcopy(manifest)
            changed[key] = value
            with self.subTest(key=key), self.assertRaises(pkg.Refused):
                pkg.validate_members({**data, "manifest.json": pkg.json_bytes(changed)})

    def test_source_rejections(self):
        pkg.validate_source(pkg.json_bytes(source()))
        changes = [lambda s: s["source_snapshot"].update(uncommitted=False),
                   lambda s: s.update(compiler="/private/compiler"),
                   lambda s: s["inputs"][0].update(path="../go.mod"),
                   lambda s: s["inputs"][0].update(path="/go.mod"),
                   lambda s: s["inputs"][0].update(path="CON.go"),
                   lambda s: s["inputs"][0].update(size=True),
                   lambda s: s["inputs"].append(s["inputs"][0]),
                   lambda s: s.update(inputs=s["inputs"] * 257),
                   lambda s: s.update(extra=1)]
        for change in changes:
            value = source()
            change(value)
            with self.subTest(value=value), self.assertRaises(pkg.Refused):
                pkg.validate_source(pkg.json_bytes(value))
        with self.assertRaises(pkg.Refused):
            pkg.strict_json(b'{"format":1,"format":2}')
        with self.assertRaises(pkg.Refused):
            pkg.strict_json(b" " * (pkg.METADATA + 1))

    def test_elf(self):
        for arch in ("amd64", "arm64"):
            pkg.validate_elf(elf(arch), arch)
        for data, arch in ((elf(), "arm64"), (elf(ptype=2), "amd64"),
                           (elf(ptype=3), "amd64"), (elf(ptype=4), "amd64"),
                           (elf()[:100], "amd64"), (b"not ELF", "amd64")):
            with self.subTest(arch=arch, data=data[:8]), self.assertRaises(pkg.Refused):
                pkg.validate_elf(data, arch)
        for offset, fmt, value in ((32, "<Q", 1000), (54, "<H", 55),
                                   (56, "<H", 129), (16, "<H", 1), (96, "<Q", 121)):
            data = bytearray(elf())
            struct.pack_into(fmt, data, offset, value)
            with self.subTest(offset=offset), self.assertRaises(pkg.Refused):
                pkg.validate_elf(data, "amd64")

    def test_readme_only_final_block(self):
        operator = "# Contracts\n\nDo not execute during packaging.\n\n"
        result = pkg.packaged_readme((operator + pkg.LINK_BLOCK).encode())
        self.assertTrue(result.startswith(operator.encode()))
        self.assertNotIn(b"](../../", result)
        self.assertIn(b"`docs/architecture/handoff-destination.md`", result)
        with self.assertRaises(pkg.Refused):
            pkg.packaged_readme((operator + pkg.LINK_BLOCK + "unexpected\n").encode())

    def test_fixture_drift(self):
        declaration = ('const bundleFormat="' + pkg.FORMAT + '"\nvar fixtureIDs=[]string{' +
                       ",".join('"' + name + '"' for name in pkg.FIXTURES) + '}')
        self.assertEqual(pkg.fixtures_from_types(declaration.encode()), list(pkg.FIXTURES))
        with self.assertRaises(pkg.Refused):
            pkg.fixtures_from_types(declaration.replace("admission", "invented").encode())

    def test_archive_roundtrip_and_member_hash(self):
        data = members()
        stream = io.BytesIO()
        pkg.write_archive(stream, data)
        pkg.validate_archive(io.BytesIO(stream.getvalue()), data)
        changed = dict(data, **{"README.md": b"changed"})
        with self.assertRaises(pkg.Refused):
            pkg.validate_members(changed)
        with self.assertRaises(pkg.Refused):
            pkg.validate_members({**data, "SHA256SUMS": b"sidecar"})

    def test_unsafe_archives(self):
        for name, kind in (("../README.md", tarfile.REGTYPE), ("/README.md", tarfile.REGTYPE),
                           ("README.md", tarfile.SYMTYPE), ("README.md", tarfile.LNKTYPE),
                           ("README.md", tarfile.DIRTYPE)):
            stream = io.BytesIO()
            with tarfile.open(fileobj=stream, mode="w:gz") as archive:
                entry = tarfile.TarInfo(name)
                entry.type = kind
                entry.mode = 0o600
                archive.addfile(entry)
            with self.subTest(name=name, kind=kind), self.assertRaises(pkg.Refused):
                pkg.validate_archive(io.BytesIO(stream.getvalue()), members())

    def test_disk_probe_injected(self):
        fake = mock.Mock()
        fake.run.return_value = b"tmpfs\n"
        with mock.patch.object(pkg, "checked_directory"), mock.patch.object(pkg.shutil, "disk_usage") as usage:
            usage.return_value.free = pkg.MIN_FREE
            with self.assertRaises(pkg.Refused):
                pkg.verify_disk(Path("/synthetic"), fake, {})
            fake.run.return_value = b"xfs\n"
            pkg.verify_disk(Path("/synthetic"), fake, {})
            usage.return_value.free -= 1
            with self.assertRaises(pkg.Refused):
                pkg.verify_disk(Path("/synthetic"), fake, {})

    def test_git_injected(self):
        fake = mock.Mock()
        fake.run.side_effect = [b"a" * 40 + b"\n", b" M selected.go\n"]
        self.assertEqual(pkg.git_identity(Path("/synthetic"), fake, {}),
                         {"commit": "a" * 40, "uncommitted": True})
        fake.run.side_effect = [b"a" * 40 + b"\n", b""]
        with self.assertRaises(pkg.Refused):
            pkg.git_identity(Path("/synthetic"), fake, {})

    def test_runner_output_overflow_stops_group_before_wait(self):
        proc = mock.Mock(pid=12345, returncode=0)
        proc.stdout.fileno.return_value = 100
        selector = mock.MagicMock()
        selector.__enter__.return_value = selector
        selector.get_map.return_value = {100: True}
        selector.select.return_value = [(mock.Mock(fd=100), None)]
        events = []
        proc.wait.side_effect = lambda **_: events.append("wait")
        runner = pkg.Runner()
        # Every syscall/process interaction is fake, including signals and time.
        with mock.patch.object(pkg.subprocess, "Popen", return_value=proc), \
                mock.patch.object(pkg.selectors, "DefaultSelector", return_value=selector), \
                mock.patch.object(pkg.os, "set_blocking"), \
                mock.patch.object(pkg.os, "read", return_value=b"x" * 8192), \
                mock.patch.object(pkg.os, "killpg", side_effect=lambda pid, sig: events.append(sig)), \
                mock.patch.object(pkg.signal, "pthread_sigmask", return_value=set()), \
                mock.patch.object(pkg, "group_stopped", return_value=True), \
                mock.patch.object(pkg.time, "sleep"):
            with self.assertRaisesRegex(pkg.Refused, "output limit"):
                runner.run(["inert"], cwd=Path("/synthetic"), env={})
        self.assertEqual(events, [pkg.signal.SIGTERM, pkg.signal.SIGKILL, "wait"])
        self.assertTrue(runner.groups_stopped)
        proc.stdout.close.assert_called_once()

    def test_archive_duplicate_rejected(self):
        stream = io.BytesIO()
        with tarfile.open(fileobj=stream, mode="w:gz") as archive:
            for _ in range(2):
                entry = tarfile.TarInfo("README.md")
                entry.mode = 0o600
                entry.size = len(members()["README.md"])
                archive.addfile(entry, io.BytesIO(members()["README.md"]))
        with self.assertRaises(pkg.Refused):
            pkg.validate_archive(io.BytesIO(stream.getvalue()), members())


class PrivateFileTests(unittest.TestCase):
    def setUp(self):
        parent = os.environ.get("TMPDIR")
        if not parent:
            self.fail("parent must select a private disk-backed TMPDIR explicitly")
        parent = Path(parent)
        if not parent.is_absolute() or parent.is_symlink():
            self.fail("TMPDIR must be an absolute real directory")
        if any(parent == p or p in parent.parents for p in (Path("/tmp"), Path("/dev/shm"))):
            self.fail("bulk temporary locations are not allowed")
        st = parent.stat()
        if not stat.S_ISDIR(st.st_mode) or st.st_uid != os.geteuid() or stat.S_IMODE(st.st_mode) != 0o700:
            self.fail("TMPDIR must be parent-owned mode 0700")
        self.temporary = tempfile.TemporaryDirectory(prefix="destination-package-test-", dir=parent)
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)

    def test_exclusive_write_and_exact_cleanup(self):
        owned = self.root / "owned"
        owned.mkdir(mode=0o700)
        sibling = self.root / "keep"
        sibling.mkdir(mode=0o700)
        path = owned / "member"
        pkg.write_new(path, b"original")
        with self.assertRaises(FileExistsError):
            pkg.write_new(path, b"replacement")
        self.assertEqual(pkg.read_regular(path, 8), b"original")
        st = owned.stat()
        with self.assertRaises(pkg.Refused):
            pkg.remove_owned(owned, (st.st_dev, st.st_ino + 1))
        pkg.remove_owned(owned, (st.st_dev, st.st_ino))
        self.assertFalse(owned.exists())
        self.assertTrue(sibling.exists())

    def test_links_refused(self):
        path = self.root / "member"
        pkg.write_new(path, b"safe")
        link = self.root / "symlink"
        link.symlink_to(path)
        with self.assertRaises(OSError):
            pkg.read_regular(link, 8)
        os.link(path, self.root / "hardlink")
        with self.assertRaises(pkg.Refused):
            pkg.read_regular(path, 8)

    def fake_package(self, fail_arch=None, fail_publication=False, changed_source=False,
                     interrupt_at=None, number=None, events=None):
        events = [] if events is None else events
        for name in ("output", "cache", "home", "gopath", "gocache", "modcache", "goroot"):
            (self.root / name).mkdir(mode=0o700)

        (self.root / "cache/agent-test-runs").mkdir(mode=0o755)
        goroot = self.root / "goroot"
        (goroot / "bin").mkdir(mode=0o700)
        go = goroot / "bin/go"
        pkg.write_new(go, b"inert fake compiler", executable=True)
        pkg.write_new(goroot / "LICENSE", b"synthetic The Go Authors Redistribution and use license")
        env = {"HOME": str(self.root / "home"), "XDG_CACHE_HOME": str(self.root / "cache"),
               "GOPATH": str(self.root / "gopath"), "GOCACHE": str(self.root / "gocache"),
               "GOMODCACHE": str(self.root / "modcache"), "PATH": "/synthetic"}
        records = source()["inputs"]
        declaration = ('const bundleFormat="' + pkg.FORMAT + '"\nvar fixtureIDs=[]string{' +
                       ",".join('"' + name + '"' for name in pkg.FIXTURES) + '}')
        contents = {"tools/destination-qualify/types.go": declaration.encode(),
                    "tools/destination-qualify/README.md": ("# Contract\n\n" + pkg.LINK_BLOCK).encode(),
                    "THIRD_PARTY_NOTICES.md": b"synthetic notices"}
        calls = []

        class FakeRunner:
            groups_stopped = True

            def run(fake, args, *, cwd, env, timeout=120):
                self.assertEqual(env["GOTOOLCHAIN"], "local")
                self.assertEqual(env["GOPROXY"], "off")
                self.assertEqual(env["GOSUMDB"], "off")
                self.assertEqual(env["CGO_ENABLED"], "0")
                self.assertEqual(env["GOENV"], "off")
                self.assertEqual(env["GOWORK"], "off")
                self.assertEqual(env["GOFLAGS"], "-mod=readonly -buildvcs=false -p=2")
                if args[0] == "git":
                    return b" M selected.go\n" if "status" in args else b"a" * 40 + b"\n"
                self.assertEqual(args[0], str(go))
                if args[1:]==["env","GOROOT"]:
                    return (str(goroot)+"\n").encode("utf-8")
                if args[1] == "version":
                    return b"go version go1.26.0 linux/amd64\n"
                self.assertEqual(args[1], "build")
                self.assertEqual(timeout, 240)
                self.assertIn("-trimpath", args)
                self.assertTrue(args[args.index("-ldflags") + 1].startswith("-X main.expectedSourceDigest="))
                calls.append(env["GOARCH"])
                fake.groups_stopped = False
                try:
                    if interrupt_at == "build":
                        pkg.signal.getsignal(number)(number, None)
                    if env["GOARCH"] == fail_arch:
                        raise pkg.Refused("synthetic build failure")
                    pkg.write_new(Path(args[args.index("-o") + 1]), elf(env["GOARCH"]), executable=True)
                finally:
                    fake.groups_stopped = True
                    events.append(("child_stop", env["GOARCH"]))
                return b""

        real_write = pkg.write_new
        real_remove = pkg.remove_owned
        fake_runner = FakeRunner()

        def writing(path, data, executable=False):
            if fail_publication and path.name == "BUILD.json":
                raise pkg.Refused("synthetic publication failure")
            result = real_write(path, data, executable)
            if interrupt_at == "publication" and path.name == "BUILD.json":
                pkg.signal.getsignal(number)(number, None)
            return result

        def removing(path, identity):
            self.assertTrue(fake_runner.groups_stopped)
            events.append(("delete", path))
            return real_remove(path, identity)

        def inputs(_root):
            if changed_source and calls:
                return ([{**records[0], "sha256": "c" * 64}], contents)
            return records, contents

        with mock.patch.object(pkg, "verify_disk"), mock.patch.object(pkg.shutil, "which", return_value=str(go)), \
                mock.patch.object(pkg, "source_inputs", side_effect=inputs), \
                mock.patch.object(pkg, "write_new", side_effect=writing), \
                mock.patch.object(pkg, "remove_owned", side_effect=removing):
            result = pkg.package_bundle(self.root / "output", root=self.root,
                                        runner=fake_runner, environ=env)
        return result, calls

    def test_fake_builds_are_sequential_and_outputs_retained(self):
        result, calls = self.fake_package()
        self.assertEqual(calls, ["amd64", "arm64"])
        self.assertEqual({p.name for p in result.iterdir()},
                         {"bundle", pkg.ARCHIVE, "SHA256SUMS", "BUILD.json"})
        self.assertEqual({p.name for p in (result / "bundle").iterdir()}, set(pkg.NAMES) | {"manifest.json"})
        self.assertEqual(list((self.root / "cache/agent-test-runs").iterdir()), [])
        self.assertEqual(stat.S_IMODE((self.root / "cache/agent-test-runs").stat().st_mode), 0o755)
        receipt = pkg.strict_json(pkg.read_regular(result / "BUILD.json", pkg.OUTPUT_LIMIT))
        self.assertNotIn(str(self.root), str(receipt))

    def test_fake_build_failure_removes_only_owned_scratch(self):
        with self.assertRaises(pkg.Refused):
            self.fake_package(fail_arch="arm64")
        self.assertEqual(list((self.root / "cache/agent-test-runs").iterdir()), [])
        self.assertEqual(list((self.root / "output").iterdir()), [])
        self.assertTrue((self.root / "goroot/bin/go").exists())

    def test_fake_publication_failure_removes_partial_output(self):
        with self.assertRaises(pkg.Refused):
            self.fake_package(fail_publication=True)
        self.assertEqual(list((self.root / "cache/agent-test-runs").iterdir()), [])
        self.assertEqual(list((self.root / "output").iterdir()), [])

    def test_fake_source_change_refused(self):
        with self.assertRaisesRegex(pkg.Refused, "source changed after build"):
            self.fake_package(changed_source=True)
        self.assertEqual(list((self.root / "cache/agent-test-runs").iterdir()), [])
        self.assertEqual(list((self.root / "output").iterdir()), [])

    def test_signal_during_fake_build_cleans_scratch_and_restores_handlers(self):
        events = []
        with fake_signals() as (active, previous):
            with self.assertRaises(SystemExit) as caught:
                self.fake_package(interrupt_at="build", number=pkg.signal.SIGTERM, events=events)
            self.assertEqual(caught.exception.code, 128 + pkg.signal.SIGTERM)
            self.assertEqual(active, previous)
        self.assertEqual([event[0] for event in events], ["child_stop", "delete"])
        self.assertEqual(list((self.root / "cache/agent-test-runs").iterdir()), [])
        self.assertEqual(list((self.root / "output").iterdir()), [])

    def test_signal_during_fake_publication_cleans_both_owned_directories(self):
        events = []
        with fake_signals() as (active, previous):
            with self.assertRaises(SystemExit) as caught:
                self.fake_package(interrupt_at="publication", number=pkg.signal.SIGINT, events=events)
            self.assertEqual(caught.exception.code, 128 + pkg.signal.SIGINT)
            self.assertEqual(active, previous)
        self.assertEqual([event[0] for event in events], ["child_stop", "child_stop", "delete", "delete"])
        deleted = [path for event, path in events if event == "delete"]
        self.assertEqual(len(set(deleted)), 2)
        self.assertTrue(deleted[0].name.startswith("destination-package-"))
        self.assertTrue(deleted[1].name.startswith("destination-qualification-"))
        self.assertEqual(list((self.root / "cache/agent-test-runs").iterdir()), [])
        self.assertEqual(list((self.root / "output").iterdir()), [])


if __name__ == "__main__":
    unittest.main()
