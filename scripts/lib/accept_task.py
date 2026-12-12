"""Resumable, dry-run-first acceptance chain for one RePlan task."""
import json
import hashlib
import math
import os
import re
import subprocess
from datetime import datetime
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError

import yaml
from platform_compat import (
    TempPathTooLong,
    copy_project_tree,
    resolve_windows_executable,
    shell_script_command,
)

import helper_envelope
from openproject_http import Settings


COMMAND = "accept-task"
REASON = "Task accepted by the operator"
DECISION_MARKER = "\nRePlan acceptance v1: "
TERMINAL_DEMAND_STATUSES = {"consumed", "released", "cancelled", "superseded"}


parser = helper_envelope.internal_parser(COMMAND)
parser.add_argument("--root-dir", required=True)
parser.add_argument("--tmp-dir", required=True)
parser.add_argument("--replan-bin", required=True)
args = parser.parse_args()
args.replan_bin = resolve_windows_executable(args.replan_bin)

mode = "apply" if os.environ.get("REPLAN_APPLY") == "1" else "dry_run"
partial_apply = helper_envelope.PartialApply()
helper_envelope.guard(
    COMMAND,
    mode,
    partial_apply=partial_apply,
    partial_next_steps=(
        "Inspect applied_so_far and failed_step, then run accept-task again.",
        "The helper recomputes every done-state from RePlan and OpenProject.",
    ),
)


class StepFailure(RuntimeError):
    def __init__(self, message, *, code="accept_task_step_failed", exit_code=1, answer=None):
        super().__init__(message)
        self.code = code
        self.exit_code = exit_code
        self.answer = answer or {}


def load_yaml(path):
    with open(path, encoding="utf-8") as stream:
        return yaml.safe_load(stream) or {}


def documents(directory, key):
    if not os.path.isdir(directory):
        return []
    items = []
    for name in sorted(os.listdir(directory)):
        if name.endswith((".yaml", ".yml")):
            items.extend(load_yaml(os.path.join(directory, name)).get(key) or [])
    return items


def diagnostic(code, message, kind="", target_id=""):
    return helper_envelope.diagnostic(code, message, "error", kind, target_id)


def warning(code, message, kind="", target_id=""):
    return helper_envelope.diagnostic(code, message, "warning", kind, target_id)


def refuse(code, message, exit_code, *, kind="", target_id="", extra=None):
    out = {
        "ok": False,
        "command": COMMAND,
        "mode": "invalid",
        "errors": [diagnostic(code, message, kind, target_id)],
    }
    if extra:
        out.update(extra)
    helper_envelope.emit(out, exit_code, mode)


def slug(value):
    value = re.sub(r"[^A-Za-z0-9]+", "-", value).strip("-").lower()
    return value or "unknown"


def default_evidence_id(task_id):
    parts = task_id.split(".")
    namespace = slug(parts[1]) if len(parts) >= 3 else "task"
    task_part = ".".join(parts[2:]) if len(parts) >= 3 else task_id.removeprefix("task.")
    return f"evidence.{namespace}.accept-{slug(task_part)}"


def parse_rfc3339(value):
    candidate = value[:-1] + "+00:00" if value.endswith("Z") else value
    try:
        parsed = datetime.fromisoformat(candidate)
    except ValueError:
        parsed = None
    if parsed is None or parsed.tzinfo is None or parsed.utcoffset() is None:
        refuse("invalid_accept_at", f"REPLAN_ACCEPT_AT {value!r} must be RFC3339 with an offset", 8, kind="env", target_id="REPLAN_ACCEPT_AT")
    return parsed


def parse_amount(value, *, setting="REPLAN_ACCEPT_CI_MINUTES", code="invalid_accept_ci_minutes"):
    try:
        amount = float(value)
    except ValueError:
        amount = math.nan
    if not math.isfinite(amount) or amount < 0:
        refuse(code, f"{setting} must be a finite number zero or greater", 8, kind="env", target_id=setting)
    return amount


def display_amount(value):
    return str(int(value)) if float(value).is_integer() else format(value, ".15g")


def replace_project(command, project):
    result = list(command)
    index = result.index("--project") + 1
    result[index] = project
    return result


def with_write_choice(command, choice):
    return [arg for arg in command if arg not in {"--dry-run", "--apply"}] + [choice]


def run_json(command, *, env=None, allow_skipped=False):
    proc = subprocess.run(command, capture_output=True, text=True, env=env)
    try:
        answer = json.loads(proc.stdout)
    except (TypeError, ValueError):
        raise StepFailure(
            f"command did not return JSON: {command[0]} (exit {proc.returncode})",
            exit_code=proc.returncode or helper_envelope.EXIT["general"],
        )
    if proc.returncode != 0 or (answer.get("ok") is not True and not (allow_skipped and answer.get("mode") == "skipped")):
        errors = answer.get("errors") or []
        code = errors[0].get("code", "accept_task_step_failed") if errors else "accept_task_step_failed"
        message = errors[0].get("message", f"command failed with exit {proc.returncode}") if errors else f"command failed with exit {proc.returncode}"
        raise StepFailure(message, code=code, exit_code=proc.returncode or helper_envelope.EXIT["attention"], answer=answer)
    return answer


def preflight_json(command, *, env=None):
    """Run one validation/read command and preserve its public failure code."""
    try:
        return run_json(command, env=env)
    except StepFailure as exc:
        extra = {"failed_command": command}
        if exc.answer:
            extra["failed_command_result"] = exc.answer
        refuse(exc.code, str(exc), exc.exit_code, extra=extra)


def step(number, name, state, reason, command=None, **extra):
    item = {"step": number, "name": name, "state": state, "reason": reason}
    if command:
        item["command"] = command
    item.update(extra)
    return item


def actual_id(task_id, resource_id, occurred_at):
    compact = occurred_at.replace("-", "").replace(":", "").replace("+", "")
    if "." in compact:
        compact = compact.split(".", 1)[0]
    if "Z" in compact:
        compact = compact.split("Z", 1)[0] + "Z"
    return f"actual.{slug(task_id.removeprefix('task.'))}.{slug(resource_id.removeprefix('resource.'))}.{compact}.work-consumed"


