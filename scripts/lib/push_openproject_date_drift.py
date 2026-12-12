"""Moved from scripts/push-openproject-date-drift.sh (GAP-018). Invoked as `python3 -m push_openproject_date_drift`."""
import json
import os
import re
from collections import Counter, defaultdict
from urllib.parse import urlsplit

import yaml
from openproject_http import OpenProjectClient, Settings, openproject_collect_pages
import helper_envelope
import import_candidates
import openproject_bindings
import openproject_http as op
import openproject_rescheduling
import openproject_working_days

parser = helper_envelope.internal_parser("push-openproject-date-drift")
parser.add_argument("--import-json", required=True)
parser.add_argument("--tmp-dir", required=True)
parser.add_argument("--root-dir", required=True)
args = parser.parse_args()
settings = Settings.from_env(root_dir=args.root_dir)
import_path, tmp_dir = args.import_json, args.tmp_dir
project_path, bindings_path = settings.project_path, settings.bindings_path
base_url, openproject_project_id = settings.base_url, settings.project_id
token_env, host_header = settings.token_env, settings.host_header
forwarded_proto, apply = settings.forwarded_proto, settings.apply
keep_temp = settings.keep_temp

mode = "apply" if apply == "1" else "dry_run"
partial_apply = helper_envelope.PartialApply()
helper_envelope.guard(
    "push-openproject-date-drift", mode,
    unknown_patch_next_step="Inspect the work package dates before running the push again.",
    partial_apply=partial_apply,
    partial_next_steps=(
        "Re-preview with a dry run before applying again. Inspect any unconfirmed work package first.",
    ),
)
fixture_mode = bool(os.environ.get("REPLAN_OPENPROJECT_IMPORT_JSON", ""))
base_url = base_url.rstrip("/")
client = OpenProjectClient(
    base_url, settings, host_header, forwarded_proto,
    missing_base_url_message="REPLAN_OPENPROJECT_BASE_URL is required for apply",
    missing_token_message=f"{token_env} is required for apply",
)

def load_yaml(path):
    with open(path, encoding="utf-8") as fh:
        return yaml.safe_load(fh) or {}

def norm(value):
    return " ".join(str(value or "").strip().lower().split())

def as_text(value):
    if value is None:
        return ""
    return str(value)

def get_work_package(work_package_id):
    _, wp = client.request_json("GET", f"/api/v3/work_packages/{work_package_id}", expected=(200,))
    return wp

def update_work_package_dates(wp, project, start_date, due_date, working_by_day, action):
    payload = openproject_working_days.manual_schedule_payload(
        wp.get("lockVersion"), start_date, due_date, action, working_by_day,
    )
    work_package_id = as_text(wp.get("id"))
    partial_apply.writing()
    updated = op.patch_checked_work_package(client, work_package_id, project, wp["lockVersion"], payload)
    try:
        changes = {key: value for key, value in payload.items() if key != "lockVersion"}
        mismatches = op.work_package_payload_mismatches(updated, changes)
        if mismatches:
            partial_apply.failed_step["unconfirmed_fields"] = mismatches
            if "startDate" in mismatches or "dueDate" in mismatches:
                failed = partial_apply.failed_step
                failed["updated_openproject_start_date"] = as_text(updated.get("startDate"))
                failed["updated_openproject_due_date"] = as_text(updated.get("dueDate"))
                failed["stored_date_differences"] = openproject_rescheduling.stored_date_differences(client, [failed])
            raise ValueError(f"Unconfirmed fields {mismatches}")
    except (ValueError, KeyError, TypeError, AttributeError) as exc:
        raise op.unconfirmed_patch(work_package_id, exc) from exc
    return updated

def dependency_key(dep):
    return import_candidates.dependency_key(
        as_text(dep.get("type")),
        as_text((dep.get("predecessor_ref") or {}).get("id")),
        as_text((dep.get("successor_ref") or {}).get("id")),
    )

def live_dependency_key(candidate):
    return import_candidates.dependency_key(
        candidate.get("dependency_type"),
        candidate.get("predecessor_task_id"),
        candidate.get("successor_task_id"),
    )

def positive_id(value):
    return type(value) in (str, int) and re.fullmatch(r"[1-9][0-9]*", str(value)) is not None

def source_bindings(document, collection, object_type):
    for binding in openproject_bindings.root(document)[collection]:
        ref = binding.get("source_ref") or {}
        if ref.get("source") == "openproject" and ref.get("object_type") == object_type:
            yield binding, as_text(ref.get("object_id"))

