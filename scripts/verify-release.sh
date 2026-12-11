#!/usr/bin/env bash
# Verify local RePlan release candidates using the Go pin at repository HEAD.
#
# Usage: scripts/verify-release.sh VERSION CLI_DIR KIT_DIR
# VERSION is the v-prefixed release version. CLI_DIR and KIT_DIR contain
# the candidate archives and their checksum manifests.
#
# Settings:
#   TMPDIR      default Python's first usable directory from TEMP, TMP, platform defaults (/tmp first on Unix), then the current directory
#   PYTHONPATH  default unset; when set, appended after scripts/lib
#   PATH        required
#
# The verifier uses git, python3 and go from PATH. It runs Go with
# GOTOOLCHAIN=local and checks archive checksums, binary metadata and
# govulncheck results.
set -euo pipefail

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd -P)"
. "$ROOT_DIR/scripts/lib/envelope.sh"
replan_help "$0" "$@"

PYTHONPATH="$ROOT_DIR/scripts/lib${PYTHONPATH:+:$PYTHONPATH}" \
  exec python3 -m verify_release --root-dir "$ROOT_DIR" "$@"