def action_for(command, number, name, reason, **extra):
    return step(number, name, "would_run", reason, command, **extra)


def conflict(message):
    refuse("acceptance_conflict", message, helper_envelope.EXIT["attention"],
           kind="evidence", target_id=evidence_id)


def ref(kind, identifier):
    return {"kind": kind, "id": identifier}


def read_decision():
    matches = [item for item in evidence_items if item.get("id") == evidence_id]
    target = ref("task", task_id)
    if len(matches) > 1:
        conflict("Multiple evidence records have this acceptance id")
    external = not matches and tracking_status == "accepted"
    for item in evidence_items:
        if item.get("id") == evidence_id or item.get("subtype") != "operator_acceptance":
            continue
        if external and DECISION_MARKER not in str(item.get("summary", "")):
            continue
        if target in (item.get("targets") or []):
            conflict("Another acceptance decision already targets this task")
    if not matches:
        return None, {}
    decision = matches[0]
    expected = {"type": "decision", "subtype": "operator_acceptance", "source": "chat",
                "confidence": "observed", "targets": [target], "actor_ref": ref("actor", accepted_by)}
    for key, value in expected.items():
        if decision.get(key) != value:
            conflict(f"Acceptance evidence has a different or missing {key}")
    observed = decision.get("observed_at")
    if not isinstance(observed, str) or not observed or (accept_at and observed != accept_at):
        conflict("Missing or conflicting acceptance timestamp")
    stored = decision.get("summary")
    if not isinstance(stored, str):
        conflict("Missing acceptance summary")
    if DECISION_MARKER not in stored:
        return decision, {}
    try:
        details = json.loads(stored.rsplit(DECISION_MARKER, 1)[1])
    except ValueError:
        conflict("Unreadable acceptance details")
    if (not isinstance(details, dict) or not isinstance(details.get("recorder"), str)
            or details["recorder"] not in actor_ids):
        conflict("Incomplete acceptance details")
    return decision, details


def consumption(demand, amount, measurement):
    if (demand.get("task_ref") != ref("task", task_id)
            or demand["resource_ref"].get("kind") != "resource"
            or sum(item.get("id") == demand["id"] for item in demands) != 1):
        conflict("Invalid or ambiguous consumption demand")
    return {"demand": demand["id"], "resource": demand["resource_ref"]["id"],
            "amount": display_amount(amount), "unit": demand["unit"], "measurement": measurement}


def acceptance_date():
    config = load_yaml(os.path.join(project, ".replan", "project.yaml"))
    timezone = config["project"].get("timezone")
    try:
        local = accepted_time.astimezone(ZoneInfo(timezone)) if timezone else accepted_time
    except ZoneInfoNotFoundError:
        # Some agent kits have Go's embedded timezone data only.
        return None
    return local.date().isoformat()


def recorded_consumptions(effects):
    """Resolve both id collisions and evidence-linked effects before planning writes."""
    expected = {effect["demand"]: effect for effect in effects}
    ids = {actual_id(task_id, effect["resource"], accept_at): effect["demand"] for effect in effects}
    if len(ids) != len(effects) or len(expected) != len(effects):
        conflict("Acceptance consumptions would collide")
    if evidence_exists and not details and tracking_status == "review_ready" and not ci_minutes and not ci_run_ids:
        conflict("Legacy evidence cannot establish whether stated CI is still owed")
    status_date = acceptance_date() if evidence_exists and effects else None
    found = {}
    for item in actual_items:
        identifier = item.get("id")
        refs = item.get("evidence_refs") or []
        demand = (item.get("demand_ref") or {}).get("id")
        linked = any(entry.get("id") == evidence_id for entry in refs if isinstance(entry, dict))
        same_event = demand in expected and item.get("occurred_at") == accept_at
        if not (linked or identifier in ids or same_event):
            continue
        if (not evidence_exists or not identifier or demand not in expected or demand in found
                or ids.get(identifier, demand) != demand):
            conflict(f"Unexpected or ambiguous acceptance actual {identifier}")
        effect = expected[demand]
        fields = {
            "type": "work_consumed", "task_ref": ref("task", task_id),
            "demand_ref": ref("resource_demand", demand), "resource_ref": ref("resource", effect["resource"]),
            "evidence_refs": [ref("evidence", evidence_id)], "occurred_at": accept_at,
            "unit": effect["unit"], "measurement": effect["measurement"], "amount": float(effect["amount"]),
        }
        if decision_recorder:
            fields["accepted_by"] = ref("actor", decision_recorder)
        if any(key in item for key in ("corrects_ref", "corrected_amount", "corrected_status_date")):
            conflict(f"Unexpected correction fields on {identifier}")
        if status_date:
            fields["status_date"] = status_date
        for key, value in fields.items():
            if item.get(key) != value or isinstance(item.get(key), bool):
                conflict(f"Acceptance actual {identifier} conflicts on {key}")
        found[demand] = identifier
    for item in actual_items:
        if (item.get("corrects_ref") or {}).get("id") in found.values():
            conflict("Acceptance consumption has a correction and needs manual review")
    if len(set(found.values())) != len(found):
        conflict("Acceptance consumptions share an actual id")
    if evidence_exists and len(found) != len(expected) and (not details or tracking_status == "accepted"):
        conflict("Cannot infer missing consumption from legacy or completed acceptance")
    return found