def relate_endpoints(candidate):
    # The importer preserves from/to order for relates, even though its
    # dependency comparison key is symmetric.
    if candidate.get("dependency_type") != "relates" or candidate.get("relation_type") != "relates":
        return ()
    if not positive_id(candidate.get("source_id")):
        return ()
    endpoints = []
    for side, direction in (("predecessor", "from"), ("successor", "to")):
        task_id = candidate.get(f"{side}_task_id")
        raw_id = candidate.get(f"{direction}_work_package_id")
        source_id = candidate.get(f"{side}_source_id")
        if not isinstance(task_id, str) or not positive_id(raw_id) or not positive_id(source_id):
            return ()
        if as_text(source_id) != as_text(raw_id):
            return ()
        endpoints.append((task_id, as_text(raw_id)))
    if endpoints[0][0] == endpoints[1][0] or endpoints[0][1] == endpoints[1][1]:
        return ()
    return endpoints

def http_origin(url):
    default_ports = {"http": 80, "https": 443}
    if url.scheme not in default_ports or not url.hostname or "@" in url.netloc:
        return None
    port = url.port
    return url.scheme, url.hostname, port if port is not None else default_ports[url.scheme]

def relation_link_origins():
    base = urlsplit(base_url)
    origins = {http_origin(base)}
    if host_header:
        proxy = urlsplit(f"{forwarded_proto or base.scheme}://{host_header}")
        origins.add(http_origin(proxy))
    return origins - {None}

def raw_endpoint_id(relation, direction, origins):
    links = relation.get("_links")
    link = links.get(direction) if isinstance(links, dict) else None
    href = link.get("href") if isinstance(link, dict) else None
    if not isinstance(href, str) or re.search(r"[\s\x00-\x1f\x7f?#]", href):
        return ""
    try:
        url = urlsplit(href)
        if url.scheme or url.netloc:
            if http_origin(url) not in origins:
                return ""
        elif href != url.path:
            return ""
    except ValueError:
        return ""
    match = re.fullmatch(r"/api/v3/work_packages/([1-9][0-9]*)", url.path)
    return match[1] if match else ""

def read_raw_relations():
    total = None

    def fetch_page(offset, size):
        nonlocal total
        _, page = client.request_json(
            "GET", f"/api/v3/relations?filters=%5B%5D&pageSize={size}&offset={offset}",
            expected=(200,),
        )
        page_total = page.get("total")
        rows = (page.get("_embedded") or {}).get("elements")
        if (
            page.get("errors") or page.get("_type") == "Error"
            or type(page_total) is not int or page_total < 0 or not isinstance(rows, list)
            or (total is not None and total != page_total)
        ):
            raise ValueError("Invalid or changing OpenProject relation collection")
        total = page_total
        return page

    relations = openproject_collect_pages(fetch_page, 500)
    if len(relations) != total:
        raise ValueError("Incomplete OpenProject relation collection")
    return relations

def verify_live_relates(actions, candidates, work_package_ids):
    # The importer omits unsupported types and deduplicates symmetric relates.
    # Compare raw IDs, types and directions for the entire project slice.
    origins = relation_link_origins()
    raw_id_counts = Counter()
    project_rows = []
    invalid_endpoints = False
    for relation in read_raw_relations():
        relation_id = as_text(relation.get("id"))
        rel_type = relation.get("type")
        from_id = raw_endpoint_id(relation, "from", origins)
        to_id = raw_endpoint_id(relation, "to", origins)
        raw_id_counts[relation_id] += 1
        if not from_id or not to_id:
            invalid_endpoints = True  # Project membership cannot be ruled out.
        if from_id in work_package_ids or to_id in work_package_ids:
            if (
                not positive_id(relation.get("id")) or not isinstance(rel_type, str)
                or rel_type.strip() not in ("relates", "blocks", "blocked", "precedes", "follows")
            ):
                raise ValueError("Invalid OpenProject relation ID or unsupported type")
            project_rows.append((relation_id, rel_type, from_id, to_id))

    raw_rows = Counter(project_rows)
    imported_rows = Counter(
        (as_text(candidate.get("source_id")), candidate.get("relation_type"),
         as_text(candidate.get("from_work_package_id")), as_text(candidate.get("to_work_package_id")))
        for candidate in candidates
    )
    relates_tuple_counts = Counter(
        tuple(sorted(row[2:])) for row in project_rows if row[1].strip() == "relates"
    )
    for action in actions:
        from_id = action["from_work_package_id"]
        to_id = action["to_work_package_id"]
        relation_id = action["relation_id"]
        if (
            raw_id_counts[relation_id] != 1
            or raw_rows[(relation_id, "relates", from_id, to_id)] != 1
            or relates_tuple_counts[tuple(sorted((from_id, to_id)))] != 1
        ):
            action["relation_verification"] = "missing_conflicting_or_duplicate_live_relation"
    if any("relation_verification" in action for action in actions):
        return False
    if invalid_endpoints or raw_rows != imported_rows or any(
        raw_id_counts[row[0]] != 1 for row in project_rows
    ):
        for action in actions:
            action["relation_verification"] = "live_relation_collection_differs_from_import"
        return False
    return True

