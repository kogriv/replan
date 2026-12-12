import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import yaml


ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
SCRIPT = os.path.join(ROOT, "scripts", "accept-task.sh")
EXAMPLE = os.path.join(ROOT, "examples", "small-team")


def load_yaml(path):
    with open(path, encoding="utf-8") as stream:
        return yaml.safe_load(stream) or {}


def dump_yaml(path, value):
    with open(path, "w", encoding="utf-8") as stream:
        yaml.safe_dump(value, stream, sort_keys=False)


def read_text(path):
    with open(path, encoding="utf-8") as stream:
        return stream.read()


class OpenProjectHandler(BaseHTTPRequestHandler):
    invalid_target = ""
    status_name = "Developed"
    lock_version = 3
    start_date = ""
    due_date = ""

    def reply(self, value, status=200):
        body = json.dumps(value).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    @classmethod
    def work_package(cls):
        status_id = 6 if cls.status_name == "Closed" else 5
        return {
            "id": 123,
            "subject": "Implement validation command",
            "startDate": cls.start_date,
            "dueDate": cls.due_date,
            "scheduleManually": True,
            "lockVersion": cls.lock_version,
            "_links": {
                "project": {"href": "/api/v3/projects/9"},
                "self": {"href": "/api/v3/work_packages/123"},
                "status": {"href": f"/api/v3/statuses/{status_id}", "title": cls.status_name},
            },
        }

    def do_GET(self):
        if self.path == "/api/v3/projects/demo":
            return self.reply({"id": 9, "identifier": "demo"})
        if self.path == "/api/v3/work_packages/123":
            wp = type(self).work_package()
            if self.invalid_target == "moved":
                wp["_links"]["project"]["href"] = "/api/v3/projects/10"
            elif self.invalid_target == "missing":
                del wp["_links"]["project"]
            elif self.invalid_target == "conflict":
                wp["_embedded"] = {"project": {"id": 10}}
            elif self.invalid_target == "stale":
                wp["id"] = 124
            elif self.invalid_target == "different_task":
                wp["subject"] = "Other task"
            self.reply(wp)
        elif self.path == "/api/v3/statuses":
            self.reply({"_embedded": {"elements": [
                {"name": "Developed", "_links": {"self": {"href": "/api/v3/statuses/5"}}},
                {"name": "Closed", "_links": {"self": {"href": "/api/v3/statuses/6"}}},
            ]}})
        else:
            self.reply({"_type": "Error", "errorIdentifier": "missing", "message": self.path}, 404)

    def do_POST(self):
        if self.path == "/api/v3/work_packages/123/form":
            self.reply({"_embedded": {"schema": {"status": {"_links": {"allowedValues": [
                {"href": "/api/v3/statuses/6"},
            ]}}}}})
        else:
            self.reply({"_type": "Error", "errorIdentifier": "missing", "message": self.path}, 404)

    def do_PATCH(self):
        if self.path != "/api/v3/work_packages/123":
            self.reply({"_type": "Error", "errorIdentifier": "missing", "message": self.path}, 404)
            return
        length = int(self.headers.get("Content-Length", "0"))
        payload = json.loads(self.rfile.read(length) or b"{}")
        if payload["lockVersion"] != type(self).lock_version:
            return self.reply({"message": "stale"}, 409)
        if "startDate" in payload:
            type(self).start_date = payload["startDate"]
        if "dueDate" in payload:
            type(self).due_date = payload["dueDate"]
        if (payload.get("_links") or {}).get("status"):
            type(self).status_name = "Closed"
        type(self).lock_version += 1
        self.reply(type(self).work_package())

    def log_message(self, *_args):
        pass


class AcceptTaskTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        OpenProjectHandler.status_name = "Developed"
        OpenProjectHandler.lock_version = 3
        OpenProjectHandler.start_date = ""
        OpenProjectHandler.due_date = ""
        cls.server = ThreadingHTTPServer(("127.0.0.1", 0), OpenProjectHandler)
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()
        cls.thread.join()

    def setUp(self):
        OpenProjectHandler.status_name = "Developed"
        OpenProjectHandler.lock_version = 3
        OpenProjectHandler.start_date = ""
        OpenProjectHandler.due_date = ""
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.project = os.path.join(self.temp.name, "project")
        shutil.copytree(EXAMPLE, self.project)
        tasks_path = os.path.join(self.project, "canonical", "tasks.yaml")
        tasks = load_yaml(tasks_path)
        next(task for task in tasks["tasks"] if task["id"] == "task.op.1234")["tracking_status"] = "review_ready"
        dump_yaml(tasks_path, tasks)
        self.bindings = os.path.join(self.temp.name, "bindings.yaml")
        self.empty_env = os.path.join(self.temp.name, "empty.env")
        with open(self.empty_env, "w", encoding="utf-8"):
            pass
        dump_yaml(self.bindings, {"openproject_private_bindings": {
            "project": {"source": "openproject", "project_id": "demo"},
            "tasks": [
                {"replan_task_id": "task.op.1234", "source_ref": {
                    "source": "openproject", "object_type": "work_package", "object_id": "123",
                }},
                {"replan_task_id": "task.offline.repair-pump", "source_ref": {
                    "source": "openproject", "object_type": "work_package", "object_id": "124",
                }},
            ],
            "dependencies": [],
        }})

    def environment(self, **overrides):
        env = dict(os.environ)
        env.update({
            "REPLAN_PROJECT": self.project,
            "REPLAN_ENV_FILE": self.empty_env,
            "REPLAN_TASK": "task.op.1234",
            "REPLAN_ACCEPTED_BY": "actor.human.operator",
            "REPLAN_ACTOR": "actor.human.operator",
            "REPLAN_ACCEPT_SUMMARY": "Operator accepted the completed task.",
            "REPLAN_ACCEPT_AT": "2026-10-26T12:00:00+07:00",
            "REPLAN_ACCEPT_EVIDENCE_ID": "",
            "REPLAN_ACCEPT_CI_MINUTES": "",
            "REPLAN_ACCEPT_CI_RUNS": "",
            "REPLAN_ACCEPT_REVIEW_MINUTES": "",
            "REPLAN_ACCEPT_REVIEW_DEMAND": "",
            "REPLAN_GITHUB_REPOSITORY": "",
            "REPLAN_OPENPROJECT_PROJECT_ID": "demo",
            "REPLAN_OPENPROJECT_BASE_URL": f"http://127.0.0.1:{self.server.server_port}",
            "REPLAN_OPENPROJECT_BINDINGS_PATH": self.bindings,
            # A token name no .env.local sets, so a repository settings file
            # can neither refill it nor send its real token and perimeter key.
            "REPLAN_OPENPROJECT_TOKEN_ENV": "REPLAN_TEST_OPENPROJECT_TOKEN",
            "REPLAN_TEST_OPENPROJECT_TOKEN": "test-token",
            "REPLAN_OPENPROJECT_PERIMETER_KEY": "",
            # Empty and temporary, so the repository .env.local cannot supply
            # its publish target and no marker lands in the repository tmp/.
            "REPLAN_OVERLAY_PUBLISH_TARGET": "",
            "REPLAN_OVERLAY_OUTPUT_DIR": os.path.join(self.temp.name, "overlay"),
            "REPLAN_BIN": os.environ["REPLAN_BIN"],
        })
        env.update(overrides)
        return env

    def prepare_ci_demand(self):
        demands_path = os.path.join(self.project, "canonical", "resource_demands.yaml")
        demands = load_yaml(demands_path)
        ci_demand = next(item for item in demands["resource_demands"] if item["id"] == "resource_demand.task-op-1234.openai-quota")
        ci_demand["unit"] = "ci_minutes"
        dump_yaml(demands_path, demands)
        capacities_path = os.path.join(self.project, "canonical", "capacities.yaml")
        capacities = load_yaml(capacities_path)
        next(item for item in capacities["capacities"] if item["resource_ref"]["id"] == "resource.service.openai.tokens")["unit"] = "ci_minutes"
        dump_yaml(capacities_path, capacities)
        return ci_demand

    def install_fake_gh(self):
        fake_bin = os.path.join(self.temp.name, "fake-gh")
        os.mkdir(fake_bin)
        path = os.path.join(fake_bin, "gh")
        with open(path, "w", encoding="utf-8") as stream:
            stream.write("""#!/usr/bin/env python3
import json, sys
endpoint = sys.argv[2]
run_id = int(endpoint.split('/')[5])
if endpoint.endswith('/jobs'):
    print(json.dumps({'jobs': [
        {'id': run_id * 10 + 1, 'name': 'test', 'status': 'completed', 'conclusion': 'success', 'started_at': '2026-10-26T00:00:00Z', 'completed_at': '2026-10-26T00:01:01Z'},
        {'id': run_id * 10 + 2, 'name': 'skip', 'status': 'completed', 'conclusion': 'skipped', 'started_at': None, 'completed_at': None},
    ]}))
else:
    print(json.dumps({'id': run_id, 'status': 'completed', 'conclusion': 'success', 'head_sha': 'abc', 'run_attempt': 1}))
""")
        os.chmod(path, os.stat(path).st_mode | stat.S_IXUSR)
        return fake_bin

    def run_helper(self, *, apply=False, env=None):
        actual_env = self.environment() if env is None else env
        if apply:
            actual_env["REPLAN_APPLY"] = "1"
        else:
            actual_env.pop("REPLAN_APPLY", None)
        proc = subprocess.run([SCRIPT], capture_output=True, text=True, env=actual_env, timeout=60)
        self.assertEqual(proc.stderr, "", proc.stderr)
        return proc, json.loads(proc.stdout)

    def test_invalid_target_prevents_all_acceptance_writes_even_when_aligned(self):
        def snapshot():
            return {p: p.read_bytes() for p in Path(self.project).rglob("*") if p.is_file()}

        self.addCleanup(setattr, OpenProjectHandler, "invalid_target", "")
        OpenProjectHandler.status_name = "Closed"
        OpenProjectHandler.start_date = OpenProjectHandler.due_date = "2026-10-26"
        before = snapshot()
        for problem in ("moved", "missing", "conflict", "stale", "different_task"):
            with self.subTest(problem=problem):
                OpenProjectHandler.invalid_target = problem
                proc, out = self.run_helper(apply=True)
                self.assertEqual(proc.returncode, 11, out)
                expected = "stale_openproject_binding" if problem == "different_task" else "openproject_write_guard_failed"
                self.assertEqual(out["error_codes"], [expected])
                self.assertIn("Re-preview", " ".join(out["operator_next_steps"]))
                self.assertEqual(OpenProjectHandler.lock_version, 3)
                self.assertEqual(before, snapshot())

    def test_stale_or_duplicate_binding_blocks_acceptance_before_local_writes(self):
        OpenProjectHandler.status_name = "Closed"
        OpenProjectHandler.start_date = OpenProjectHandler.due_date = "2026-10-26"
        bindings = load_yaml(self.bindings)
        root = bindings["openproject_private_bindings"]
        root["project"]["project_href"] = "/api/v3/projects/10"
        for problem in ("stale", "duplicate"):
            with self.subTest(problem=problem):
                if problem == "duplicate":
                    del root["project"]["project_href"]
                    root["tasks"].append(dict(root["tasks"][0]))
                dump_yaml(self.bindings, bindings)
                before = {p: p.read_bytes() for p in Path(self.project).rglob("*") if p.is_file()}
                proc, out = self.run_helper(apply=True)
                self.assertEqual(proc.returncode, 11, out)
                self.assertEqual(out["error_codes"], ["openproject_write_guard_failed"])
                self.assertIn("binding", out["errors"][0]["message"].lower())
                self.assertEqual(OpenProjectHandler.lock_version, 3)
                self.assertEqual(before, {p: p.read_bytes() for p in Path(self.project).rglob("*") if p.is_file()})

    def test_dry_run_prints_ordered_validated_plan_without_writes(self):
        before = read_text(os.path.join(self.project, "canonical", "tasks.yaml"))
        proc, out = self.run_helper()
        self.assertEqual(proc.returncode, 0, out)
        self.assertEqual(out["mode"], "dry_run")
        self.assertEqual(sorted(set(item["step"] for item in out["actions"])), [1, 2, 2.5, *range(3, 11)])
        validated = [item for item in out["actions"] if item["step"] <= 5 and item["state"] == "would_run"]
        self.assertTrue(validated)
        self.assertTrue(all(item.get("cli_dry_run", {}).get("ok") for item in validated))
        self.assertTrue(all(isinstance(item.get("command"), list) for item in validated))
        self.assertNotIn("test-token", proc.stdout)
        actual_window = next(item for item in out["actions"] if item["step"] == 6)
        self.assertEqual(actual_window["name"], "record_actual_window")
        self.assertEqual(actual_window["state"], "would_run")
        self.assertTrue(actual_window["cli_dry_run"]["ok"])
        date_step = next(item for item in out["actions"] if item["step"] == 7)
        self.assertEqual(date_step["name"], "update_openproject_dates")
        self.assertEqual(date_step["state"], "would_run")
        overlay = next(item for item in out["actions"] if item["step"] == 10)
        self.assertEqual(overlay["state"], "skipped")
        self.assertIn("accept_overlay_publish_target_not_set", out["warning_codes"])
        self.assertEqual(read_text(os.path.join(self.project, "canonical", "tasks.yaml")), before)
        self.assertFalse(any(name.startswith("evidence.2026-W44") for name in os.listdir(os.path.join(self.project, "evidence"))))

    def test_msys_long_temp_path_no_longer_refuses_at_legacy_limit(self):
        proposal_dir = os.path.join(self.project, "proposals", "open")
        long_name = f"proposal.{'long-id-' * 27}.yaml"
        original = os.path.join(proposal_dir, "proposal.adjust-remaining-task-op-1234.20260706.yaml")
        os.rename(original, os.path.join(proposal_dir, long_name))
        env = self.environment(MSYSTEM="MINGW64", TMPDIR=self.temp.name)
        proc, out = self.run_helper(env=env)
        self.assertEqual(proc.returncode, 0, out)
        self.assertNotIn("temp_path_too_long", out["error_codes"])

    def test_partial_helper_copy_keeps_overlay_scripts_unavailable_warning(self):
        partial_root = os.path.join(self.temp.name, "partial-kit")
        shutil.copytree(os.path.join(ROOT, "scripts"), os.path.join(partial_root, "scripts"),
                        ignore=shutil.ignore_patterns("__pycache__", "tests"))
        os.remove(os.path.join(partial_root, "scripts", "build-openproject-live-overlay.sh"))
        os.remove(os.path.join(partial_root, "scripts", "publish-openproject-overlay.sh"))
        env = self.environment(REPLAN_OVERLAY_PUBLISH_TARGET=os.path.join(self.temp.name, "published"))
        proc = subprocess.run(
            [os.path.join(partial_root, "scripts", "accept-task.sh")],
            capture_output=True, text=True, env=env, timeout=60,
        )
        self.assertEqual(proc.stderr, "", proc.stderr)
        out = json.loads(proc.stdout)
        self.assertEqual(proc.returncode, 0, out)
        overlay = next(item for item in out["actions"] if item["step"] == 10)
        self.assertEqual(overlay["state"], "skipped")
        self.assertIn("accept_overlay_scripts_unavailable", out["warning_codes"])
        self.assertNotIn("repository-only", json.dumps(overlay))

    def test_apply_completes_canonical_chain_and_second_run_is_no_op(self):
        dependencies_path = os.path.join(self.project, "canonical", "dependencies.yaml")
        dependencies = load_yaml(dependencies_path)
        dependency = dependencies["dependencies"][0]
        dependency["predecessor_ref"]["id"] = "task.op.1234"
        dependency["successor_ref"]["id"] = "task.offline.repair-pump"
        unrelated_dependency = dependencies["dependencies"][1]
        unrelated_dependency["successor_ref"]["id"] = "task.offline.repair-pump"
        dump_yaml(dependencies_path, dependencies)

        overlay_output = os.path.join(self.temp.name, "overlay-output")
        overlay_target = os.path.join(self.temp.name, "overlay-published")
        env = self.environment(
            REPLAN_OVERLAY_OUTPUT_DIR=overlay_output,
            REPLAN_OVERLAY_PUBLISH_TARGET=overlay_target,
        )
        proc, out = self.run_helper(apply=True, env=env)
        self.assertEqual(proc.returncode, 0, out)
        self.assertEqual(OpenProjectHandler.status_name, "Closed")
        self.assertEqual((OpenProjectHandler.start_date, OpenProjectHandler.due_date), ("2026-10-26", "2026-10-26"))
        task = next(item for item in load_yaml(os.path.join(self.project, "canonical", "tasks.yaml"))["tasks"] if item["id"] == "task.op.1234")
        self.assertEqual(task["tracking_status"], "accepted")
        self.assertEqual((task["planned_start"], task["planned_finish"]), ("2026-10-26", "2026-10-26"))
        self.assertEqual(next(item for item in out["actions"] if item["step"] == 6)["state"], "applied")
        self.assertEqual(next(item for item in out["actions"] if item["step"] == 7)["state"], "applied")
        demands = [item for item in load_yaml(os.path.join(self.project, "canonical", "resource_demands.yaml"))["resource_demands"] if item["task_ref"]["id"] == "task.op.1234"]
        self.assertTrue(all(item["status"] == "consumed" and item["remaining_amount"] == 0 for item in demands))
        evidence = sum((load_yaml(os.path.join(self.project, "evidence", name)).get("evidence") or [] for name in os.listdir(os.path.join(self.project, "evidence")) if name.endswith(".yaml")), [])
        self.assertIn("evidence.op.accept-1234", [item["id"] for item in evidence])
        audit_text = "".join(read_text(os.path.join(self.project, "audit", name)) for name in os.listdir(os.path.join(self.project, "audit")))
        self.assertIn("evidence_add", audit_text)
        self.assertIn("actual_set_remaining", audit_text)
        self.assertIn("actual_close_demand", audit_text)
        self.assertIn("actual_add_status", audit_text)
        self.assertTrue(out["new_proposal_ids"], out)
        proposal_step = next(item for item in out["actions"] if item["step"] == 8)
        self.assertEqual(proposal_step["command"][proposal_step["command"].index("--task") + 1], "task.op.1234")
        preview_command = proposal_step["cli_dry_run"]["result"]["scope"]
        self.assertEqual(preview_command, {"task": "task.op.1234"})
        self.assertEqual(set(proposal_step["proposal_ids"]), set(out["new_proposal_ids"]))
        self.assertGreater(out["out_of_scope_candidates"], 0)
        unrelated_proposal = "proposal.dependency.dependency.openai-quota-blocks-validation.mark-successor-blocked.yaml"
        self.assertFalse(os.path.exists(os.path.join(self.project, "proposals", "open", unrelated_proposal)))
        self.assertTrue(any("proposal suggest-dependencies" in text and "proposal list" in text and "human actor" in text for text in out["operator_next_steps"]))
        for proposal_id in out["new_proposal_ids"]:
            self.assertTrue(any(proposal_id in text and "proposal accept" in text and "--apply" in text for text in out["operator_next_steps"]))
        self.assertTrue(os.path.isfile(os.path.join(overlay_output, ".accept-task-publish.json")))
        self.assertTrue(os.path.isfile(os.path.join(overlay_target, "demo", "raw", "openproject_overlay.json")))

        second_proc, second = self.run_helper(apply=True, env=env)
        self.assertEqual(second_proc.returncode, 0, second)
        self.assertTrue(second["no_op"], second)
        self.assertEqual(second["counts"]["applied"], 0)
        self.assertEqual(next(item for item in second["actions"] if item["step"] == 6)["state"], "already_done")
        second_dates = next(item for item in second["actions"] if item["step"] == 7)
        self.assertEqual(second_dates["state"], "already_done")
        self.assertTrue(second_dates["cli_dry_run"]["no_op"])
        second_status = next(item for item in second["actions"] if item["step"] == 9)
        self.assertEqual(second_status["state"], "already_done")
        # An accepted work package is recognised from inspect, without a
        # status dry run that could fail for an unrelated reason.
        self.assertNotIn("cli_dry_run", second_status)

        # A date push that failed after RePlan recorded the window is retried.
        OpenProjectHandler.start_date = ""
        OpenProjectHandler.due_date = ""
        third_proc, third = self.run_helper(apply=True, env=env)
        self.assertEqual(third_proc.returncode, 0, third)
        self.assertEqual(next(item for item in third["actions"] if item["step"] == 6)["state"], "already_done")
        self.assertEqual(next(item for item in third["actions"] if item["step"] == 7)["state"], "applied")
        self.assertEqual((OpenProjectHandler.start_date, OpenProjectHandler.due_date), ("2026-10-26", "2026-10-26"))

    def interrupt_acceptance(self, command, **settings):
        proxy = os.path.join(self.temp.name, "replan-proxy.py")
        with open(proxy, "w", encoding="utf-8") as stream:
            stream.write("""#!/usr/bin/env python3
import json, os, sys
args = sys.argv[1:]
if ('--apply' in args and args[args.index('--project') + 1] == os.environ['REPLAN_PROJECT']
        and os.environ['FAIL_COMMAND'] in ' '.join(args)):
    print(json.dumps({'ok': False, 'errors': [{'code': 'injected_failure', 'message': 'injected middle failure'}]}))
    raise SystemExit(2)
os.execv(os.environ['REAL_REPLAN'], [os.environ['REAL_REPLAN'], *args])
""")
        os.chmod(proxy, os.stat(proxy).st_mode | stat.S_IXUSR)
        self.prepare_ci_demand()
        demands_path = Path(self.project, "canonical", "resource_demands.yaml")
        demands = load_yaml(demands_path)
        human = next(d for d in demands["resource_demands"] if d["id"].endswith(".implementer"))
        human["resource_ref"]["id"] = "resource.human.operator"
        dump_yaml(demands_path, demands)
        env = self.environment(REPLAN_ACCEPT_CI_MINUTES="12", REPLAN_ACCEPT_REVIEW_MINUTES="45")
        env.update(settings)
        env.pop("REPLAN_ACCEPT_AT")
        # Give each helper process a deterministic default clock without
        # introducing a production setting or depending on test duration.
        Path(self.temp.name, "sitecustomize.py").write_text("""import datetime, os
class Clock(datetime.datetime):
    @classmethod
    def now(cls, tz=None):
        return cls.fromisoformat(os.environ["TEST_NOW"]).astimezone(tz)
datetime.datetime = Clock
""")
        env.update(PYTHONPATH=self.temp.name, TZ="UTC0", TEST_NOW="2026-10-26T05:00:00+00:00")
        proc, out = self.run_helper(apply=True, env=dict(
            env, REPLAN_BIN=proxy, REAL_REPLAN=env["REPLAN_BIN"], FAIL_COMMAND=command))
        self.assertEqual(proc.returncode, 7, out)
        self.assertEqual(out["error_codes"], ["injected_failure"])
        env["TEST_NOW"] = "2026-10-29T10:00:00+00:00"
        return env, out

    def acceptance_totals(self, at):
        result = json.loads(subprocess.check_output([
            os.environ["REPLAN_BIN"], "actual", "list", "--project", self.project,
            "--task", "task.op.1234", "--format", "json",
        ]))["result"]
        totals = {}
        for item in result["actuals"]:
            if item["type"] != "work_consumed":
                continue
            self.assertEqual(item["occurred_at"], at)
            count, amount = totals.get(item["unit"], (0, 0))
            totals[item["unit"]] = (count + 1, amount + item.get("corrected_to", item["amount"]))
        return totals

    def check_resume(self, command, failed_step):
        env, partial = self.interrupt_acceptance(command)
        self.assertEqual(partial["failed_step"]["step"], failed_step)
        if failed_step == 4:
            closed = [item["demand_id"] for item in partial["applied_so_far"] if item["step"] == 4]
            self.assertIn("resource_demand.task-op-1234.implementer", closed)
        at = self.acceptance_file("evidence")[1]["observed_at"]
        self.assertEqual(at, "2026-10-26T05:00:00+00:00")
        expected = {"ci_minutes": (1, 12), "hours": (1, 0.75)}
        before = {"ci_minutes": (1, 12)} if failed_step == 2.5 else expected
        self.assertEqual(self.acceptance_totals(at), before)
        proc, preview = self.run_helper(env=env)
        self.assertEqual(proc.returncode, 0, preview)
        self.assertEqual(preview["accept_at"], at)
        self.assertEqual(self.acceptance_totals(at), before)
        for first in (True, False):
            proc, resumed = self.run_helper(apply=True, env=env)
            self.assertEqual(proc.returncode, 0, resumed)
            self.assertEqual(resumed["accept_at"], at)
            self.assertEqual(resumed["no_op"], not first)
            self.assertEqual(self.acceptance_totals(at), expected)
            tasks = load_yaml(Path(self.project, "canonical", "tasks.yaml"))["tasks"]
            task = next(item for item in tasks if item["id"] == "task.op.1234")
            self.assertEqual(task["tracking_status"], "accepted")
            for action in resumed["actions"]:
                argv = action.get("command", [])
                if "--occurred-at" in argv:
                    self.assertEqual(argv[argv.index("--occurred-at") + 1], at)

    def test_resume_after_ci(self):
        self.check_resume("--amount 0.75", 2.5)

    def test_resume_after_review(self):
        self.check_resume("actual set-remaining", 3)

    def test_resume_during_close_after_review_demand_closed(self):
        self.check_resume("actual close-demand --project " + self.project +
                          " --demand resource_demand.task-op-1234.openai-quota", 4)

    def test_resume_after_accepted_status(self):
        self.check_resume("task record-actual-window", 6)

    def acceptance_file(self, key):
        for path in Path(self.project, key).glob("*.yaml"):
            for item in load_yaml(path)[key]:
                if item["id"] == "evidence.op.accept-1234" or item.get("unit") == "ci_minutes":
                    return path, item
        self.fail(f"Missing {key}")

    def assert_conflict(self, env):
        def snapshot():
            return {p: p.read_bytes() for p in Path(self.project).rglob("*") if p.is_file()}

        before = snapshot()
        proc, out = self.run_helper(apply=True, env=env)
        self.assertEqual(proc.returncode, 11, out)
        self.assertEqual(out["error_codes"], ["acceptance_conflict"])
        self.assertEqual(snapshot(), before)
        self.assertEqual(OpenProjectHandler.lock_version, 3)

    def test_conflicting_decision_or_actual_refused_before_writes(self):
        env, _ = self.interrupt_acceptance("--amount 0.75")
        for key, value in {
            "REPLAN_ACCEPT_AT": "2024-01-01T00:00:00Z", "REPLAN_ACCEPTED_BY": "actor.human.ivan",
            "REPLAN_ACCEPT_SUMMARY": "Different decision", "REPLAN_ACCEPT_EVIDENCE_ID": "evidence.other",
            "REPLAN_ACCEPT_CI_MINUTES": "13", "REPLAN_ACCEPT_REVIEW_MINUTES": "0",
            "REPLAN_ACTOR": "actor.human.ivan",
        }.items():
            with self.subTest(key=key):
                self.assert_conflict(dict(env, **{key: value}))
        self.assert_conflict(dict(env, REPLAN_ACCEPT_REVIEW_MINUTES="45.1"))
        for key, changes in (
            ("evidence", [{"targets": [{"kind": "task", "id": "task.offline.repair-pump"}]},
                          {"subtype": "different"}, {"actor_ref": None}]),
            ("actuals", [{"amount": 13}, {"unit": "hours"}, {"measurement": "measured"},
                         {"type": "correction"}, {"occurred_at": "2024-01-01T00:00:00Z"},
                         {"evidence_refs": [{"kind": "evidence", "id": "evidence.other"}]},
                         {"task_ref": {"kind": "task", "id": "task.offline.repair-pump"}},
                         {"demand_ref": {"kind": "resource_demand", "id": "resource_demand.other"}},
                         {"resource_ref": {"kind": "resource", "id": "resource.human.ivan"}}]),
        ):
            path, original = self.acceptance_file(key)
            saved = path.read_bytes()
            for change in changes:
                with self.subTest(change=change):
                    dump_yaml(path, {key: [dict(original, **change)]})
                    self.assert_conflict(env)
            path.write_bytes(saved)

    def test_alternate_actual_id_and_duplicate(self):
        env, _ = self.interrupt_acceptance("--amount 0.75")
        path, actual = self.acceptance_file("actuals")
        alternate = dict(actual, id="actual.other-id")
        dump_yaml(path, {"actuals": [actual, alternate]})
        self.assert_conflict(env)
        dump_yaml(path, {"actuals": [alternate]})
        proc, preview = self.run_helper(env=env)
        self.assertEqual(proc.returncode, 0, preview)
        ci = next(item for item in preview["actions"] if item["step"] == 2)
        self.assertEqual((ci["state"], ci["actual_id"]), ("already_done", alternate["id"]))

    def test_review_demand_and_recorded_review_amount_must_match(self):
        env, _ = self.interrupt_acceptance("actual set-remaining")
        path = Path(self.project, "canonical", "resource_demands.yaml")
        demands = load_yaml(path)
        human = next(d for d in demands["resource_demands"] if d["id"].endswith(".implementer"))
        other = dict(human, id="resource_demand.task-op-1234.other")
        demands["resource_demands"].append(other)
        dump_yaml(path, demands)
        self.assert_conflict(dict(env, REPLAN_ACCEPT_REVIEW_DEMAND=other["id"]))
        for path in Path(self.project, "actuals").glob("*.yaml"):
            doc = load_yaml(path)
            for item in doc["actuals"]:
                if item.get("demand_ref", {}).get("id") == human["id"]:
                    item["amount"] = 1
                    dump_yaml(path, doc)
                    self.assert_conflict(env)
                    return
        self.fail("Missing review consumption")

    def test_measured_identity_includes_runs_and_billable_minutes(self):
        fake = self.install_fake_gh()
        env, _ = self.interrupt_acceptance("--amount 0.75", REPLAN_ACCEPT_CI_MINUTES="",
                                           REPLAN_ACCEPT_CI_RUNS="123,456", REPLAN_GITHUB_REPOSITORY="acme/widget",
                                           PATH=f"{fake}:{os.environ['PATH']}")
        self.assert_conflict(dict(env, REPLAN_ACCEPT_CI_RUNS="123,789"))
        gh = Path(fake, "gh")
        gh.write_text(gh.read_text().replace("00:01:01", "00:02:01"))
        self.assert_conflict(env)

    def test_decision_pins_amount_before_any_consumption_and_legacy_refuses_to_guess(self):
        env, _ = self.interrupt_acceptance("--amount 12")
        self.assert_conflict(dict(env, REPLAN_ACCEPT_CI_MINUTES="9"))
        path, item = self.acceptance_file("evidence")
        item["summary"] = item["summary"].split("\nRePlan acceptance v1: ")[0]
        dump_yaml(path, {"evidence": [item]})
        self.assert_conflict(env)
        self.assert_conflict(dict(env, REPLAN_ACCEPT_CI_MINUTES="0"))

    def test_external_acceptance_stays_no_op(self):
        path = Path(self.project, "canonical", "tasks.yaml")
        tasks = load_yaml(path)
        next(t for t in tasks["tasks"] if t["id"] == "task.op.1234")["tracking_status"] = "accepted"
        dump_yaml(path, tasks)
        proc, out = self.run_helper(apply=True)
        self.assertEqual(proc.returncode, 0, out)
        self.assertTrue(out["no_op"])
        self.assertEqual(OpenProjectHandler.lock_version, 3)

    def test_nonzero_ci_minutes_uses_the_tasks_single_ci_demand(self):
        ci_demand = self.prepare_ci_demand()

        env = self.environment(REPLAN_ACCEPT_CI_MINUTES="12")
        proc, out = self.run_helper(apply=True, env=env)
        self.assertEqual(proc.returncode, 0, out)
        ci_step = next(item for item in out["actions"] if item["step"] == 2)
        self.assertEqual(ci_step["state"], "applied")
        self.assertEqual(ci_step["source"], "stated")
        actuals = sum((load_yaml(os.path.join(self.project, "actuals", name)).get("actuals") or [] for name in os.listdir(os.path.join(self.project, "actuals")) if name.endswith(".yaml")), [])
        recorded = [item for item in actuals if item.get("demand_ref", {}).get("id") == ci_demand["id"]]
        self.assertEqual([(item["amount"], item["unit"], item.get("measurement")) for item in recorded], [(12, "ci_minutes", "stated")])

    def test_ci_runs_are_measured_and_booked_in_dry_run_and_apply(self):
        ci_demand = self.prepare_ci_demand()
        fake_bin = self.install_fake_gh()
        env = self.environment(
            REPLAN_ACCEPT_CI_RUNS="123, 456",
            REPLAN_GITHUB_REPOSITORY="acme/widget",
            PATH=f"{fake_bin}:{os.environ['PATH']}",
        )
        actuals_before = sorted(os.listdir(os.path.join(self.project, "actuals")))
        proc, preview = self.run_helper(env=env)
        self.assertEqual(proc.returncode, 0, preview)
        ci_step = next(item for item in preview["actions"] if item["name"] == "record_ci_minutes")
        self.assertEqual((ci_step["source"], ci_step["ci_minutes"], ci_step["run_ids"]), ("measured", 4.0, ["123", "456"]))
        self.assertEqual(preview["github_actions_minutes"]["totals"]["billable_minutes"], 4)
        self.assertEqual(sorted(os.listdir(os.path.join(self.project, "actuals"))), actuals_before)

        proc, out = self.run_helper(apply=True, env=env)
        self.assertEqual(proc.returncode, 0, out)
        actuals = sum((load_yaml(os.path.join(self.project, "actuals", name)).get("actuals") or [] for name in os.listdir(os.path.join(self.project, "actuals")) if name.endswith(".yaml")), [])
        recorded = [item for item in actuals if item.get("demand_ref", {}).get("id") == ci_demand["id"]]
        self.assertEqual([(item["amount"], item["unit"], item.get("measurement")) for item in recorded], [(4, "ci_minutes", "measured")])
        evidence = sum((load_yaml(os.path.join(self.project, "evidence", name)).get("evidence") or [] for name in os.listdir(os.path.join(self.project, "evidence")) if name.endswith(".yaml")), [])
        accepted = next(item for item in evidence if item["id"] == "evidence.op.accept-1234")
        self.assertIn("CI measured from GitHub Actions runs 123, 456: 4 billable minutes.", accepted["summary"])

    def test_conflicting_ci_settings_are_refused_before_github(self):
        env = self.environment(REPLAN_ACCEPT_CI_RUNS="123", REPLAN_ACCEPT_CI_MINUTES="4")
        proc, out = self.run_helper(apply=True, env=env)
        self.assertEqual(proc.returncode, 8, out)
        self.assertEqual(out["error_codes"], ["conflicting_ci_settings"])

    def test_review_minutes_use_linked_human_demand_and_rerun_idempotently(self):
        demands_path = os.path.join(self.project, "canonical", "resource_demands.yaml")
        demands = load_yaml(demands_path)
        demand = next(item for item in demands["resource_demands"] if item["id"] == "resource_demand.task-op-1234.implementer")
        demand["resource_ref"]["id"] = "resource.human.operator"
        dump_yaml(demands_path, demands)
        env = self.environment(REPLAN_ACCEPT_REVIEW_MINUTES="45")

        proc, out = self.run_helper(apply=True, env=env)
        self.assertEqual(proc.returncode, 0, out)
        review = next(item for item in out["actions"] if item["name"] == "record_review_minutes")
        self.assertEqual((review["step"], review["state"], review["amount"], review["unit"]), (2.5, "applied", 0.75, "hours"))
        actuals = sum((load_yaml(os.path.join(self.project, "actuals", name)).get("actuals") or [] for name in os.listdir(os.path.join(self.project, "actuals")) if name.endswith(".yaml")), [])
        recorded = [item for item in actuals if item.get("demand_ref", {}).get("id") == demand["id"]]
        self.assertEqual([(item["amount"], item["resource_ref"]["id"], item.get("measurement")) for item in recorded], [(0.75, "resource.human.operator", "stated")])
        evidence = sum((load_yaml(os.path.join(self.project, "evidence", name)).get("evidence") or [] for name in os.listdir(os.path.join(self.project, "evidence")) if name.endswith(".yaml")), [])
        self.assertIn("Review time stated by actor.human.operator: 45 minutes.", next(item for item in evidence if item["id"] == "evidence.op.accept-1234")["summary"])

        proc, second = self.run_helper(apply=True, env=env)
        self.assertEqual(proc.returncode, 0, second)
        review = next(item for item in second["actions"] if item["name"] == "record_review_minutes")
        self.assertEqual(review["state"], "already_done")

    def test_review_minutes_fall_back_to_only_human_demand(self):
        actors_path = os.path.join(self.project, "canonical", "actors.yaml")
        actors = load_yaml(actors_path)
        next(item for item in actors["actors"] if item["id"] == "actor.human.operator").pop("resource_ref", None)
        dump_yaml(actors_path, actors)
        resources_path = os.path.join(self.project, "canonical", "resources.yaml")
        resources = load_yaml(resources_path)
        next(item for item in resources["resources"] if item["id"] == "resource.human.operator").pop("actor_ref", None)
        dump_yaml(resources_path, resources)
        proc, out = self.run_helper(env=self.environment(REPLAN_ACCEPT_REVIEW_MINUTES="30"))
        self.assertEqual(proc.returncode, 0, out)
        review = next(item for item in out["actions"] if item["name"] == "record_review_minutes")
        self.assertEqual(review["demand_id"], "resource_demand.task-op-1234.implementer")
        self.assertEqual(review["resource_id"], "resource.human.ivan")

    def test_review_demand_ambiguity_names_candidates(self):
        actors_path = os.path.join(self.project, "canonical", "actors.yaml")
        actors = load_yaml(actors_path)
        next(item for item in actors["actors"] if item["id"] == "actor.human.operator").pop("resource_ref", None)
        dump_yaml(actors_path, actors)
        resources_path = os.path.join(self.project, "canonical", "resources.yaml")
        resources = load_yaml(resources_path)
        next(item for item in resources["resources"] if item["id"] == "resource.human.operator").pop("actor_ref", None)
        dump_yaml(resources_path, resources)
        demands_path = os.path.join(self.project, "canonical", "resource_demands.yaml")
        demands = load_yaml(demands_path)
        demands["resource_demands"].append({
            "id": "resource_demand.task-op-1234.second-human",
            "task_ref": {"kind": "task", "id": "task.op.1234"},
            "resource_ref": {"kind": "resource", "id": "resource.human.petr"},
            "resource_class": "human", "role": "reviewer", "unit": "hours",
            "planned_amount": 1, "remaining_amount": 1, "criticality": "required", "status": "active",
        })
        dump_yaml(demands_path, demands)
        proc, out = self.run_helper(env=self.environment(REPLAN_ACCEPT_REVIEW_MINUTES="30"))
        self.assertEqual(proc.returncode, 2, out)
        self.assertEqual(out["error_codes"], ["review_demand_ambiguous"])
        self.assertEqual(out["review_demand_candidates"], [
            "resource_demand.task-op-1234.implementer",
            "resource_demand.task-op-1234.second-human",
        ])

    def test_utc_accept_at_after_project_midnight_uses_local_date(self):
        env = self.environment(
            REPLAN_ACCEPT_AT="2026-10-25T18:00:00Z",
            REPLAN_ACCEPT_CI_MINUTES="12",
        )
        demands_path = os.path.join(self.project, "canonical", "resource_demands.yaml")
        demands = load_yaml(demands_path)
        ci_demand = next(item for item in demands["resource_demands"] if item["id"] == "resource_demand.task-op-1234.openai-quota")
        ci_demand["unit"] = "ci_minutes"
        dump_yaml(demands_path, demands)
        capacities_path = os.path.join(self.project, "canonical", "capacities.yaml")
        capacities = load_yaml(capacities_path)
        next(item for item in capacities["capacities"] if item["resource_ref"]["id"] == "resource.service.openai.tokens")["unit"] = "ci_minutes"
        dump_yaml(capacities_path, capacities)

        proc, out = self.run_helper(apply=True, env=env)
        self.assertEqual(proc.returncode, 0, out)
        task = next(item for item in load_yaml(os.path.join(self.project, "canonical", "tasks.yaml"))["tasks"] if item["id"] == "task.op.1234")
        self.assertEqual((task["planned_start"], task["planned_finish"]), ("2026-10-26", "2026-10-26"))
        self.assertEqual((OpenProjectHandler.start_date, OpenProjectHandler.due_date), ("2026-10-26", "2026-10-26"))
        actuals = sum((load_yaml(os.path.join(self.project, "actuals", name)).get("actuals") or [] for name in os.listdir(os.path.join(self.project, "actuals")) if name.endswith(".yaml")), [])
        accepted = [item for item in actuals if item.get("occurred_at") == "2026-10-25T18:00:00Z"]
        self.assertTrue(accepted)
        self.assertTrue(all(item["status_date"] == "2026-10-26" for item in accepted))
        audit_records = []
        for name in os.listdir(os.path.join(self.project, "audit")):
            if name.endswith(".jsonl"):
                audit_records.extend(json.loads(line) for line in read_text(os.path.join(self.project, "audit", name)).splitlines() if line.strip())
        status = next(item for item in audit_records if item.get("operation") == "actual_add_status" and item.get("occurred_at") == "2026-10-25T18:00:00Z")
        self.assertEqual(status["status_date"], "2026-10-26")

    def test_refusals_happen_before_writes(self):
        evidence_dir = os.path.join(self.project, "evidence")
        before = sorted(os.listdir(evidence_dir))
        cases = (
            ({"REPLAN_TASK": "task.missing"}, 4, "task_not_found"),
            ({"REPLAN_ACCEPTED_BY": "actor.missing"}, 2, "actor_not_found"),
            ({"REPLAN_ACTOR": "actor.missing"}, 2, "actor_not_found"),
        )
        for changes, exit_code, error_code in cases:
            with self.subTest(error_code=error_code, changes=changes):
                env = self.environment(**changes)
                proc, out = self.run_helper(apply=True, env=env)
                self.assertEqual(proc.returncode, exit_code, out)
                self.assertEqual(out["error_codes"], [error_code])
                self.assertEqual(sorted(os.listdir(evidence_dir)), before)

        tasks_path = os.path.join(self.project, "canonical", "tasks.yaml")
        tasks = load_yaml(tasks_path)
        next(task for task in tasks["tasks"] if task["id"] == "task.op.1234")["tracking_status"] = "in_progress"
        dump_yaml(tasks_path, tasks)
        proc, out = self.run_helper(apply=True)
        self.assertEqual(proc.returncode, 11, out)
        self.assertEqual(out["error_codes"], ["task_not_review_ready"])
        self.assertEqual(out["task_status"], "in_progress")
        self.assertEqual(sorted(os.listdir(evidence_dir)), before)

    def test_missing_required_setting_and_apply_token_are_usage_errors(self):
        for setting, apply, code in (
            ("REPLAN_ACCEPT_SUMMARY", False, "missing_setting"),
            ("REPLAN_TEST_OPENPROJECT_TOKEN", True, "token_env_not_set"),
        ):
            with self.subTest(setting=setting):
                env = self.environment()
                env.pop(setting)
                proc, out = self.run_helper(apply=apply, env=env)
                self.assertEqual(proc.returncode, 8, out)
                self.assertEqual(out["error_codes"], [code])

    def test_missing_token_only_skips_openproject_in_dry_run(self):
        env = self.environment()
        env.pop("REPLAN_TEST_OPENPROJECT_TOKEN")
        proc, out = self.run_helper(env=env)
        self.assertEqual(proc.returncode, 0, out)
        date_step = next(item for item in out["actions"] if item["step"] == 7)
        self.assertEqual(date_step["name"], "update_openproject_dates")
        self.assertEqual(date_step["state"], "skipped")
        openproject = next(item for item in out["actions"] if item["step"] == 9)
        self.assertEqual(openproject["state"], "skipped")
        self.assertIn("token_env_not_set", out["warning_codes"])

    def test_unknown_actual_window_is_skipped_without_failing_acceptance(self):
        tasks_path = os.path.join(self.project, "canonical", "tasks.yaml")
        tasks = load_yaml(tasks_path)
        next(task for task in tasks["tasks"] if task["id"] == "task.op.1234")["tracking_status"] = "accepted"
        dump_yaml(tasks_path, tasks)
        evidence_path = os.path.join(self.project, "evidence", "evidence.accept-existing.yaml")
        dump_yaml(evidence_path, {"evidence": [{
            "id": "evidence.op.accept-1234", "type": "decision", "subtype": "operator_acceptance",
            "source": "chat", "observed_at": "2026-10-26T12:00:00+07:00", "confidence": "observed",
            "actor_ref": {"kind": "actor", "id": "actor.human.operator"},
            "summary": self.environment()["REPLAN_ACCEPT_SUMMARY"],
            "targets": [{"kind": "task", "id": "task.op.1234"}],
        }]})

        proc, out = self.run_helper()
        self.assertEqual(proc.returncode, 0, out)
        actual_window = next(item for item in out["actions"] if item["step"] == 6)
        self.assertEqual(actual_window["state"], "skipped")
        self.assertIn("actual_window_unknown", out["warning_codes"])
        date_step = next(item for item in out["actions"] if item["step"] == 7)
        self.assertEqual(date_step["state"], "skipped")


if __name__ == "__main__":
    unittest.main()