project = os.path.abspath(os.environ["REPLAN_PROJECT"])
task_id = os.environ["REPLAN_TASK"].strip()
accepted_by = os.environ["REPLAN_ACCEPTED_BY"].strip()
recorder = os.environ.get("REPLAN_ACTOR", "").strip()
summary = os.environ["REPLAN_ACCEPT_SUMMARY"].strip()
accept_at = os.environ.get("REPLAN_ACCEPT_AT", "").strip()
ci_minutes = parse_amount(os.environ.get("REPLAN_ACCEPT_CI_MINUTES", "0").strip() or "0")
ci_runs_text = os.environ.get("REPLAN_ACCEPT_CI_RUNS", "").strip()
ci_run_ids = [value.strip() for value in ci_runs_text.split(",") if value.strip()]
review_minutes = parse_amount(
    os.environ.get("REPLAN_ACCEPT_REVIEW_MINUTES", "0").strip() or "0",
    setting="REPLAN_ACCEPT_REVIEW_MINUTES", code="invalid_accept_review_minutes",
)
review_demand_override = os.environ.get("REPLAN_ACCEPT_REVIEW_DEMAND", "").strip()
evidence_id = os.environ.get("REPLAN_ACCEPT_EVIDENCE_ID", "").strip() or default_evidence_id(task_id)

if ci_runs_text and not ci_run_ids:
    refuse("invalid_accept_ci_runs", "REPLAN_ACCEPT_CI_RUNS must contain one or more comma-separated run ids", 8, kind="env", target_id="REPLAN_ACCEPT_CI_RUNS")
if ci_run_ids and ci_minutes != 0:
    refuse(
        "conflicting_ci_settings",
        "REPLAN_ACCEPT_CI_RUNS and a nonzero REPLAN_ACCEPT_CI_MINUTES cannot be used together",
        8, kind="env", target_id="REPLAN_ACCEPT_CI_RUNS",
    )

if not summary:
    refuse("missing_setting", "required setting not set: REPLAN_ACCEPT_SUMMARY", 8, kind="env", target_id="REPLAN_ACCEPT_SUMMARY", extra={"missing_settings": ["REPLAN_ACCEPT_SUMMARY"]})
if mode == "apply" and not recorder:
    refuse("missing_setting", "REPLAN_ACTOR is required when REPLAN_APPLY=1", 8, kind="env", target_id="REPLAN_ACTOR", extra={"missing_settings": ["REPLAN_ACTOR"]})

try:
    tasks = load_yaml(os.path.join(project, "canonical", "tasks.yaml")).get("tasks") or []
    demands = load_yaml(os.path.join(project, "canonical", "resource_demands.yaml")).get("resource_demands") or []
    actors = load_yaml(os.path.join(project, "canonical", "actors.yaml")).get("actors") or []
    resources = load_yaml(os.path.join(project, "canonical", "resources.yaml")).get("resources") or []
except FileNotFoundError as exc:
    refuse("project_file_not_found", str(exc), 4, kind="project", target_id=project)

task = next((item for item in tasks if item.get("id") == task_id), None)
if task is None:
    refuse("task_not_found", f"task {task_id} was not found", 4, kind="task", target_id=task_id)
actor_ids = {item.get("id") for item in actors}
for actor_id, setting in ((accepted_by, "REPLAN_ACCEPTED_BY"), (recorder, "REPLAN_ACTOR")):
    if actor_id and actor_id not in actor_ids:
        refuse("actor_not_found", f"actor {actor_id} from {setting} was not found", 2, kind="actor", target_id=actor_id)

actor = next(item for item in actors if item.get("id") == accepted_by)
resource_by_id = {item.get("id"): item for item in resources if item.get("id")}

tracking_status = task.get("tracking_status", "")
if tracking_status not in {"review_ready", "accepted"}:
    refuse(
        "task_not_review_ready",
        f"task {task_id} has tracking status {tracking_status!r}; only review_ready or accepted can enter the acceptance chain",
        helper_envelope.EXIT["attention"],
        kind="task",
        target_id=task_id,
        extra={"task_status": tracking_status},
    )

evidence_items = documents(os.path.join(project, "evidence"), "evidence")
decision, details = read_decision()
evidence_exists = decision is not None
accept_at = decision["observed_at"] if evidence_exists else accept_at or datetime.now().astimezone().isoformat(timespec="seconds")
accepted_time = parse_rfc3339(accept_at)
decision_recorder = recorder or details.get("recorder", "")
actual_items = documents(os.path.join(project, "actuals"), "actuals")
task_demands = [item for item in demands if (item.get("task_ref") or {}).get("id") == task_id]
active_task_demands = [item for item in task_demands if item.get("status", "active") not in TERMINAL_DEMAND_STATUSES]

github_minutes_result = None
if details and details.get("runs") != ci_run_ids:
    conflict("CI run ids differ from the recorded acceptance")
if ci_run_ids:
    if len(set(ci_run_ids)) != len(ci_run_ids):
        conflict("Duplicate CI run ids")
    minutes_helper = shell_script_command(os.path.join(args.root_dir, "scripts", "github-actions-run-minutes.sh"))
    minutes_command = list(minutes_helper)
    repository = os.environ.get("REPLAN_GITHUB_REPOSITORY", "").strip()
    if repository:
        minutes_command.extend(["--repo", repository])
    for run_id in ci_run_ids:
        minutes_command.extend(["--run", run_id])
    github_minutes_result = preflight_json(minutes_command)
    runs = github_minutes_result.get("runs") or []
    if [str(run.get("id")) for run in runs] != ci_run_ids:
        conflict("Measured GitHub Actions run ids differ from the requested runs")
    ci_minutes = parse_amount(str((github_minutes_result.get("totals") or {}).get("billable_minutes")))

ci_demands = [item for item in task_demands if item.get("unit") == "ci_minutes"]
if ci_minutes and len(ci_demands) != 1:
    code = "ci_minutes_demand_not_found" if not ci_demands else "ambiguous_ci_minutes_demand"
    refuse(code, f"task {task_id} must have exactly one ci_minutes demand when REPLAN_ACCEPT_CI_MINUTES is nonzero; found {len(ci_demands)}", 2, kind="task", target_id=task_id)
if ci_minutes and not (ci_demands[0].get("resource_ref") or {}).get("id"):
    refuse("ci_minutes_resource_not_found", f"ci_minutes demand {ci_demands[0].get('id', '')} has no concrete resource_ref", 2, kind="resource_demand", target_id=ci_demands[0].get("id", ""))