def group_blocked_actions(actions, informational_indices):
    groups = {
        category: {"count": 0, "indices": []}
        for category in ("informational_relates", "dependency", "work_package_identity", "other")
    }
    for index, action in enumerate(actions):
        reason = action.get("reason")
        kind = action.get("kind")
        if index in informational_indices:
            category = "informational_relates"
        elif reason in ("missing_dependency_binding", "missing_live_dependency", "relation_binding_mismatch") or (
            reason == "extra_live_dependency" and action.get("dependency_type") in ("blocks", "finish_to_start")
        ):
            category = "dependency"
        elif reason in ("missing_task_binding", "missing_live_work_package", "title_drift", "extra_live_work_package") or (
            kind in ("missing_private_bindings", "duplicate_task_binding", "duplicate_work_package_binding")
            or reason in ("duplicate_canonical_task", "duplicate_planned_task", "duplicate_live_work_package")
        ):
            category = "work_package_identity"
        else:
            category = "other"
        groups[category]["indices"].append(index)
        groups[category]["count"] += 1
    return groups

data = json.load(open(import_path, encoding="utf-8"))
result = data.get("result") or {}
warnings = list(data.get("warnings") or result.get("warnings") or [])
errors = data.get("errors") or result.get("errors") or []

tasks_doc = load_yaml(os.path.join(project_path, "canonical", "tasks.yaml"))
deps_doc = load_yaml(os.path.join(project_path, "canonical", "dependencies.yaml"))
plan_doc = load_yaml(os.path.join(project_path, "canonical", "current_plan.yaml"))

planned_task_ids = [
    item.get("id", "")
    for item in ((plan_doc.get("current_plan") or {}).get("included_tasks") or [])
    if item.get("kind") == "task" and item.get("id")
]
planned_task_set = set(planned_task_ids)
canonical_tasks = defaultdict(list)
for task in tasks_doc.get("tasks") or []:
    canonical_tasks[task.get("id", "")].append(task)
local_tasks = {
    task_id: rows[0] for task_id, rows in canonical_tasks.items()
    if task_id in planned_task_set and len(rows) == 1
}
local_deps = [
    dep for dep in deps_doc.get("dependencies") or []
    if dependency_key(dep)[1] in planned_task_set and dependency_key(dep)[2] in planned_task_set
]
expected_local_deps = [
    dep for dep in local_deps
    if openproject_bindings.dependency_expected_in_openproject(dep)
]
cancelled_local_deps = [
    dep for dep in local_deps
    if not openproject_bindings.dependency_expected_in_openproject(dep)
]

bindings_loaded = os.path.exists(bindings_path)
task_wp_by_id = {}
dep_relation_by_id = {}
binding_errors = []
task_binding_counts = Counter()
wp_binding_counts = Counter()
relation_binding_counts = Counter()
dependency_binding_counts = Counter()
if bindings_loaded:
    bindings_doc = openproject_bindings.load(bindings_path)
    task_wp_by_id, _ = openproject_bindings.task_maps(bindings_doc)
    dep_relation_by_id, _ = openproject_bindings.dependency_maps(bindings_doc)
    for binding, wp_id in source_bindings(bindings_doc, "tasks", "work_package"):
        task_binding_counts[binding.get("replan_task_id")] += 1
        wp_binding_counts[wp_id] += 1
    for binding, relation_id in source_bindings(bindings_doc, "dependencies", "relation"):
        dependency_binding_counts[binding.get("replan_dependency_id")] += 1
        relation_binding_counts[relation_id] += 1
    for task_id, count in task_binding_counts.items():
        if task_id and count > 1:
            binding_errors.append({"kind": "duplicate_task_binding", "task_id": task_id})
    for wp_id, count in wp_binding_counts.items():
        if wp_id and count > 1:
            binding_errors.append({"kind": "duplicate_work_package_binding", "work_package_id": wp_id})
    for dep_id, count in dependency_binding_counts.items():
        if dep_id and count > 1:
            binding_errors.append({"reason": "duplicate_dependency_binding", "dependency_id": dep_id})
    for relation_id, count in relation_binding_counts.items():
        if relation_id and count > 1:
            binding_errors.append({"reason": "duplicate_relation_binding", "relation_id": relation_id})
