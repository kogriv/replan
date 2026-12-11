"""Verify the six CLI and three agent kit candidate archives without publishing."""

import argparse
import hashlib
import json
import re
import shutil
import stat
import subprocess
import tarfile
import tempfile
import zipfile
from pathlib import Path

import release_go


KIT_TARGETS = ("linux/amd64", "linux/arm64", "windows/amd64")
MAIN_PATH = "github.com/kogriv/replan/cmd/replan"
SCANNER = "golang.org/x/vuln/cmd/govulncheck"
SCANNER_VERSION = "v1.10.0"


def layout(version, targets, kit=False):
    archives = {}
    for target in targets:
        goos, goarch = target.split("/")
        windows = goos == "windows"
        stem = f"replan-agent-kit-{version}-{goos}-{goarch}" if kit else f"replan_{version}_{goos}_{goarch}"
        binary = "replan.exe" if windows else "replan"
        archives[stem + (".zip" if windows else ".tar.gz")] = (
            target, f"{stem}/{'bin/' if kit else ''}{binary}",
        )
    return archives


def require_regular(path):
    if path.is_symlink() or not path.is_file():
        raise ValueError(f"{path}: expected a regular file")


def read_manifest(path, expected):
    require_regular(path)
    hashes = {}
    for line in path.read_text(encoding="ascii").splitlines():
        match = re.fullmatch(r"([0-9a-f]{64})  (\S+)", line)
        if not match:
            raise ValueError(f"{path}: malformed checksum entry")
        digest, name = match.groups()
        if name in hashes:
            raise ValueError(f"{path}: duplicate checksum for {name}")
        hashes[name] = digest
    if hashes.keys() != expected:
        raise ValueError(f"{path}: expected checksums for {', '.join(sorted(expected))}")
    return hashes


def check_directory(directory, expected):
    actual = {path.name for path in directory.iterdir()}
    if actual != expected:
        raise ValueError(
            f"{directory}: missing {sorted(expected - actual)}, unexpected {sorted(actual - expected)}"
        )


def copy_binary(raw, filename, member_name, destination):
    # Read a single expected member to a private, non-executable file. Never
    # let the archive determine a filesystem path or permissions.
    is_zip = filename.endswith(".zip")
    archive = zipfile.ZipFile(raw) if is_zip else tarfile.open(fileobj=raw, mode="r:gz")
    with archive:
        if is_zip:
            matches = [item for item in archive.infolist() if item.filename == member_name]
        else:
            matches = [item for item in archive if item.name == member_name]
        if len(matches) != 1:
            raise ValueError(f"expected exactly one {member_name}, found {len(matches)}")
        member = matches[0]
        if is_zip:
            if member.create_system != 3 or not stat.S_ISREG(member.external_attr >> 16):
                raise ValueError(f"{member_name}: expected a regular ZIP member")
            source = archive.open(member)
        else:
            if member.type not in (tarfile.REGTYPE, tarfile.AREGTYPE) or member.issparse():
                raise ValueError(f"{member_name}: expected a regular tar member")
            source = archive.extractfile(member)
        with source, destination.open("wb") as stream:
            shutil.copyfileobj(source, stream)


