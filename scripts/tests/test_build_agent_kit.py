"""Offline integration checks for the public agent kit builder."""

import hashlib
import os
import shutil
import stat
import subprocess
import tarfile
import tempfile
import unittest
import zipfile
from pathlib import Path

import build_agent_kit


ROOT = Path(__file__).resolve().parents[2]
SAMPLE = "examples/small-team/"
PURPOSE = r"R&D | C:\team\1 & @PURPOSE@"
DATE = "2000-01-01T07:00:00+07:00"


class AgentKitTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.base = Path(temporary.name)
        self.repo = self.base / "fixture repo"
        self.repo.mkdir()
        self.script = self.repo / "scripts/build-agent-kit.sh"
        self.env = dict(PATH=f"{self.base}{os.pathsep}{os.environ['PATH']}", HOME=str(self.base),
                        GIT_CONFIG_NOSYSTEM="1", GIT_COMMITTER_DATE=DATE, GIT_AUTHOR_DATE=DATE,
                        GOWORK=str(self.base / "bad.work"), GOFLAGS="-bad", GOPROXY="off",
                        REPLAN_AGENT_KIT_PURPOSE=PURPOSE)
        fake = self.base / "go"
        fake.write_text("""#!/bin/sh
set -eu
test "$GOTOOLCHAIN" = local
test "$GOWORK" = off
test -z "$GOFLAGS"
if [ "$*" = "env GOVERSION" ]; then echo go1.24.1; exit; fi
test "$CGO_ENABLED" = 0
test "$1 $2 $3 $4 $6 $8" = "build -trimpath -buildvcs=false -ldflags -o ./cmd/replan"
test ! -e cmd/replan/extra.go
test "$(cat cmd/replan/main.go)" = committed
echo "$GOOS/$GOARCH $5" > "$7"
""")
        fake.chmod(0o755)
        for path in ("scripts/build-agent-kit.sh", "scripts/lib/build_agent_kit.py",
                     "scripts/lib/release_artifacts.py", "scripts/lib/release_go.py",
                     "scripts/lib/envelope.sh", "scripts/lib/platform.sh"):
            (self.repo / path).parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(ROOT / path, self.repo / path)
        script = self.script.read_text()
        self.scripts = {"scripts/" + name for name in script.split('SCRIPTS="')[1].split('"')[0].split()}
        libs = {"scripts/lib/" + name for name in script.split('LIBS="')[1].split('"')[0].split()}
        self.files = self.scripts | libs | {SAMPLE + name for name in build_agent_kit.SAMPLE} | {"LICENSE"}
        for path in self.files | {"cmd/replan/main.go", "go.mod", SAMPLE + "canonical/private.yaml",
                                  SAMPLE + ".replan/write.lock", SAMPLE + "reports/latest/local"}:
            if not (self.repo / path).exists():
                self.write(path, "committed")
        for doc in ("README.md", "env.local.example", ".gitattributes", "WINDOWS.md"):
            self.write("docs/agent-kit/" + doc, "committed")
        self.write("docs/agent-kit/NOTICE.md", "For @PURPOSE@\n")
        self.write(".release-go-version", "1.24.1")
        self.git("init", "-q")
        self.git("add", "-A")
        self.git("config", "user.name", "Test")
        self.git("config", "user.email", "test@example.invalid")
        self.git("commit", "-qm", "kit")
        self.commit = self.git("rev-parse", "HEAD")

    def git(self, *args):
        return subprocess.check_output(["git", *args], cwd=self.repo, env=self.env, text=True).strip()

    def write(self, name, value):
        path = self.repo / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(value)

    def build(self, target, version, dirty):
        output = self.base / ("second dir" if dirty else "first")
        output.mkdir(exist_ok=True)
        env = dict(self.env, TMPDIR=str(output), TZ="EST5" if dirty else "UTC",
                   REPLAN_AGENT_KIT_DIR=str(output), REPLAN_AGENT_KIT_TARGET=target,
                   REPLAN_AGENT_KIT_VERSION=version)
        proc = subprocess.run([self.script], cwd=self.base, env=env, capture_output=True,
                              text=True, umask=0o077 if dirty else 0o022, timeout=30)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        version = version or "20000101-" + self.commit[:7]
        top = f"replan-agent-kit-{version}-{target.replace('/', '-')}"
        windows = target.startswith("windows")
        path = output / (top + (".zip" if windows else ".tar.gz"))
        self.assertEqual(proc.stdout.strip(), str(path))
        data = path.read_bytes()
        digest = hashlib.sha256(data).hexdigest()
        self.assertEqual(Path(f"{path}.sha256").read_bytes(), f"{digest}  {path.name}\n".encode())
        binary = "bin/replan.exe" if windows else "bin/replan"
        expected = self.files | {binary, "README.md", ".gitattributes", "env.local.example", "VERSION", "NOTICE.md"}
        if windows:
            expected.add("WINDOWS.md")
        names = {f"{top}/{name}" for name in expected}
        directories = {str(p) for name in names for p in Path(name).parents if p.parts}
        if windows:
            with zipfile.ZipFile(path) as archive:
                entries = archive.infolist()
                modes = {}
                for item in entries:
                    self.assertEqual((item.date_time, item.create_system), ((2000, 1, 1, 0, 0, 0), 3))
                    mode = item.external_attr >> 16
                    self.assertTrue(stat.S_ISDIR(mode) if item.is_dir() else stat.S_ISREG(mode))
                    modes[item.filename.rstrip("/")] = stat.S_IMODE(mode)
                contents = {name: archive.read(name) for name in names}
        else:
            self.assertEqual(data[:10], b"\x1f\x8b\x08\x00" + (946684800).to_bytes(4, "little") + b"\x02\xff")
            with tarfile.open(path) as archive:
                entries = archive.getmembers()
                modes = {}
                for item in entries:
                    self.assertEqual((item.uid, item.gid, item.uname, item.gname, item.mtime),
                                     (0, 0, "", "", 946684800))
                    self.assertTrue(item.isdir() if item.name in directories else item.isfile())
                    modes[item.name] = item.mode
                contents = {name: archive.extractfile(name).read() for name in names}
        self.assertEqual(len(entries), len(modes))
        self.assertEqual(list(modes), sorted(names | directories))
        for name, mode in modes.items():
            executable = name in directories or name.removeprefix(top + "/") in self.scripts | {binary}
            self.assertEqual(mode, 0o755 if executable else 0o644, name)
        self.assertEqual(contents[top + "/VERSION"], (version + "\n").encode())
        self.assertEqual(contents[top + "/NOTICE.md"], f"For {PURPOSE}\n".encode())
        for name in ("README.md", "scripts/accept-task.sh", SAMPLE + ".replan/project.yaml"):
            self.assertEqual(contents[top + "/" + name], b"committed")
        flags = f"{target} -s -w" + "".join(
            f" -X github.com/kogriv/replan/internal/buildinfo.{key}={value}"
            for key, value in (("Version", version), ("Commit", self.commit), ("BuildDate", DATE)))
        self.assertEqual(contents[top + "/" + binary], (flags + "\n").encode())
        return digest

    def test_head_only_and_repeatable(self):
        cases = [("linux/amd64", ""), ("linux/arm64", "local_1"), ("windows/amd64", "v1.0.0-rc.1+kit")]
        first = [self.build(*case, False) for case in cases]
        for name in ("cmd/replan/main.go", "cmd/replan/extra.go", "scripts/accept-task.sh",
                     "docs/agent-kit/README.md", ".release-go-version", SAMPLE + ".replan/project.yaml",
                     SAMPLE + ".env.local", SAMPLE + "canonical/tasks.yaml"):
            self.write(name, "dirty")
        self.git("add", "cmd/replan/main.go")
        self.git("replace", self.git("rev-parse", "HEAD:cmd/replan/main.go"), self.git("rev-parse", ":cmd/replan/main.go"))
        self.git("config", "core.abbrev", "12")
        self.assertEqual(first, [self.build(*case, True) for case in cases])

    def test_pin_and_missing_committed_file(self):
        self.write(".release-go-version", "1.25.0")
        self.git("commit", "-qam", "different pin")
        self.write(".release-go-version", "1.24.1")
        proc = subprocess.run([self.script], env=self.env, capture_output=True, text=True)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("require Go 1.25.0", proc.stderr)
        self.git("rm", "--cached", "docs/agent-kit/README.md")
        self.git("commit", "-qam", "untracked guide")
        proc = subprocess.run([self.script], env=self.env, capture_output=True, text=True)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("missing committed input: docs/agent-kit/README.md", proc.stderr)
        self.assertFalse((self.repo / "dist").exists())

    def test_no_checkout_fallback_or_unsafe_version(self):
        for version in ("../escape", "v1 -X bad", "v1\nname"):
            proc = subprocess.run([self.script], env=dict(self.env, REPLAN_AGENT_KIT_VERSION=version),
                                  capture_output=True, text=True)
            self.assertIn("invalid REPLAN_AGENT_KIT_VERSION", proc.stderr)
            self.assertNotEqual(proc.returncode, 0)
        (self.repo / ".git").rename(self.base / "saved-git")
        proc = subprocess.run([self.script], env=self.env, capture_output=True)
        self.assertNotEqual(proc.returncode, 0)
        self.assertFalse((self.repo / "dist").exists())