else:
    binding_errors.append({"kind": "missing_private_bindings", "path": bindings_path})

task_candidates = result.get("task_candidates") or []
dep_candidates = result.get("dependency_candidates") or []
require_dependency_check = (not fixture_mode) or bool(dep_candidates)
candidates_by_wp = defaultdict(list)
for candidate in task_candidates:
    candidates_by_wp[as_text(candidate.get("source_id"))].append(candidate)
local_task_by_title = {norm(task.get("title", "")): task_id for task_id, task in local_tasks.items()}
bound_wp_set = set(task_wp_by_id.values())

blocked = []
informational_indices = set()
review = []
planned = []

verified_endpoints = set()
canonical_wp_claims = defaultdict(list)
for task_id, rows in canonical_tasks.items():
    for task in rows:
        for ref in task.get("source_refs") or []:
            if ref.get("source") == "openproject" and ref.get("object_type") == "work_package":
                wp_id = as_text(ref.get("object_id"))
                if wp_id in candidates_by_wp:
                    canonical_wp_claims[wp_id].append(task_id)
canonical_claim_counts = Counter(task_id for claims in canonical_wp_claims.values() for task_id in claims)

for task_id, plan_count in Counter(planned_task_ids).items():
    if plan_count > 1 or len(canonical_tasks[task_id]) > 1:
        reason = "duplicate_planned_task" if plan_count > 1 else "duplicate_canonical_task"
        blocked.append({"task_id": task_id, "reason": reason})
        continue
    task = local_tasks.get(task_id)
    if not task:
        continue
    wp_id = task_wp_by_id.get(task_id, "")
    if not wp_id:
        blocked.append({"task_id": task_id, "reason": "missing_task_binding"})
        continue
    candidates = candidates_by_wp.get(wp_id, [])
    if len(candidates) > 1:
        blocked.append({"task_id": task_id, "work_package_id": wp_id, "reason": "duplicate_live_work_package"})
        continue
    if not candidates:
        blocked.append({"task_id": task_id, "work_package_id": wp_id, "reason": "missing_live_work_package"})
        continue
    candidate = candidates[0]
    if norm(candidate.get("title", "")) != norm(task.get("title", "")):
        blocked.append({
            "task_id": task_id,
            "work_package_id": wp_id,
            "reason": "title_drift",
            "replan_title": task.get("title", ""),
            "openproject_title": candidate.get("title", ""),
        })
        continue

    # Private bindings identify live work packages even in projects with
    # sanitized canonical refs. Any claim about an actual live ID must agree.
    candidate_refs = [
        ref.get("object_id") for ref in candidate.get("source_refs") or []
        if ref.get("source") == "openproject" and ref.get("object_type") == "work_package"
    ]
    if (
        task_binding_counts[task_id] == wp_binding_counts[wp_id] == 1
        and positive_id(candidate.get("source_id"))
        and candidate.get("matched_task_id", task_id) == task_id
        and candidate.get("source", "openproject") == "openproject"
        and candidate.get("object_type", "work_package") == "work_package"
        and (not candidate_refs or (
            len(candidate_refs) == 1 and positive_id(candidate_refs[0])
            and as_text(candidate_refs[0]) == wp_id
        ))
        and canonical_wp_claims[wp_id] in ([], [task_id])
        and canonical_claim_counts[task_id] == len(canonical_wp_claims[wp_id])
    ):
        verified_endpoints.add((task_id, wp_id))

    from_start = as_text(candidate.get("start_date"))
    from_due = as_text(candidate.get("due_date"))
    to_start = as_text(task.get("planned_start"))
    to_due = as_text(task.get("planned_finish"))
    if from_start == to_start and from_due == to_due:
        continue

    action = {
        "action": "push_openproject_dates",
        "task_id": task_id,
        "work_package_id": wp_id,
        "title": task.get("title", ""),
        "from_openproject_start_date": from_start,
        "to_openproject_start_date": to_start,
        "from_openproject_due_date": from_due,
        "to_openproject_due_date": to_due,
        "replan_tracking_status": as_text(task.get("tracking_status")),
        "openproject_source_status": as_text(candidate.get("source_status")),
        "openproject_mapped_status": as_text(candidate.get("mapped_status")),
    }
    if as_text(candidate.get("mapped_status")) == "accepted" or as_text(task.get("tracking_status")) == "accepted":
        review.append({**action, "action": "review_openproject_dates", "reason": "completed_task_date_change"})
    else:
        planned.append(action)

