"""Import and verify the pinned lazygit module archive and local patch series.

This maintenance tool never downloads source or edits the shared module cache.
Checks/patch recording require an explicitly selected disk-backed scratch parent.
"""

import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import shutil
import stat
import subprocess
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[1]
MANIFEST = ROOT / "third_party/lazygit.source.json"


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


def clean_git_env():
    env = {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}
    env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
    return env


def git(args, cwd, expected=(0,)):
    result = subprocess.run(
        ["git", "-c", "core.autocrlf=false", *args], cwd=cwd,
        env=clean_git_env(), check=False, stdout=subprocess.PIPE,
        stderr=subprocess.PIPE, timeout=120,
    )
    require(result.returncode in expected, result.stderr.decode(errors="replace"))
    return result.stdout


def extract(archive, destination, manifest):
    require(hashlib.sha256(archive.read_bytes()).hexdigest() == manifest["archive_sha256"],
            "Pinned lazygit archive checksum mismatch")
    prefix = manifest["module"] + "@" + manifest["version"] + "/"
    destination.mkdir()
    seen = set()
    total = 0
    with zipfile.ZipFile(archive) as bundle:
        require(len(bundle.infolist()) <= 20000, "Too many archive members")
        for member in bundle.infolist():
            require(member.filename.startswith(prefix), "Unexpected archive prefix")
            relative = PurePosixPath(member.filename[len(prefix):])
            require(not relative.is_absolute() and ".." not in relative.parts and
                    ".git" not in relative.parts, "Unsafe archive path")
            if member.is_dir():
                continue
            require(relative.parts and relative not in seen, "Duplicate/empty archive path")
            mode = member.external_attr >> 16
            require(stat.S_IFMT(mode) in (0, stat.S_IFREG), "Non-regular archive member")
            total += member.file_size
            require(total <= 128 * 1024 * 1024, "Archive exceeds source budget")
            seen.add(relative)
            target = destination.joinpath(*relative.parts)
            target.parent.mkdir(parents=True, exist_ok=True)
            with target.open("xb") as output:
                output.write(bundle.read(member))
            target.chmod(0o755 if mode & 0o111 else 0o644)


def tree(path):
    result = {}
    for item in sorted(path.rglob("*")):
        relative = item.relative_to(path)
        if relative.parts[0] == ".git":
            continue
        require(not item.is_symlink(), "Symlinks are not source files: " + str(relative))
        if item.is_dir():
            continue
        require(item.is_file(), "Unexpected source entry: " + str(relative))
        result[relative.as_posix()] = (
            hashlib.sha256(item.read_bytes()).hexdigest(), bool(item.stat().st_mode & 0o111)
        )
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("import-pristine", "check", "record-patch"))
    parser.add_argument("--archive", type=Path, required=True)
    parser.add_argument("--scratch-root", type=Path)
    args = parser.parse_args()
    manifest = json.loads(MANIFEST.read_text())
    destination = ROOT / manifest["destination"]
    if args.action == "import-pristine":
        require(not destination.exists() and not destination.is_symlink(),
                "Refusing to overwrite an existing source snapshot")
        # Staging is under the intended source parent, never a RAM-backed default.
        with tempfile.TemporaryDirectory(prefix=".lazygit-import-", dir=destination.parent) as run:
            staged = Path(run) / "source"
            extract(args.archive, staged, manifest)
            require(not destination.exists(), "Source destination appeared during import")
            staged.rename(destination)
        print("Imported pinned pristine lazygit source: " + str(destination))
        return

    require(args.scratch_root is not None and args.scratch_root.is_absolute() and
            args.scratch_root.is_dir(), "Select an existing, verified disk-backed --scratch-root")
    require(destination.is_dir() and not destination.is_symlink(), "Missing source snapshot")
    with tempfile.TemporaryDirectory(prefix="l82.", dir=args.scratch_root) as run:
        pristine = Path(run) / "source"
        extract(args.archive, pristine, manifest)
        if args.action == "check":
            for name in manifest["patches"]:
                patch = ROOT / name
                require(patch.is_file(), "Missing indexed patch: " + name)
                git(["apply", "--whitespace=error-all", str(patch)], pristine)
            expected = tree(pristine)
            actual = tree(destination)
            differences = sorted(key for key in expected.keys() | actual.keys()
                                 if expected.get(key) != actual.get(key))
            require(not differences, "Source/patch drift: " + ", ".join(differences[:30]))
            print(f"Pinned source plus indexed patches verified ({len(actual)} files)")
            return

        require(len(manifest["patches"]) == 1,
                "record-patch supports one consolidated patch; preserve series order explicitly")
        git(["init", "--quiet"], pristine)
        git(["add", "--all", "--force"], pristine)
        # Mirror only inside this exact owned temporary repository.
        for item in pristine.iterdir():
            if item.name != ".git":
                shutil.rmtree(item) if item.is_dir() else item.unlink()
        tree(destination)  # Refuse non-regular/symlink source entries before copying.
        shutil.copytree(destination, pristine, dirs_exist_ok=True)
        additions = git(["ls-files", "--others", "-z"], pristine).split(b"\0")
        additions = [os.fsdecode(name) for name in additions if name]
        if additions:
            git(["add", "--intent-to-add", "--force", "--", *additions], pristine)
        patch = git(["diff", "--binary", "--no-ext-diff", "--no-textconv"], pristine)
        require(patch, "No local changes to record")
        target = ROOT / manifest["patches"][0]
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(patch)
        print("Recorded local source patch: " + str(target))


if __name__ == "__main__":
    main()
