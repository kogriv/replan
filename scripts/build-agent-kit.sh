#!/usr/bin/env bash
# Build the RePlan agent kit: an archive an outside person or agent can work
# from without this repository (docs/agent-kit/README.md). It carries the
# replan binary, the OpenProject helpers, a sample plan, the settings template
# and the guide; no Go sources, no plugin sources, no private files.
#
# Settings:
#   REPLAN_AGENT_KIT_DIR      default dist
#   REPLAN_AGENT_KIT_VERSION  default current git date and revision
#   REPLAN_AGENT_KIT_PURPOSE  default work agreed with the owner
#   REPLAN_AGENT_KIT_TARGET   default linux/amd64; linux/arm64 or windows/amd64
#   TMPDIR                    default /tmp
#
# Does not write a live OpenProject; it writes only local or disposable
# artifacts.
# Prints developer-oriented text.
# Exits 0 on success, 8 for extra arguments, and 1 for its own failed checks;
# delegated build or runtime commands may return their own nonzero exit.
#
#   scripts/build-agent-kit.sh            # prints the archive's path
#   REPLAN_AGENT_KIT_PURPOSE="work on project X" scripts/build-agent-kit.sh
#   REPLAN_AGENT_KIT_DIR=dist scripts/build-agent-kit.sh
set -euo pipefail

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd -P)"
. "$ROOT_DIR/scripts/lib/envelope.sh"
replan_help "$0" "$@"
replan_require_no_args_text "build-agent-kit.sh" "$@"
OUT_DIR="${REPLAN_AGENT_KIT_DIR:-$ROOT_DIR/dist}"
TARGET="${REPLAN_AGENT_KIT_TARGET:-linux/amd64}"
case "$TARGET" in
  linux/amd64|linux/arm64|windows/amd64) ;;
  *) printf 'unsupported REPLAN_AGENT_KIT_TARGET: %s\n' "$TARGET" >&2; exit 8 ;;
esac

# The helpers an outside agent needs; plugin builds and runtime checks stay
# in the repository.
SCRIPTS="
accept-task.sh
accept-openproject-soft-drift.sh
agent-session-consumption.sh
apply-openproject-bootstrap.sh
apply-openproject-relations.sh
backfill-openproject-status-history.sh
build-openproject-live-overlay.sh
check-openproject-drift.sh
check-openproject-live-alignment.sh
check-resource-schedule-drift.sh
explain-resource-overload.sh
github-actions-run-minutes.sh
openproject-operator-report.sh
openproject-wiki.sh
openproject-work-package-toolkit.sh
plan-openproject-bootstrap.sh
plan-resource-demand-calibration.sh
publish-openproject-overlay.sh
push-openproject-date-drift.sh
push-openproject-description-drift.sh
push-openproject-status-drift.sh
review-resource-pool.sh
validate-openproject-live.sh
"
LIBS="
accept_task.py
accept_openproject_soft_drift.py
agent_session_consumption.py
apply_openproject_bootstrap.py
apply_openproject_relations.py
backfill_openproject_status_history.py
check_openproject_drift.py
check_openproject_live_alignment.py
check_resource_schedule_drift.py
envelope.sh
envelope_check.py
explain_resource_overload.py
github_actions_run_minutes.py
helper_envelope.py
import_candidates.py
load-dotenv.sh
platform.sh
platform_compat.py
settings.list
environment-only-settings.list
openproject_http.py
openproject_bindings.py
openproject_description.py
openproject_import_failure.py
openproject_live_overlay.py
openproject_operator_report.py
openproject_rescheduling.py
openproject_source_profile.py
openproject_status_map.json
openproject_status_map.py
openproject_working_days.py
openproject_wiki.py
openproject_work_package_toolkit.py
plan_openproject_bootstrap.py
plan_resource_demand_calibration.py
push_openproject_date_drift.py
push_openproject_description_drift.py
push_openproject_status_drift.py
replan_workload.py
review_resource_pool.py
"

# Python 3.9 and 3.10 search the working directory first for -m. Anchor
# relative output at the caller before switching to the trusted module directory.
case "$OUT_DIR" in
  /*|[A-Za-z]:[\\/]*|\\\\*) ;;
  *) OUT_DIR="$PWD/$OUT_DIR" ;;
esac
cd "$ROOT_DIR/scripts/lib"
PYTHONPATH="$ROOT_DIR/scripts/lib${PYTHONPATH:+:$PYTHONPATH}" \
  replan_python -m build_agent_kit "$(replan_py_path "$OUT_DIR")" "$TARGET" "$SCRIPTS" "$LIBS"