for candidate in task_candidates:
    source_id = as_text(candidate.get("source_id"))
    if source_id in bound_wp_set:
        continue
    blocked.append({
        "work_package_id": source_id,
        "title": candidate.get("title", ""),
        "possible_replan_task_id_by_title": local_task_by_title.get(norm(candidate.get("title", "")), ""),
        "reason": "extra_live_work_package",
    })

if require_dependency_check:
    local_dep_keys = Counter(dependency_key(dep) for dep in expected_local_deps)
    local_dep_ids = Counter(as_text(dep.get("id")) for dep in expected_local_deps)
    local_dep_tuples = {dependency_key(dep) for dep in expected_local_deps}
    for dep in expected_local_deps:
        key = dependency_key(dep)
        dep_id = as_text(dep.get("id"))
        if local_dep_keys[key] > 1 or local_dep_ids[dep_id] > 1:
            blocked.append({"dependency_id": dep_id, "reason": "ambiguous_canonical_dependency"})

    live_dep_tuples = defaultdict(list)
    live_dep_by_relation = defaultdict(list)
    for dep in dep_candidates:
        live_dep_tuples[live_dependency_key(dep)].append(dep)
        live_dep_by_relation[as_text(dep.get("source_id"))].append(dep)

    cancelled_live_keys = set()
    for dep in cancelled_local_deps:
        dep_id = as_text(dep.get("id"))
        key = dependency_key(dep)
        bound_relation_id = dep_relation_by_id.get(dep_id, "")
        candidates = live_dep_tuples[key] or (live_dep_by_relation[bound_relation_id] if bound_relation_id else [])
        if candidates:
            candidate = candidates[-1]
            candidate_key = live_dependency_key(candidate)
            cancelled_live_keys.add(candidate_key)
            relation_id = as_text(candidate.get("source_id")) or bound_relation_id
            warning = openproject_bindings.cancelled_dependency_warning(
                dep, relation_id, live=True,
                predecessor_work_package_id=task_wp_by_id.get(key[1], ""),
                successor_work_package_id=task_wp_by_id.get(key[2], ""),
                from_work_package_id=candidate.get("from_work_package_id", ""),
                to_work_package_id=candidate.get("to_work_package_id", ""),
            )
            warnings.append(warning)
            review.append({
                **warning,
                "action": "review_cancelled_dependency_relation",
                "reason": warning["code"],
                "blocks_date_push": False,
            })
        elif bound_relation_id:
            warning = openproject_bindings.cancelled_dependency_warning(
                dep, bound_relation_id,
                predecessor_work_package_id=task_wp_by_id.get(key[1], ""),
                successor_work_package_id=task_wp_by_id.get(key[2], ""),
            )
            warnings.append(warning)
            review.append({
                **warning,
                "action": "review_cancelled_dependency_binding",
                "reason": warning["code"],
                "blocks_date_push": False,
            })

    for dep in expected_local_deps:
        dep_id = as_text(dep.get("id"))
        key = dependency_key(dep)
        if not dep_relation_by_id.get(dep_id):
            blocked.append({
                "dependency_id": dep_id,
                "dependency_type": key[0],
                "predecessor_task_id": key[1],
                "successor_task_id": key[2],
                "reason": "missing_dependency_binding",
            })
            continue
        candidates = live_dep_tuples[key]
        if not candidates:
            blocked.append({
                "dependency_id": dep_id,
                "dependency_type": key[0],
                "predecessor_task_id": key[1],
                "successor_task_id": key[2],
                "reason": "missing_live_dependency",
            })
            continue
        bound_relation_id = dep_relation_by_id.get(dep_id, "")
        if len(candidates) != 1:
            continue  # Report every colliding candidate below.
        source_id = as_text(candidates[0].get("source_id"))
        if bound_relation_id != source_id:
            blocked.append({
                "dependency_id": dep_id,
                "bound_relation_id": bound_relation_id,
                "live_relation_id": source_id,
                "dependency_type": key[0],
                "predecessor_task_id": key[1],
                "successor_task_id": key[2],
                "reason": "relation_binding_mismatch",
            })

    for candidate in dep_candidates:
        key = live_dependency_key(candidate)
        relation_id = as_text(candidate.get("source_id"))
        ambiguous = len(live_dep_tuples[key]) > 1 or (
            relation_id and len(live_dep_by_relation[relation_id]) > 1
        )
        if key in cancelled_live_keys or (not ambiguous and key in local_dep_tuples):
            continue
        action = {
            "relation_id": relation_id,
            "dependency_type": key[0],
            "predecessor_task_id": key[1],
            "successor_task_id": key[2],
            "reason": "ambiguous_live_dependency" if ambiguous else "extra_live_dependency",
        }
        if key[0] == "relates" or candidate.get("relation_type") == "relates":
            action.update({
                "relation_type": candidate.get("relation_type"),
                "predecessor_task_id": candidate.get("predecessor_task_id"),
                "successor_task_id": candidate.get("successor_task_id"),
                "from_work_package_id": as_text(candidate.get("from_work_package_id")),
                "to_work_package_id": as_text(candidate.get("to_work_package_id")),
            })
        endpoints = relate_endpoints(candidate)
        if not ambiguous and key[0] == "relates":
            if (
                not endpoints
                or candidate.get("source", "openproject") != "openproject"
                or candidate.get("object_type", "relation") != "relation"
            ):
                action["relation_verification"] = "malformed_relates_candidate"
            elif not all(endpoint in verified_endpoints for endpoint in endpoints):
                action["relation_verification"] = "unverified_task_endpoints"
            elif relation_binding_counts[relation_id]:
                action["relation_verification"] = "relation_already_bound"
            else:
                informational_indices.add(len(blocked))
        blocked.append(action)