review_demand = None
review_resource_id = ""
review_amount = 0
if review_minutes > 0:
    if not review_demand_override and details.get("review"):
        if not isinstance(details["review"], dict):
            conflict("Invalid recorded review demand")
        review_demand_override = details["review"].get("demand")
    if review_demand_override:
        review_demand = next((item for item in task_demands if item.get("id") == review_demand_override), None)
        if review_demand is None:
            refuse(
                "review_demand_ambiguous",
                f"REPLAN_ACCEPT_REVIEW_DEMAND {review_demand_override!r} is not a demand of task {task_id}",
                2, kind="resource_demand", target_id=review_demand_override,
                extra={"review_demand_candidates": [item.get("id", "") for item in active_task_demands]},
            )
    else:
        review_choice_demands = active_task_demands
        if evidence_exists or tracking_status == "accepted":
            # Legacy evidence can predate some or all demand closures.
            review_choice_demands = task_demands
        linked_ids = set()
        actor_resource_id = (actor.get("resource_ref") or {}).get("id", "")
        if actor_resource_id:
            linked_ids.add(actor_resource_id)
        linked_ids.update(
            item.get("id", "") for item in resources
            if (item.get("actor_ref") or {}).get("id") == accepted_by and item.get("id")
        )
        if linked_ids:
            candidates = [
                item for item in review_choice_demands
                if (item.get("resource_ref") or {}).get("id") in linked_ids
            ]
        else:
            candidates = [
                item for item in review_choice_demands
                if item.get("resource_class") == "human"
                and item.get("unit") in {"hours", "review_hours"}
                and (item.get("resource_ref") or {}).get("id")
            ]
        if len(candidates) != 1:
            names = [item.get("id", "") for item in candidates]
            refuse(
                "review_demand_ambiguous",
                f"task {task_id} has {len(candidates)} qualifying review demands for {accepted_by}: {', '.join(names) if names else '(none)'}",
                2, kind="task", target_id=task_id,
                extra={"review_demand_candidates": names},
            )
        review_demand = candidates[0]
    review_resource_id = (review_demand.get("resource_ref") or {}).get("id", "")
    review_resource = resource_by_id.get(review_resource_id)
    if not review_resource_id or not review_resource or review_resource.get("class") != "human":
        refuse(
            "review_demand_ambiguous",
            f"review demand {review_demand.get('id', '')} must target one concrete human resource",
            2, kind="resource_demand", target_id=review_demand.get("id", ""),
            extra={"review_demand_candidates": [review_demand.get("id", "")]},
        )
    review_unit = review_demand.get("unit", "")
    if review_unit not in {"hours", "review_hours"}:
        refuse(
            "review_unit_unsupported",
            f"review demand {review_demand.get('id', '')} uses unsupported unit {review_unit!r}; expected hours or review_hours",
            2, kind="resource_demand", target_id=review_demand.get("id", ""),
        )
    review_amount = round(review_minutes / 60, 2)
    if review_amount == 0:
        refuse(
            "invalid_accept_review_minutes",
            "REPLAN_ACCEPT_REVIEW_MINUTES is too small to represent after conversion to hours rounded to 2 decimals",
            8, kind="env", target_id="REPLAN_ACCEPT_REVIEW_MINUTES",
        )

evidence_sentences = []
if ci_run_ids:
    evidence_sentences.append(
        f"CI measured from GitHub Actions runs {', '.join(ci_run_ids)}: {display_amount(ci_minutes)} billable minutes."
    )
if review_minutes > 0:
    evidence_sentences.append(f"Review time stated by {accepted_by}: {display_amount(review_minutes)} minutes.")
if evidence_sentences:
    summary = " ".join([summary, *evidence_sentences])

ci_effect = consumption(ci_demands[0], ci_minutes, "measured" if ci_run_ids else "stated") if ci_minutes else None
review_effect = consumption(review_demand, review_amount, "stated") if review_minutes else None
if not evidence_exists or details:
    # Keep the decision in the same atomic evidence write, including the
    # selections needed when a later invocation sees only closed demands.
    identity = {
        "task": task_id, "evidence": evidence_id, "at": accept_at, "by": accepted_by,
        "recorder": decision_recorder or accepted_by, "ci": ci_effect, "review": review_effect,
        "ci_minutes": ci_minutes, "review_minutes": review_minutes, "runs": ci_run_ids,
    }
    if ci_run_ids:
        identity["repository_sha256"] = hashlib.sha256(github_minutes_result["repository"].encode()).hexdigest()
    summary += DECISION_MARKER + json.dumps(identity, sort_keys=True, separators=(",", ":"))
if evidence_exists and decision["summary"] != summary:
    conflict("Acceptance decision differs from the recorded summary, actors, demands or amounts")
recorded = {}
if evidence_exists or tracking_status != "accepted":
    recorded = recorded_consumptions([effect for effect in (ci_effect, review_effect) if effect])

settings = Settings.from_env(root_dir=args.root_dir)
token_missing = not settings.token
if mode == "apply" and token_missing:
    refuse("token_env_not_set", f"{settings.token_env} is not set; nothing was applied", 8, kind="env", target_id=settings.token_env, extra={"token_env": settings.token_env})
if mode == "apply" and not settings.from_file and not settings.base_url:
    refuse("missing_setting", "REPLAN_OPENPROJECT_BASE_URL is required under apply", 8, kind="env", target_id="REPLAN_OPENPROJECT_BASE_URL", extra={"missing_settings": ["REPLAN_OPENPROJECT_BASE_URL"]})

toolkit_path = os.path.join(args.root_dir, "scripts", "openproject-work-package-toolkit.sh")
overlay_build_path = os.path.join(args.root_dir, "scripts", "build-openproject-live-overlay.sh")
overlay_publish_path = os.path.join(args.root_dir, "scripts", "publish-openproject-overlay.sh")
toolkit = shell_script_command(toolkit_path)
overlay_build = shell_script_command(overlay_build_path)
overlay_publish = shell_script_command(overlay_publish_path)
base = [args.replan_bin]
common_actual = ["--evidence", evidence_id, "--actor", decision_recorder or accepted_by, "--occurred-at", accept_at, "--format", "json"]

