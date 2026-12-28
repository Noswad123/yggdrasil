import hashlib
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
import zipfile


SPEC = importlib.util.spec_from_file_location("vendor_lazygit", Path(__file__).with_name("vendor_lazygit.py"))
vendor = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(vendor)


class VendorTests(unittest.TestCase):
    def setUp(self):
        self.run = tempfile.TemporaryDirectory(prefix="vendor-test-")
        self.addCleanup(self.run.cleanup)
        self.root = Path(self.run.name)
        self.third_party = self.root / "third_party"
        self.third_party.mkdir()
        self.scratch = self.root / "scratch"
        self.scratch.mkdir()
        self.archive = self.root / "source.zip"
        with zipfile.ZipFile(self.archive, "w") as bundle:
            bundle.writestr("example.test/tool@v1.0.0/keep.go", "package tool\n")
            bundle.writestr("example.test/tool@v1.0.0/remove.go", "package tool\n")
            bundle.writestr("example.test/tool@v1.0.0/.gitignore", "ignored.txt\n")
        self.manifest = {
            "module": "example.test/tool", "version": "v1.0.0",
            "archive_sha256": hashlib.sha256(self.archive.read_bytes()).hexdigest(),
            "destination": "third_party/tool", "patches": ["third_party/patches/0001.patch"],
        }
        self.manifest_path = self.third_party / "source.json"
        self.manifest_path.write_text(json.dumps(self.manifest))
        self.addCleanup(patch.stopall)
        patch.object(vendor, "ROOT", self.root).start()
        patch.object(vendor, "MANIFEST", self.manifest_path).start()

    def invoke(self, action):
        with patch("sys.argv", ["vendor_lazygit.py", action, "--archive", str(self.archive),
                                "--scratch-root", str(self.scratch)]):
            vendor.main()

    def test_import_refuses_existing_destination(self):
        self.invoke("import-pristine")
        with self.assertRaisesRegex(RuntimeError, "overwrite"):
            self.invoke("import-pristine")

    def test_modified_added_deleted_and_ignored_files_replay_exactly(self):
        self.invoke("import-pristine")
        source = self.third_party / "tool"
        (source / "keep.go").write_text("package tool\n// Host boundary.\n")
        (source / "remove.go").unlink()
        (source / "new.go").write_text("package tool\n")
        (source / "ignored.txt").write_text("Included despite the upstream ignore rule.\n")
        self.invoke("record-patch")
        self.invoke("check")
        self.assertEqual(list(self.scratch.iterdir()), [])
        (source / "new.go").write_text("package changed\n")
        with self.assertRaisesRegex(RuntimeError, "drift"):
            self.invoke("check")
        self.assertEqual(list(self.scratch.iterdir()), [])

    def test_checksum_failure_never_creates_source(self):
        self.archive.write_bytes(b"not the pinned archive")
        with self.assertRaisesRegex(RuntimeError, "checksum"):
            self.invoke("import-pristine")
        self.assertFalse((self.third_party / "tool").exists())
        self.assertEqual(list(self.third_party.glob(".lazygit-import-*")), [])

    def test_archive_traversal_is_refused_and_staging_is_cleaned(self):
        with zipfile.ZipFile(self.archive, "w") as bundle:
            bundle.writestr("example.test/tool@v1.0.0/../escape", "not allowed")
        self.manifest["archive_sha256"] = hashlib.sha256(self.archive.read_bytes()).hexdigest()
        self.manifest_path.write_text(json.dumps(self.manifest))
        with self.assertRaisesRegex(RuntimeError, "Unsafe archive"):
            self.invoke("import-pristine")
        self.assertFalse((self.third_party / "tool").exists())
        self.assertFalse((self.root / "escape").exists())
        self.assertEqual(list(self.third_party.glob(".lazygit-import-*")), [])


if __name__ == "__main__":
    unittest.main()