for item in binding_errors:
    blocked.append(item)
for err in errors:
    blocked.append({"reason": "openproject_import_error", "code": err.get("code", ""), "message": err.get("message", "")})

if (
    not fixture_mode and data.get("ok") is True
    and blocked and len(informational_indices) == len(blocked)
):
    try:
        verified = verify_live_relates(blocked, dep_candidates, candidates_by_wp)
        if verified and any(
            warning.get("code") == "openproject_relation_type_unsupported"
            for warning in warnings + (result.get("warnings") or [])
        ):
            # The live importer emits this only for rows in the project slice.
            raise ValueError("The import omitted an unsupported OpenProject relation")
    except (RuntimeError, ValueError, TypeError, AttributeError) as exc:
        diagnostic, _ = helper_envelope.error_from_exception(exc, "live_relation_verification_failed")
        blocked.append({"reason": "live_relation_verification_failed", **diagnostic})
        verified = False
    if verified:
        for action in blocked:
            warnings.append({
                **action,
                **helper_envelope.diagnostic(
                    "extra_informational_relates",
                    "An extra informational OpenProject relation is present between verified tasks.",
                    "warning", "openproject_relation", action["relation_id"],
                ),
            })
        blocked.clear()
        informational_indices.clear()
    else:
        informational_indices = {
            index for index in informational_indices
            if "relation_verification" not in blocked[index]
        }

working_by_day = None
if planned:
    working_by_day, working_day_warnings = openproject_working_days.load(client)
    warnings.extend(working_day_warnings)
    for action in planned:
        openproject_working_days.apply_ignore_non_working_days(
            {},
            action,
            working_by_day,
            (
                ("start date", action["to_openproject_start_date"]),
                ("due date", action["to_openproject_due_date"]),
            ),
        )

