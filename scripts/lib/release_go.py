"""Resolve and enforce the Go patch version for release builds."""

import argparse
import os
import re
import subprocess
from pathlib import Path


CLI_TARGETS = ("linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64", "windows/amd64", "windows/arm64")
PIN = ".release-go-version"
LEGACY = Path(__file__).with_name("legacy-release-go.tsv")
VERSION = r"[1-9][0-9]*\.[0-9]+\.[0-9]+"
TAG = r"v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?"


def git(*args, cwd=None):
    return subprocess.check_output(("git", *args), cwd=cwd, text=True).strip()


def parse_pin(value):
    version = value.strip()
    if not re.fullmatch(VERSION, version):
        raise ValueError(f"{PIN} must contain one exact Go patch version")
    return version


def source_pin(commit, *, cwd=None):
    if git("ls-tree", commit, "--", PIN, cwd=cwd):
        return parse_pin(git("show", f"{commit}:{PIN}", cwd=cwd))
    return None


def tag_pin(tag, *, cwd=None):
    if not re.fullmatch(TAG, tag):
        raise ValueError(f"{tag!r} is not a v-prefixed semantic version tag")
    ref = f"refs/tags/{tag}"
    commit = git("rev-parse", "--verify", "--end-of-options", f"{ref}^{{commit}}", cwd=cwd)
    if commit != git("rev-parse", "HEAD", cwd=cwd):
        raise ValueError(f"{ref} does not point to HEAD")
    pin = source_pin(commit, cwd=cwd)
    if pin:
        return pin
    for line in LEGACY.read_text(encoding="utf-8").splitlines():
        if line.startswith("#") or not line.strip():
            continue
        name, revision, version = line.split()
        if (tag, commit) == (name, revision):
            return parse_pin(version)
    raise ValueError(f"{ref} at {commit} has no release Go pin or vetted legacy mapping")


def checked_go(version):
    env = dict(os.environ, GOTOOLCHAIN="local")
    actual = subprocess.check_output(("go", "env", "GOVERSION"), env=env, text=True).strip()
    if actual != f"go{version}":
        raise ValueError(f"release builds require Go {version} with GOTOOLCHAIN=local (found {actual})")
    return env


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("operation", choices=("tag", "check", "kit"))
    parser.add_argument("value", nargs="?")
    args = parser.parse_args()
    try:
        if args.operation == "tag" and args.value:
            print(tag_pin(args.value))
        elif args.operation == "check" and args.value:
            checked_go(parse_pin(args.value))
        elif args.operation == "kit" and args.value is None:
            checked_go(parse_pin(Path(PIN).read_text(encoding="utf-8")))
        else:
            parser.error("tag and check require a value; kit takes no value")
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"{error}\n")


if __name__ == "__main__":
    main()