def scan_binary(binary, target, version, env):
    metadata = subprocess.check_output(("go", "version", "-m", str(binary)), env=env, text=True)
    lines = metadata.splitlines()
    goos, goarch = target.split("/")
    if not lines or lines[0] != f"{binary}: go{version}":
        raise ValueError(f"expected embedded Go {version}; got {lines[:1]}")
    paths = [line for line in lines[1:] if line.startswith("\tpath\t")]
    if paths != [f"\tpath\t{MAIN_PATH}"]:
        raise ValueError(f"expected embedded main path {MAIN_PATH}; got {paths}")
    for key, value in (("GOOS", goos), ("GOARCH", goarch)):
        settings = [line for line in lines[1:] if line.startswith(f"\tbuild\t{key}=")]
        if settings != [f"\tbuild\t{key}={value}"]:
            raise ValueError(f"expected embedded {key}={value}; got {settings}")

    output = subprocess.check_output(
        ("go", "run", f"{SCANNER}@{SCANNER_VERSION}", "-mode=binary", "-format=json", str(binary)),
        env=env, text=True,
    )
    decoder = json.JSONDecoder()
    config, sboms, findings = [], [], []
    while output.strip():
        message, end = decoder.raw_decode(output.lstrip())
        output = output.lstrip()[end:]
        if not isinstance(message, dict) or len(message) != 1:
            raise ValueError("invalid govulncheck message")
        kind, payload = next(iter(message.items()))
        if kind not in ("config", "progress", "SBOM", "osv", "finding") or not isinstance(payload, dict):
            raise ValueError(f"invalid govulncheck {kind} message")
        if "config" in message:
            config.append(message["config"])
        if "SBOM" in message:
            sboms.append(message["SBOM"])
        if "finding" in message:
            findings.append(message["finding"])
    expected = {
        "protocol_version": "v1.0.0",
        "scanner_name": "govulncheck",
        "scanner_version": SCANNER_VERSION,
        "scan_mode": "binary",
        "scan_level": "symbol",
    }
    if len(config) != 1 or any(
        config[0].get(key) != value for key, value in expected.items()
    ):
        raise ValueError(f"govulncheck configuration mismatch: {config}")
    if len(sboms) != 1 or sboms[0].get("go_version") != f"go{version}":
        raise ValueError(f"govulncheck SBOM mismatch for Go {version}: {sboms}")
    # JSON mode can return success even when it reports vulnerabilities.
    if findings:
        ids = sorted({str(item.get("osv", "(missing OSV ID)")) for item in findings})
        raise ValueError(f"govulncheck reported findings: {', '.join(ids)}")


def verify(version, cli_dir, kit_dir, go_version):
    cli = layout(version, release_go.CLI_TARGETS)
    kits = layout(version, KIT_TARGETS, kit=True)
    check_directory(cli_dir, set(cli) | {"SHA256SUMS"})
    check_directory(kit_dir, set(kits) | {name + ".sha256" for name in kits})
    hashes = read_manifest(cli_dir / "SHA256SUMS", set(cli))
    for name in kits:
        hashes.update(read_manifest(kit_dir / (name + ".sha256"), {name}))

    env = release_go.checked_go(go_version)
    for directory, archives in ((cli_dir, cli), (kit_dir, kits)):
        for name, (target, member) in archives.items():
            path = directory / name
            try:
                require_regular(path)
                with tempfile.TemporaryDirectory(prefix="replan-release-verify.") as temporary:
                    binary = Path(temporary) / Path(member).name
                    with path.open("rb") as raw:
                        digest = hashlib.sha256()
                        for chunk in iter(lambda: raw.read(1024 * 1024), b""):
                            digest.update(chunk)
                        actual = digest.hexdigest()
                        if actual != hashes[name]:
                            raise ValueError("SHA-256 mismatch")
                        raw.seek(0)
                        copy_binary(raw, name, member, binary)
                    scan_binary(binary, target, go_version, env)
            except (OSError, EOFError, ValueError, tarfile.TarError, zipfile.BadZipFile,
                    subprocess.CalledProcessError) as error:
                raise ValueError(f"{path}: {error}") from error
            print(f"Verified {name} {actual} (Go {go_version}, govulncheck {SCANNER_VERSION})", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root-dir", type=Path, help="repository used to read the Go pin at HEAD")
    parser.add_argument("version", help="version used in the CLI and kit archive names")
    parser.add_argument("cli_dir", type=Path)
    parser.add_argument("kit_dir", type=Path)
    args = parser.parse_args()
    try:
        if not re.fullmatch(release_go.TAG, args.version):
            raise ValueError("expected a v-prefixed semantic version")
        pin = release_go.source_pin("HEAD", cwd=args.root_dir)
        if pin is None:
            raise ValueError(f"HEAD is missing {release_go.PIN}")
        verify(args.version, args.cli_dir, args.kit_dir, pin)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"{error}\n")


if __name__ == "__main__":
    main()