applied = []
rescheduled = []
stored_differences = []
rescheduling_unread = []
apply_blocked_reason = ""
blocking_review = [item for item in review if item.get("blocks_date_push", True)]
if mode == "apply":
    if fixture_mode:
        apply_blocked_reason = "apply_not_allowed_with_import_json_fixture"
    elif blocked:
        apply_blocked_reason = "blocked_actions_present"
    elif blocking_review:
        apply_blocked_reason = "review_actions_present"
    elif planned:
        if data.get("ok") is not True or errors:
            raise helper_envelope.OpenProjectWriteGuard("Invalid date import.")
        if any((item["task_id"], item["work_package_id"]) not in verified_endpoints for item in planned):
            raise helper_envelope.OpenProjectWriteGuard("Ambiguous date push work package identity.")
        project = op.write_project(client, openproject_project_id)
        openproject_bindings.check_write_bindings(openproject_bindings.root(bindings_doc), project)
        binding_relations = []
        expected_dependency_ids = {
            as_text(dep.get("id")) for dep in expected_local_deps
        }
        for binding in openproject_bindings.root(bindings_doc).get("dependencies") or []:
            if as_text(binding.get("replan_dependency_id")) not in expected_dependency_ids:
                continue
            binding_relations.append({
                "type": binding.get("relation_type", ""),
                "from_work_package_id": as_text(binding.get("from_work_package_id")),
                "to_work_package_id": as_text(binding.get("to_work_package_id")),
            })
        successors = openproject_rescheduling.follows_successors(binding_relations)
        pushed_work_packages = {action["work_package_id"] for action in planned}
        rescheduling_targets = openproject_rescheduling.reachable_work_packages(
            pushed_work_packages, successors
        )
        before_dates, _ = openproject_rescheduling.work_package_dates(
            client, rescheduling_targets
        )
        stale = []
        for action in planned:
            wp = before_dates[action["work_package_id"]]["work_package"]
            op.check_work_package(wp, action["work_package_id"], project)
            op.check_dates(wp)
            current_start = as_text(wp.get("startDate"))
            current_due = as_text(wp.get("dueDate"))
            if current_start != action["from_openproject_start_date"] or current_due != action["from_openproject_due_date"]:
                stale.append({
                    **action,
                    "reason": "live_dates_changed_after_plan",
                    "current_openproject_start_date": current_start,
                    "current_openproject_due_date": current_due,
                })
        if stale:
            blocked.extend(stale)
            apply_blocked_reason = "stale_live_dates"
        else:
            for action in planned:
                partial_apply.attempting(action)
                wp_id = action["work_package_id"]
                wp = before_dates[wp_id]["work_package"]
                latest = get_work_package(wp_id)
                op.check_work_package(latest, wp_id, project)
                if any(key not in latest or latest[key] != wp[key]
                       for key in ("lockVersion", "startDate", "dueDate")):
                    raise helper_envelope.OpenProjectWriteGuard(f"Work package {wp_id} changed during date push.")
                updated = update_work_package_dates(
                    wp, project,
                    action["to_openproject_start_date"],
                    action["to_openproject_due_date"],
                    working_by_day,
                    action,
                )
                applied.append({
                    **action,
                    "action": "pushed_openproject_dates",
                    "updated_lock_version": updated.get("lockVersion"),
                    "updated_openproject_start_date": updated.get("startDate", ""),
                    "updated_openproject_due_date": updated.get("dueDate", ""),
                    "updated_schedule_manually": updated.get("scheduleManually"),
                })
                partial_apply.applied(applied[-1])
            after_dates, rescheduling_unread = openproject_rescheduling.work_package_dates(
                client, rescheduling_targets, tolerate_failures=True
            )
            causes = {}
            for action in applied:
                root = action["work_package_id"]
                for affected in openproject_rescheduling.reachable_work_packages(
                    [root], successors, include_roots=False
                ):
                    causes.setdefault(affected, []).append({
                        "caused_by_date_push": {
                            "task_id": action["task_id"],
                            "work_package_id": root,
                        }
                    })
            excluded = {
                (work_package_id, field)
                for work_package_id in pushed_work_packages
                for field in ("startDate", "dueDate")
            }
            rescheduled = openproject_rescheduling.moved_dates(
                before_dates, after_dates, openproject_bindings.task_maps(bindings_doc)[1],
                causes=causes, excluded=excluded,
            )
            # A later PATCH can reschedule a confirmed predecessor or successor.
            # Report the final read separately from each original PATCH receipt.
            final_dates = []
            for action in applied:
                wp_id = action["work_package_id"]
                if wp_id not in after_dates:
                    continue
                stored = after_dates[wp_id]["work_package"]
                op.check_work_package(stored, wp_id, project)
                op.check_dates(stored)
                final_dates.append({
                    **action,
                    "updated_openproject_start_date": as_text(stored["startDate"]),
                    "updated_openproject_due_date": as_text(stored["dueDate"]),
                })
            stored_differences = openproject_rescheduling.stored_date_differences(client, final_dates)

date_push_status = "blocked" if blocked else ("needs_review" if review else ("planned" if planned else "aligned"))
ok = data.get("ok") is True and not blocked
if mode == "apply":
    ok = ok and not blocking_review and not apply_blocked_reason and len(applied) == len(planned)

