"""Run API v3 date checks against the disposable loopback runtime."""

from http.client import HTTPConnection
import json
from pathlib import Path
import sys

from openproject_http import openproject_auth_headers
from openproject_working_days import FALLBACK_WORKING_BY_DAY, manual_schedule_payload


SOURCE_BEFORE = ("2030-01-07", "2030-01-08", True)
SOURCE_AFTER = ("2030-01-14", "2030-01-15", True)
TARGET_BEFORE = ("2030-01-09", "2030-01-10", False)
MANUAL_TARGET = ("2030-01-09", "2030-01-10", True)
SUCCESSOR_AFTER = ("2030-01-16", "2030-01-17", False)


def expect(label, actual, expected):
    if actual != expected:
        raise RuntimeError(f"{label}: expected {expected!r}, got {actual!r}")


def schedule(package):
    return tuple(package[field] for field in ("startDate", "dueDate", "scheduleManually"))


def relation_state(relation):
    links = relation["_links"]
    return {
        "id": relation["id"],
        "type": relation["type"],
        "from": links["from"]["href"],
        "to": links["to"]["href"],
        "lag": relation.get("lag"),
    }


def work_package_path(wp_id):
    return f"/api/v3/work_packages/{int(wp_id)}"


def create_relation(request, kind, origin, destination):
    # Match the repo's relation creation payload and retain the API's default lag.
    relation_payload = {
        "type": kind,
        "_links": {"from": {"href": origin}, "to": {"href": destination}},
    }
    created = request("POST", f"{origin}/relations", 201, relation_payload)
    relation_id = int(created["id"])
    relation_path = f"/api/v3/relations/{relation_id}"
    persisted = relation_state(request("GET", relation_path, 200))
    expect(f"{kind} relation identity",
           (persisted["id"], persisted["type"], persisted["from"], persisted["to"]),
           (relation_id, kind, origin, destination))
    return relation_path, persisted


def check_pair(request, kind, pair, expected_target, anchor=None):
    source = work_package_path(pair["source"])
    target = work_package_path(pair["target"])
    expect(f"{kind} seeded target", schedule(request("GET", target, 200)), MANUAL_TARGET)

    anchor_before = None
    if anchor:
        anchor_before = schedule(request("GET", anchor, 200))
        expect("anchor baseline", anchor_before, SOURCE_BEFORE)
        anchor_relation_path, anchor_relation = create_relation(request, "follows", target, anchor)

    # A follows relation points from the successor to the predecessor.
    origin, destination = (target, source) if kind == "follows" else (source, target)
    relation_path, expected_relation = create_relation(request, kind, origin, destination)

    before_source = request("GET", source, 200)
    before_target = request("GET", target, 200)
    automatic = kind == "follows" or anchor is not None
    if automatic and before_target["scheduleManually"]:
        request("PATCH", target, 200, {
            "lockVersion": before_target["lockVersion"], "scheduleManually": False,
        })
        before_target = request("GET", target, 200)
    if anchor:
        expect("anchor after setup", schedule(request("GET", anchor, 200)), anchor_before)
    expect(f"{kind} source baseline", schedule(before_source), SOURCE_BEFORE)
    expect(f"{kind} target baseline", schedule(before_target),
           TARGET_BEFORE if automatic else MANUAL_TARGET)
    # Use the same payload builder as date write-back. These dates are weekdays.
    payload = manual_schedule_payload(
        before_source["lockVersion"], SOURCE_AFTER[0], SOURCE_AFTER[1],
        {}, FALLBACK_WORKING_BY_DAY,
    )
    request("PATCH", source, 200, payload)

    after_source = schedule(request("GET", source, 200))
    after_target = schedule(request("GET", target, 200))
    persisted_relation = relation_state(request("GET", relation_path, 200))
    expect(f"{kind} source readback", after_source, SOURCE_AFTER)
    expect(f"{kind} target readback", after_target, expected_target)
    expect(f"{kind} relation after PATCH", persisted_relation, expected_relation)

    evidence = {
        "patch": payload,
        "source_before": schedule(before_source),
        "source_after": after_source,
        "target_before": schedule(before_target),
        "target_after": after_target,
        "relation_after": persisted_relation,
    }
    if anchor:
        anchor_after = schedule(request("GET", anchor, 200))
        expect("anchor after source PATCH", anchor_after, anchor_before)
        persisted_anchor_relation = relation_state(request("GET", anchor_relation_path, 200))
        expect("anchor relation after source PATCH", persisted_anchor_relation, anchor_relation)
        evidence.update(anchor_before=anchor_before, anchor_after=anchor_after,
                        anchor_relation_after=persisted_anchor_relation)
    return evidence


def main(port, seed_log):
    seed = json.loads(next(
        line.removeprefix("SEED_JSON=")
        for line in Path(seed_log).read_text().splitlines()
        if line.startswith("SEED_JSON=")
    ))
    headers = openproject_auth_headers(seed["token"])
    headers["Accept"] = "application/hal+json"

    def request(method, path, status, payload=None):
        # Direct loopback only. HTTPConnection does not use proxies or redirects.
        connection = HTTPConnection("127.0.0.1", int(port), timeout=30)
        try:
            connection.request(
                method, path, None if payload is None else json.dumps(payload),
                headers=headers,
            )
            response = connection.getresponse()
            body = response.read()
            if response.status != status:
                raise RuntimeError(f"{method} {path}: expected HTTP {status}, "
                                   f"got {response.status}: {body[:1000]!r}")
            return json.loads(body)
        finally:
            connection.close()

    pairs = seed["pairs"]
    package_ids = {seed["anchor"]}
    package_ids.update(wp for pair in pairs.values() for wp in pair.values())
    expect("distinct work packages", len(package_ids), 7)
    evidence = {
        "openproject_version": seed["version"],
        "schedule_fields": ["startDate", "dueDate", "scheduleManually"],
        "relates": check_pair(request, "relates", pairs["relates"], TARGET_BEFORE,
                              anchor=work_package_path(seed["anchor"])),
        "relates_manual": check_pair(request, "relates", pairs["relates_manual"], MANUAL_TARGET),
        "automatic_successor": check_pair(request, "follows", pairs["follows"], SUCCESSOR_AFTER),
    }
    print(json.dumps(evidence, indent=2))


if __name__ == "__main__":
    main(*sys.argv[1:])