evidence_command = base + [
    "evidence", "add", "--project", project, "--id", evidence_id,
    "--type", "decision", "--subtype", "operator_acceptance", "--source", "chat",
    "--actor", accepted_by, "--observed-at", accept_at, "--confidence", "observed",
    "--summary", summary, "--target", f"task:{task_id}", "--format", "json", "--apply",
]

planned = []
pending = []
if evidence_exists:
    planned.append(step(1, "record_acceptance_evidence", "already_done", f"evidence {evidence_id} already exists", evidence_command))
else:
    item = action_for(evidence_command, 1, "record_acceptance_evidence", "acceptance evidence is absent", evidence_id=evidence_id)
    planned.append(item)
    pending.append(item)

ci_actual_id = ""
if ci_minutes == 0:
    reason = "measured GitHub Actions runs used 0 billable minutes" if ci_run_ids else "REPLAN_ACCEPT_CI_MINUTES is 0"
    planned.append(step(2, "record_ci_minutes", "skipped", reason, source="measured" if ci_run_ids else "stated", ci_minutes=ci_minutes, run_ids=ci_run_ids))
else:
    ci_demand = ci_demands[0]
    resource_id = ci_demand["resource_ref"]["id"]
    ci_actual_id = actual_id(task_id, resource_id, accept_at)
    ci_command = base + [
        "actual", "add-consumption", "--project", project, "--task", task_id,
        "--demand", ci_demand["id"], "--resource", resource_id,
        "--amount", display_amount(ci_minutes), "--unit", "ci_minutes",
        "--measurement", "measured" if ci_run_ids else "stated",
        *common_actual, "--apply",
    ]
    if ci_demand["id"] in recorded:
        ci_actual_id = recorded[ci_demand["id"]]
        planned.append(step(2, "record_ci_minutes", "already_done", f"actual {ci_actual_id} already exists", ci_command, actual_id=ci_actual_id, source="measured" if ci_run_ids else "stated", ci_minutes=ci_minutes, run_ids=ci_run_ids))
    else:
        item = action_for(ci_command, 2, "record_ci_minutes", "nonzero CI consumption has not been recorded", demand_id=ci_demand["id"], actual_id=ci_actual_id, source="measured" if ci_run_ids else "stated", ci_minutes=ci_minutes, run_ids=ci_run_ids)
        planned.append(item)
        pending.append(item)

review_actual_id = ""
if review_minutes == 0:
    planned.append(step(2.5, "record_review_minutes", "skipped", "REPLAN_ACCEPT_REVIEW_MINUTES is 0", review_minutes=0))
else:
    review_actual_id = recorded.get(review_demand["id"], actual_id(task_id, review_resource_id, accept_at))
    review_command = base + [
        "actual", "add-consumption", "--project", project, "--task", task_id,
        "--demand", review_demand["id"], "--resource", review_resource_id,
        "--amount", display_amount(review_amount), "--unit", review_demand["unit"],
        "--measurement", "stated",
        *common_actual, "--apply",
    ]
    review_extra = {
        "demand_id": review_demand["id"], "actual_id": review_actual_id,
        "review_minutes": review_minutes, "amount": review_amount,
        "unit": review_demand["unit"], "resource_id": review_resource_id,
    }
    if review_demand["id"] in recorded:
        planned.append(step(2.5, "record_review_minutes", "already_done", f"actual {review_actual_id} already exists", review_command, **review_extra))
    else:
        item = action_for(review_command, 2.5, "record_review_minutes", "stated review time has not been recorded", **review_extra)
        planned.append(item)
        pending.append(item)

active_demands = active_task_demands
for demand in active_demands:
    remaining = demand.get("remaining_amount", demand.get("planned_amount"))
    if remaining is not None and float(remaining) > 0:
        command = base + [
            "actual", "set-remaining", "--project", project, "--demand", demand["id"],
            "--amount", "0", "--unit", demand.get("unit", ""), "--reason", REASON,
            *common_actual, "--apply",
        ]
        item = action_for(command, 3, "zero_remaining", f"demand remaining is {remaining}", demand_id=demand["id"])
        planned.append(item)
        pending.append(item)
    else:
        command = base + [
            "actual", "set-remaining", "--project", project, "--demand", demand["id"],
            "--amount", "0", "--unit", demand.get("unit", ""), "--reason", REASON,
            *common_actual, "--apply",
        ]
        planned.append(step(3, "zero_remaining", "already_done", "remaining amount is already 0", command, demand_id=demand["id"]))

for demand in task_demands:
    command = base + [
        "actual", "close-demand", "--project", project, "--demand", demand["id"],
        "--status", "consumed", "--reason", REASON, *common_actual, "--apply",
    ]
    if demand.get("status") == "consumed":
        planned.append(step(4, "close_demand", "already_done", "demand status is consumed", command, demand_id=demand["id"]))
    elif demand.get("status", "active") in TERMINAL_DEMAND_STATUSES:
        planned.append(step(4, "close_demand", "skipped", f"demand has terminal status {demand.get('status')}", command, demand_id=demand["id"]))
    else:
        item = action_for(command, 4, "close_demand", f"demand status is {demand.get('status', 'active')}", demand_id=demand["id"])
        planned.append(item)
        pending.append(item)

status_command = base + [
    "actual", "add-status", "--project", project, "--task", task_id,
    "--status", "accepted", "--evidence", evidence_id, "--actor", accepted_by,
    "--occurred-at", accept_at, "--format", "json", "--apply",
]
if tracking_status == "accepted":
    planned.append(step(5, "accept_tracking_status", "already_done", "task tracking status is accepted", status_command))
else:
    item = action_for(status_command, 5, "accept_tracking_status", "task tracking status is review_ready")
    planned.append(item)
    pending.append(item)