out = {
    "ok": ok,
    "command": "push-openproject-date-drift",
    "mode": mode,
    "date_push_status": date_push_status if not applied else "applied",
    "project_path": project_path,
    "target_openproject_project": {"identifier": openproject_project_id},
    "openproject_request": settings.request_metadata(),
    "private_binding_layer": {
        "path": bindings_path,
        "loaded": bindings_loaded,
        "task_bindings": len(task_wp_by_id),
        "dependency_bindings": len(dep_relation_by_id),
    },
    "policy": {
        "direction": "replan_planned_dates_to_openproject_dates",
        "pushed_fields": {
            "planned_start": "startDate",
            "planned_finish": "dueDate",
        },
        "dry_run_default": True,
        "apply_gate": "REPLAN_APPLY=1",
        "review_actions_are_not_applied": True,
        "hard_drift_blocks_apply": True,
        "dependency_check": "required" if require_dependency_check else "not_available_in_import_fixture",
    },
    "counts": {
        "planned_actions": len(planned),
        "review_actions": len(review),
        "blocking_review_actions": len(blocking_review),
        "blocked_actions": len(blocked),
        "applied_actions": len(applied),
        "warning_codes": len({w.get("code", "") for w in warnings if w.get("code")}),
        "error_codes": len({e.get("code", "") for e in errors if e.get("code")}),
    },
    "planned_actions": planned,
    "review_actions": review,
    "blocked_actions": blocked,
    "blocked_action_groups": group_blocked_actions(blocked, informational_indices),
    "applied_actions": applied,
    "apply_blocked_reason": apply_blocked_reason,
    "no_op": mode == "apply" and not planned and not blocking_review and not blocked and not apply_blocked_reason,
    "warnings": warnings,
    "warning_codes": sorted({w.get("code", "") for w in warnings if w.get("code")}),
    "error_codes": sorted({e.get("code", "") for e in errors if e.get("code")}),
    "operator_next_steps": [
        "Review planned_actions before applying.",
        "Resolve blocked_actions before any OpenProject mutation.",
        "Resolve or explicitly defer review_actions before apply; this helper will not apply them.",
        "Run with REPLAN_APPLY=1 only after the dry-run output is accepted.",
        "Run check-openproject-drift after apply.",
        "Run check-resource-schedule-drift after OpenProject is updated.",
    ],
    "temp_retained": bool(keep_temp),
}
if apply_blocked_reason == "stale_live_dates":
    out["errors"] = [helper_envelope.diagnostic(helper_envelope.OpenProjectWriteGuard.code, "Live dates changed.")]
    out["counts"]["error_codes"] = 1
    out["operator_next_steps"] = [helper_envelope.OpenProjectWriteGuard.guidance]
if out["no_op"]:
    out["operator_next_steps"] = [
        "Dates are aligned; continue with the next planning or execution step.",
        "Run scripts/check-resource-schedule-drift.sh if resource scheduling still needs review.",
    ]
extra_warnings = []
if stored_differences:
    out["ok"] = False
    out["date_push_status"] = "needs_review"
    out["applied_so_far"] = partial_apply.applied_so_far
    out["stored_date_differences"] = stored_differences
    extra_warnings.append({
        **helper_envelope.diagnostic(
            "openproject_stored_other_dates",
            f"OpenProject stored {len(stored_differences)} date value(s) differently from the push.",
            "warning",
        ),
        "count": len(stored_differences),
    })
if rescheduled:
    out["rescheduled_work_packages"] = rescheduled
    moved_count = len({item["work_package_id"] for item in rescheduled})
    extra_warnings.append({
        **helper_envelope.diagnostic(
            "openproject_rescheduled",
            f"OpenProject rescheduled {moved_count} successor work package(s) during the date push.",
            "warning",
        ),
        "count": moved_count,
    })
if rescheduling_unread:
    out["ok"] = False
    extra_warnings.append({
        **helper_envelope.diagnostic(
            "rescheduling_unknown",
            "Date updates were applied, but some possibly affected work packages could not be read afterward.",
            "warning",
        ),
        "work_package_ids": rescheduling_unread,
    })
if extra_warnings:
    out["warnings"] = warnings + extra_warnings
if stored_differences:
    out["operator_next_steps"] = [
        "Run scripts/check-openproject-drift.sh to review the dates OpenProject stored.",
        "Prefer accepting scheduler dates: review scripts/accept-openproject-soft-drift.sh, then apply it with REPLAN_ACTOR=<actor-id> REPLAN_APPLY=1.",
        "For one task, run replan task set-dates --dry-run with OpenProject's working-day dates, then repeat with --apply.",
        "Run scripts/push-openproject-date-drift.sh again as a dry run; it should plan nothing after acceptance.",
    ]
elif rescheduled or rescheduling_unread:
    out["operator_next_steps"] = [
        "Run scripts/check-openproject-drift.sh to review OpenProject's successor date changes.",
        "If RePlan dates should win, run scripts/push-openproject-date-drift.sh as a dry run, then apply it with REPLAN_APPLY=1.",
        "Otherwise accept OpenProject's scheduler dates through scripts/accept-openproject-soft-drift.sh.",
    ]
if keep_temp:
    out["outputs_dir"] = tmp_dir
exit_code = helper_envelope.EXIT["attention"] if rescheduling_unread else helper_envelope.apply_exit_code(out, len(applied))
helper_envelope.emit(out, exit_code, mode)
