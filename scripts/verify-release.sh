#!/usr/bin/env bash
# Verify local RePlan release candidates using the Go pin at repository HEAD.
set -euo pipefail

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd -P)"

PYTHONPATH="$ROOT_DIR/scripts/lib${PYTHONPATH:+:$PYTHONPATH}" \
  exec python3 -m verify_release --root-dir "$ROOT_DIR" "$@"
