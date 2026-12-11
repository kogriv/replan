"""Offline tests for the prepublication archive gate."""

import hashlib
import io
import json
import re
import stat
import subprocess
import tarfile
import tempfile
import unittest
import warnings
import zipfile
from pathlib import Path
from unittest.mock import patch

import verify_release


VERSION = "v0.7.0"
GO = "1.27.5"
PAYLOAD = b"binary fixture, never executed"


class WorkflowContractTest(unittest.TestCase):
    def test_pinned_verifier_precedes_compare_and_attest(self):
        workflow = Path(__file__).resolve().parents[2] / ".github/workflows/release.yml"
        steps = re.split(r"^      - name: ", workflow.read_text(encoding="utf-8"), flags=re.M)
        names = [step.splitlines()[0] for step in steps]
        guard = names.index("Build and verify pinned release candidates")
        self.assertLess(names.index("Build the archives"), guard)
        self.assertLess(guard, names.index("Compare with the published release"))
        self.assertLess(guard, names.index("Attest build provenance"))
        self.assertRegex(steps[guard], r"(?m)^        if: steps\.toolchain\.outputs\.verify_archives == 'true'$")
        self.assertIn('python3 "$verifier" "$REPLAN_RELEASE_VERSION"', steps[guard])
        resolver = steps[names.index("Resolve the selected tag's Go pin")]
        self.assertIn('pin_entry="$(git ls-tree HEAD -- .release-go-version)"', resolver)
        self.assertIn('if [ -n "$pin_entry" ]; then\n            echo "verify_archives=true"', resolver)


class VerifyReleaseTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.cli = Path(temporary.name) / "cli"
        self.kits = Path(temporary.name) / "kits"
        self.cli.mkdir()
        self.kits.mkdir()
        self.cli_layout = verify_release.layout(VERSION, verify_release.release_go.CLI_TARGETS)
        self.kit_layout = verify_release.layout(VERSION, verify_release.KIT_TARGETS, kit=True)
        for directory, layout in ((self.cli, self.cli_layout), (self.kits, self.kit_layout)):
            for name, (_, member) in layout.items():
                self.write_archive(directory / name, member)
        self.write_manifests()

    def write_archive(self, path, member, kind="regular", count=1):
        if path.suffix == ".zip":
            with zipfile.ZipFile(path, "w") as archive, warnings.catch_warnings():
                warnings.filterwarnings("ignore", message="Duplicate name:", category=UserWarning)
                for _ in range(count):
                    info = zipfile.ZipInfo(member)
                    info.create_system = 3
                    info.external_attr = (stat.S_IFLNK if kind == "link" else stat.S_IFREG) << 16
                    archive.writestr(info, PAYLOAD)
                archive.writestr("../unrelated", b"never copied")
        else:
            with tarfile.open(path, "w:gz") as archive:
                for _ in range(count):
                    info = tarfile.TarInfo(member)
                    if kind == "link":
                        info.type = tarfile.LNKTYPE
                        info.linkname = "../unrelated"
                        archive.addfile(info)
                    else:
                        info.size = len(PAYLOAD)
                        archive.addfile(info, io.BytesIO(PAYLOAD))

    def checksum_line(self, path):
        return f"{hashlib.sha256(path.read_bytes()).hexdigest()}  {path.name}\n"

    def write_manifests(self):
        (self.cli / "SHA256SUMS").write_text(
            "".join(self.checksum_line(self.cli / name) for name in self.cli_layout), encoding="ascii",
        )
        for name in self.kit_layout:
            (self.kits / (name + ".sha256")).write_text(self.checksum_line(self.kits / name), encoding="ascii")

    def scanner(self, target, *, metadata_go=GO, main_path="github.com/kogriv/replan/cmd/replan",
                scanner_version="v1.10.0", scan_mode="binary", protocol="v1.0.0",
                scan_level="symbol", output=None,
                sbom=json.dumps({"SBOM": {"go_version": f"go{GO}"}}), extra=""):
        def command(args, **kwargs):
            binary = Path(args[-1])
            self.assertEqual(binary.read_bytes(), PAYLOAD)
            self.assertEqual(binary.stat().st_mode & 0o111, 0)
            self.assertEqual(sorted(binary.parent.iterdir()), [binary])
            if args[:3] == ("go", "version", "-m"):
                goos, goarch = target.split("/")
                path = f"\tpath\t{main_path}\n" if main_path is not None else ""
                return f"{binary}: go{metadata_go}\n{path}\tbuild\tGOOS={goos}\n\tbuild\tGOARCH={goarch}\n"
            self.assertEqual(args[:-1], (
                "go", "run", "golang.org/x/vuln/cmd/govulncheck@v1.10.0", "-mode=binary", "-format=json",
            ))
            if isinstance(extra, Exception):
                raise extra
            if output is not None:
                return output
            return json.dumps({"config": {
                "protocol_version": protocol, "scan_mode": scan_mode, "scan_level": scan_level,
                "scanner_name": "govulncheck", "scanner_version": scanner_version,
                "db": "https://vuln.go.dev", "db_last_modified": "2026-12-10T12:00:00Z",
            }}, indent=2) + "\n" + "\n".join((
                sbom,
                '{"progress":{"message":"Fetching vulnerabilities"}}',
                '{"osv":{"id":"GO-TEST"}}',
                '{"progress":{"message":"Checking the binary"}}',
                extra,
            ))
        return command

    def verify(self):
        with patch.object(verify_release.release_go, "checked_go", return_value={"GOTOOLCHAIN": "local"}):
            verify_release.verify(VERSION, self.cli, self.kits, GO)

    def test_scans_all_nine_candidate_members(self):
        expected = ["linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64",
                    "windows/amd64", "windows/arm64", "linux/amd64", "linux/arm64", "windows/amd64"]
        targets = iter(target for target in expected for _ in range(2))

        def command(args, **kwargs):
            return self.scanner(next(targets))(args, **kwargs)

        with patch.object(verify_release.subprocess, "check_output", side_effect=command) as scan:
            self.verify()
            self.assertEqual(scan.call_count, 18)

    def test_rejects_bad_candidate_files_and_manifests(self):
        first = self.cli / next(iter(self.cli_layout))
        sums = self.cli / "SHA256SUMS"
        original = sums.read_text(encoding="ascii")
        with patch.object(verify_release.subprocess, "check_output") as scan:
            for lines, error in (
                (original + self.checksum_line(first), "duplicate checksum"),
                ("".join(original.splitlines(keepends=True)[1:]), "expected checksums"),
                (original.replace(first.name, "../" + first.name), "expected checksums"),
                (original.replace("  ", " ", 1), "malformed checksum"),
            ):
                with self.subTest(error=error):
                    sums.write_text(lines, encoding="ascii")
                    with self.assertRaisesRegex(ValueError, error):
                        self.verify()
            sums.write_text(original, encoding="ascii")
            unexpected = self.cli / "duplicate.zip"
            unexpected.touch()
            with self.assertRaisesRegex(ValueError, "unexpected.*duplicate.zip"):
                self.verify()
            unexpected.unlink()
            first.unlink()
            with self.assertRaisesRegex(ValueError, "missing"):
                self.verify()
            first.write_bytes(b"tampered")
            with self.assertRaisesRegex(ValueError, "SHA-256 mismatch"):
                self.verify()
            scan.assert_not_called()

    def test_rejects_wrong_kit_sidecar(self):
        name = next(iter(self.kit_layout))
        (self.kits / (name + ".sha256")).write_text("0" * 64 + "  other.zip\n", encoding="ascii")
        with self.assertRaisesRegex(ValueError, "expected checksums"):
            self.verify()

    def test_rejects_missing_duplicate_or_link_binary_in_both_formats(self):
        for name, (_, member) in (next(iter(self.cli_layout.items())), next(
            item for item in self.kit_layout.items() if item[0].endswith(".zip")
        )):
            directory = self.cli if name in self.cli_layout else self.kits
            for kind, count, error in (
                ("regular", 0, "found 0"), ("regular", 2, "found 2"), ("link", 1, "regular .* member"),
            ):
                with self.subTest(name=name, kind=kind, count=count):
                    path = directory / name
                    self.write_archive(path, member, kind, count)
                    with path.open("rb") as raw, self.assertRaisesRegex(ValueError, error):
                        verify_release.copy_binary(raw, name, member, directory / "unused")

    def test_rejects_metadata_and_scanner_failures(self):
        for target, options, error in (
            ("linux/amd64", {"metadata_go": "1.27.4"}, "expected embedded Go"),
            ("linux/amd64", {"main_path": "example.org/other"}, "expected embedded main path"),
            ("linux/amd64", {"main_path": None}, "expected embedded main path"),
            ("windows/amd64", {}, "expected embedded GOOS"),
            ("linux/amd64", {"scanner_version": "v1.9.0"}, "configuration mismatch"),
            ("linux/amd64", {"scan_mode": "source"}, "configuration mismatch"),
            ("linux/amd64", {"protocol": "v2.0.0"}, "configuration mismatch"),
            ("linux/amd64", {"scan_level": "module"}, "configuration mismatch"),
            ("linux/amd64", {"output": ""}, "configuration mismatch"),
            ("linux/amd64", {"sbom": ""}, "SBOM mismatch"),
            ("linux/amd64", {"sbom": '{"SBOM":{"go_version":"go1.27.4"}}'}, "SBOM mismatch"),
            ("linux/amd64", {"sbom": '{"SBOM":null}'}, "invalid govulncheck SBOM"),
            ("linux/amd64", {"sbom": '{"sbom":{}}'}, "invalid govulncheck sbom"),
            ("linux/amd64", {"extra": json.dumps({"SBOM": {"go_version": f"go{GO}"}})}, "SBOM mismatch"),
            ("linux/amd64", {"extra": "{"}, "Expecting"),
            ("linux/amd64", {"extra": '{"finding":null}'}, "invalid govulncheck finding"),
            ("linux/amd64", {"extra": '{"finding":{"osv":"GO-TEST"}}'}, "reported findings: GO-TEST"),
            ("linux/amd64", {"extra": subprocess.CalledProcessError(1, ["go"])}, "non-zero exit"),
        ):
            with self.subTest(error=error), patch.object(
                verify_release.subprocess, "check_output", side_effect=self.scanner(target, **options),
            ), self.assertRaisesRegex(ValueError, error):
                self.verify()