# An accepted task without this chain's evidence predates or bypassed this
# helper. Respect it as a no-op instead of manufacturing retrospective facts.
if tracking_status == "accepted" and not evidence_exists:
    for number, name in ((6, "record_actual_window"), (7, "update_openproject_dates"), (8, "suggest_dependencies"), (9, "update_openproject_status"), (10, "refresh_overlay")):
        planned.append(step(number, name, "skipped", "task was already accepted without this acceptance evidence"))
    helper_envelope.emit({
        "ok": True,
        "command": COMMAND,
        "mode": mode,
        "project_path": project,
        "task_id": task_id,
        "evidence_id": evidence_id,
        "accept_at": accept_at,
        "no_op": True,
        "actions": planned,
        "counts": {"planned": 0, "already_done": len([item for item in planned if item["state"] == "already_done"]), "skipped": len([item for item in planned if item["state"] == "skipped"]), "applied": 0},
        "operator_next_steps": [],
    }, 0, mode)

# Preflight steps 1-5 in order against a disposable copy. Each pending CLI
# mutation is called with --dry-run, then applied only to the copy so later
# dry-runs see the evidence and lifecycle state they will receive in reality.
scratch = os.path.join(args.tmp_dir, "p")
try:
    copy_project_tree(project, scratch)
except TempPathTooLong as exc:
    refuse(
        exc.code,
        str(exc),
        helper_envelope.EXIT["usage"],
        kind="path",
        target_id=exc.relative_path,
        extra={"path_length": exc.length, "longest_relative_path": exc.relative_path},
    )
for item in pending:
    if item["step"] > 5:
        continue
    dry_command = with_write_choice(replace_project(item["command"], scratch), "--dry-run")
    item["cli_dry_run"] = preflight_json(dry_command)
    preflight_json(with_write_choice(replace_project(item["command"], scratch), "--apply"))

actual_window_command = base + [
    "task", "record-actual-window", "--project", project, "--task", task_id,
    "--actor", recorder or accepted_by, "--evidence", evidence_id,
    "--reason", REASON, "--occurred-at", accept_at, "--format", "json", "--apply",
]
actual_window_preview_command = with_write_choice(replace_project(actual_window_command, scratch), "--dry-run")
actual_window_warning = None
try:
    actual_window_preview = run_json(actual_window_preview_command)
except StepFailure as exc:
    if exc.code != "actual_window_unknown":
        extra = {"failed_command": actual_window_preview_command}
        if exc.answer:
            extra["failed_command_result"] = exc.answer
        refuse(exc.code, str(exc), exc.exit_code, extra=extra)
    actual_window_preview = exc.answer
    actual_window_step = step(6, "record_actual_window", "skipped", str(exc), actual_window_command, cli_dry_run=actual_window_preview)
    actual_window_warning = warning("actual_window_unknown", f"task {task_id} has no actual dates; recording its actual window was skipped", "task", task_id)
else:
    actual_window_result = actual_window_preview.get("result") or {}
    if actual_window_result.get("changed"):
        actual_window_step = action_for(actual_window_command, 6, "record_actual_window", "derived actual dates differ from the planned dates", cli_dry_run=actual_window_preview)
        preflight_json(with_write_choice(actual_window_preview_command, "--apply"))
    else:
        actual_window_step = step(6, "record_actual_window", "already_done", "planned dates already match the derived actual window", actual_window_command, cli_dry_run=actual_window_preview)
planned.append(actual_window_step)

proposal_preview_command = base + ["proposal", "suggest-dependencies", "--project", scratch, "--task", task_id, "--actor", recorder or accepted_by, "--dry-run", "--format", "json"]
proposal_preview = preflight_json(proposal_preview_command)
proposal_preview_result = proposal_preview.get("result") or {}
proposal_ids = [item.get("id") for item in proposal_preview_result.get("proposals") or [] if item.get("id")]
out_of_scope_candidates = proposal_preview_result.get("out_of_scope_candidates", 0)
proposal_command = base + ["proposal", "suggest-dependencies", "--project", project, "--task", task_id, "--write-candidates", "--actor", recorder or accepted_by, "--format", "json"]
if proposal_ids:
    proposal_step = action_for(proposal_command, 8, "suggest_dependencies", f"{len(proposal_ids)} new proposal candidate(s) are available", proposal_ids=proposal_ids, cli_dry_run=proposal_preview)
else:
    proposal_step = step(8, "suggest_dependencies", "already_done", "no new dependency proposal candidates", proposal_command, proposal_ids=[], cli_dry_run=proposal_preview)

toolkit_dry_env = dict(os.environ)
toolkit_dry_env.pop("REPLAN_APPLY", None)
if mode == "apply" and settings.from_file:
    refuse("apply_not_allowed_with_fixture", "Acceptance needs a live work package under apply", 2)
if not token_missing or settings.from_file:
    toolkit_dry_env["REPLAN_INTERNAL_ACCEPT_INSPECT"] = "1"
    inspect_command = toolkit + ["work-package", "inspect", "--task", task_id]
    inspect = preflight_json(inspect_command, env=toolkit_dry_env)
    rows = inspect.get("items") or []
    if len(rows) != 1:
        refuse("openproject_work_package_count", f"task {task_id} must resolve to exactly one OpenProject work package; found {len(rows)}", 2, kind="task", target_id=task_id)
    wp = rows[0]
    if not settings.from_file:
        if not wp.get("expectation") or not wp.get("title") or wp["title"] != task.get("title"):
            refuse("stale_openproject_binding", "Bound work package does not match the task.",
                   helper_envelope.EXIT["attention"],
                   extra={"operator_next_steps": [helper_envelope.OpenProjectWriteGuard.guidance]})
        expectation = wp["expectation"]
        toolkit_dry_env["REPLAN_INTERNAL_ACCEPT_WP"] = json.dumps(expectation)
actual_window_result = actual_window_preview.get("result") or {}
actual_start = actual_window_result.get("new_planned_start", "")
actual_finish = actual_window_result.get("new_planned_finish", "")
date_command = toolkit + ["work-package", "update-dates", "--task", task_id, "--start-date", actual_start, "--due-date", actual_finish]
if actual_window_step["state"] == "skipped":
    date_step = step(7, "update_openproject_dates", "skipped", "the actual window is unknown", date_command)
elif token_missing:
    date_step = step(7, "update_openproject_dates", "skipped", f"{settings.token_env} is not set", date_command)
else:
    # Compare with OpenProject even when RePlan already holds the window: a
    # rerun after a failed date push must still push it.
    date_preview = preflight_json(date_command, env=toolkit_dry_env)
    date_actions = date_preview.get("actions") or []
    if date_preview.get("no_op") or (date_actions and date_actions[0].get("from_start_date") == actual_start and date_actions[0].get("from_due_date") == actual_finish):
        date_step = step(7, "update_openproject_dates", "already_done", "OpenProject dates already match the derived actual window", date_command, cli_dry_run=date_preview)
    else:
        date_step = action_for(date_command, 7, "update_openproject_dates", "OpenProject dates differ from the derived actual window", cli_dry_run=date_preview)
planned.append(date_step)
planned.append(proposal_step)

op_step = None
if token_missing and not settings.from_file:
    op_step = step(9, "update_openproject_status", "skipped", f"{settings.token_env} is not set", toolkit + ["work-package", "update-status", "--task", task_id, "--status", "accepted"])
else:
    update_command = toolkit + ["work-package", "update-status", "--task", task_id, "--status", "accepted"]
    if wp.get("mapped_status") == "accepted":
        op_step = step(9, "update_openproject_status", "already_done", f"work package {wp.get('work_package_id', '')} already has accepted status", update_command, work_package_id=wp.get("work_package_id", ""), inspect=inspect)
    else:
        update_preview = preflight_json(update_command, env=toolkit_dry_env)
        if update_preview.get("no_op"):
            op_step = step(9, "update_openproject_status", "already_done", f"work package {wp.get('work_package_id', '')} already has the accepted OpenProject status", update_command, work_package_id=wp.get("work_package_id", ""), inspect=inspect, cli_dry_run=update_preview)
        else:
            op_step = action_for(update_command, 9, "update_openproject_status", f"work package status is {wp.get('source_status', '')!r}", work_package_id=wp.get("work_package_id", ""), cli_dry_run=update_preview)
planned.append(op_step)

overlay_commands = [overlay_build, overlay_publish]
overlay_warnings = []
overlay_target = os.environ.get("REPLAN_OVERLAY_PUBLISH_TARGET", "").strip()
overlay_output_dir = os.environ.get("REPLAN_OVERLAY_OUTPUT_DIR", "").strip() or os.path.join(args.root_dir, "tmp", "openproject-live-overlay", "latest")
overlay_marker_path = os.path.join(overlay_output_dir, ".accept-task-publish.json")
overlay_marker_expected = {
    "task_id": task_id,
    "evidence_id": evidence_id,
    "accept_at": accept_at,
    "openproject_project_id": settings.project_id,
    "publish_target_sha256": hashlib.sha256(overlay_target.encode()).hexdigest() if overlay_target else "",
}
try:
    with open(overlay_marker_path, encoding="utf-8") as marker_stream:
        overlay_marker_done = json.load(marker_stream) == overlay_marker_expected
except (FileNotFoundError, OSError, ValueError):
    overlay_marker_done = False
if not (os.path.isfile(overlay_build_path) and os.path.isfile(overlay_publish_path)):
    overlay_step = step(10, "refresh_overlay", "skipped", "overlay scripts are not present next to accept-task", commands=overlay_commands)
    overlay_warnings.append(warning("accept_overlay_scripts_unavailable", "overlay scripts are unavailable in this partial helper copy; overlay refresh was skipped"))
elif not overlay_target:
    overlay_step = step(10, "refresh_overlay", "skipped", "REPLAN_OVERLAY_PUBLISH_TARGET is not set", commands=overlay_commands)
    overlay_warnings.append(warning("accept_overlay_publish_target_not_set", "REPLAN_OVERLAY_PUBLISH_TARGET is not set; overlay refresh was skipped", "env", "REPLAN_OVERLAY_PUBLISH_TARGET"))
elif overlay_marker_done:
    overlay_step = step(10, "refresh_overlay", "already_done", "the local publish marker records this acceptance at this hashed target", commands=overlay_commands)
else:
    overlay_step = step(10, "refresh_overlay", "would_run", "overlay scripts and publish target are available", commands=overlay_commands)
planned.append(overlay_step)

warnings = list(overlay_warnings)
if actual_window_warning:
    warnings.append(actual_window_warning)
if token_missing and not settings.from_file:
    warnings.append(warning("token_env_not_set", f"{settings.token_env} is not set; the OpenProject date and status steps were skipped", "env", settings.token_env))

if mode == "dry_run":
    next_steps = ["Review the ordered actions and their cli_dry_run answers.", "Set REPLAN_ACTOR and rerun with REPLAN_APPLY=1 to apply the unfinished steps."]
    if proposal_ids:
        next_steps.append("After apply, review each new proposal and accept an approved one with replan proposal accept <proposal-id> --apply.")
    if out_of_scope_candidates > 0:
        next_steps.append(f"Review the proposal backlog with replan proposal suggest-dependencies --project {project} --dry-run, then run replan proposal list and accept or reject each proposal id with a human actor.")
    helper_envelope.emit({
        "ok": True,
        "command": COMMAND,
        "mode": mode,
        "project_path": project,
        "task_id": task_id,
        "evidence_id": evidence_id,
        "accept_at": accept_at,
        "accepted_by": accepted_by,
        "recorder": recorder,
        "ci_minutes": ci_minutes,
        "ci_minutes_source": "measured" if ci_run_ids else "stated",
        "ci_run_ids": ci_run_ids,
        "github_actions_minutes": github_minutes_result,
        "review_minutes": review_minutes,
        "review_demand_id": review_demand.get("id", "") if review_demand else "",
        "actions": planned,
        "new_proposal_ids": proposal_ids,
        "out_of_scope_candidates": out_of_scope_candidates,
        "counts": {"planned": len([item for item in planned if item["state"] == "would_run"]), "already_done": len([item for item in planned if item["state"] == "already_done"]), "skipped": len([item for item in planned if item["state"] == "skipped"]), "applied": 0},
        "operator_next_steps": next_steps,
        "warnings": warnings,
    }, 0, mode)


def apply_one(item, command, env=None):
    partial_apply.attempting({key: value for key, value in item.items() if key != "cli_dry_run"})
    partial_apply.writing()
    answer = run_json(command, env=env)
    item["state"] = "applied"
    item["apply_result"] = answer
    partial_apply.applied({"step": item["step"], "name": item["name"], **({"demand_id": item["demand_id"]} if item.get("demand_id") else {})})
    return answer


# Validate the composite preview again at the boundary before real local writes,
# including when neither OpenProject step would need to PATCH.
preflight_json(inspect_command, env=toolkit_dry_env)

try:
    for item in planned:
        if item["state"] != "would_run" or item["step"] > 5:
            continue
        apply_one(item, item["command"])

    if actual_window_step["state"] == "would_run":
        apply_one(actual_window_step, actual_window_command)

    if date_step["state"] == "would_run":
        toolkit_apply_env = dict(toolkit_dry_env)
        toolkit_apply_env["REPLAN_APPLY"] = "1"
        saved = apply_one(date_step, date_step["command"], env=toolkit_apply_env)
        expectation["lock"] = saved["actions"][0]["updated_lock_version"]
        expectation["dates"] = [actual_start, actual_finish]
        toolkit_dry_env["REPLAN_INTERNAL_ACCEPT_WP"] = json.dumps(expectation)

    new_proposal_ids = []
    if proposal_step["state"] == "would_run":
        answer = apply_one(proposal_step, proposal_command)
        new_proposal_ids = [item.get("id") for item in (answer.get("result") or {}).get("proposals") or [] if item.get("id")]

    if op_step["state"] == "would_run":
        toolkit_apply_env = dict(toolkit_dry_env)
        toolkit_apply_env["REPLAN_APPLY"] = "1"
        apply_one(op_step, op_step["command"], env=toolkit_apply_env)

    if overlay_step["state"] == "would_run":
        partial_apply.attempting({"step": 10, "name": "build_overlay"})
        partial_apply.writing()
        build_answer = run_json(overlay_build)
        partial_apply.applied({"step": 10, "name": "build_overlay"})
        overlay_apply_env = dict(os.environ)
        overlay_apply_env["REPLAN_APPLY"] = "1"
        partial_apply.attempting({"step": 10, "name": "publish_overlay"})
        partial_apply.writing()
        publish_answer = run_json(overlay_publish, env=overlay_apply_env)
        partial_apply.applied({"step": 10, "name": "publish_overlay"})
        partial_apply.attempting({"step": 10, "name": "record_overlay_publish"})
        partial_apply.writing()
        os.makedirs(overlay_output_dir, exist_ok=True)
        marker_tmp = overlay_marker_path + ".tmp"
        with open(marker_tmp, "w", encoding="utf-8", newline="\n") as marker_stream:
            json.dump(overlay_marker_expected, marker_stream, sort_keys=True)
            marker_stream.write("\n")
        os.replace(marker_tmp, overlay_marker_path)
        partial_apply.applied({"step": 10, "name": "record_overlay_publish"})
        overlay_step["state"] = "applied"
        overlay_step["apply_results"] = [build_answer, publish_answer]

except StepFailure as exc:
    error = diagnostic(exc.code, str(exc))
    extra = {}
    if partial_apply.applied_so_far:
        extra["applied_so_far"] = partial_apply.applied_so_far
    if partial_apply.failed_step:
        extra["failed_step"] = partial_apply.failed_step
        if exc.answer and partial_apply.failed_step.get("step") in (7, 9):
            extra["failed_command_result"] = exc.answer
            if (any(item.get("outcome_unknown") for item in exc.answer.get("errors", []))
                    or any(item.get("may_have_been_applied") for item in exc.answer.get("actions", []))):
                extra["failed_step"]["may_have_been_applied"] = True
    out = {
        "ok": False,
        "command": COMMAND,
        "mode": mode,
        "project_path": project,
        "task_id": task_id,
        "evidence_id": evidence_id,
        "actions": planned,
        "errors": [error],
        "operator_next_steps": [
            "Inspect applied_so_far and failed_step.",
            "Inspect any unconfirmed OpenProject effect and re-preview accept-task before resuming.",
        ],
        **extra,
    }
    helper_envelope.emit(out, helper_envelope.EXIT["partial"] if partial_apply.applied_so_far else exc.exit_code, mode)

next_steps = [f"Review proposal {proposal_id} and, if approved, run replan proposal accept --project {project} {proposal_id} --actor {recorder} --apply --format json." for proposal_id in new_proposal_ids]
if out_of_scope_candidates > 0:
    next_steps.append(f"Review the proposal backlog with replan proposal suggest-dependencies --project {project} --dry-run, then run replan proposal list and accept or reject each proposal id with a human actor.")
no_op = not any(item.get("state") == "applied" for item in planned)
helper_envelope.emit({
    "ok": True,
    "command": COMMAND,
    "mode": mode,
    "project_path": project,
    "task_id": task_id,
    "evidence_id": evidence_id,
    "accept_at": accept_at,
    "accepted_by": accepted_by,
    "recorder": recorder,
    "ci_minutes": ci_minutes,
    "ci_minutes_source": "measured" if ci_run_ids else "stated",
    "ci_run_ids": ci_run_ids,
    "github_actions_minutes": github_minutes_result,
    "review_minutes": review_minutes,
    "review_demand_id": review_demand.get("id", "") if review_demand else "",
    "no_op": no_op,
    "actions": planned,
    "new_proposal_ids": new_proposal_ids,
    "out_of_scope_candidates": out_of_scope_candidates,
    "counts": {"planned": 0, "already_done": len([item for item in planned if item["state"] == "already_done"]), "skipped": len([item for item in planned if item["state"] == "skipped"]), "applied": len([item for item in planned if item["state"] == "applied"])},
    "operator_next_steps": next_steps,
    "warnings": warnings,
}, 0, mode)
