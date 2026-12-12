import http.server
import json
import os
import subprocess
import sys
import tempfile
import threading
import unittest

import yaml
import openproject_bindings
import openproject_rescheduling


ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
LIB = os.path.join(ROOT, "scripts", "lib")


def working_week():
    return {"_embedded": {"elements": [
        {"day": day, "name": name, "working": day <= 5}
        for day, name in enumerate(
            ("Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"),
            1,
        )
    ]}}


class ReschedulingReportTest(unittest.TestCase):
    def run_module(self, module, *args, env):
        settings = {
            "REPLAN_OPENPROJECT_TOKEN_ENV": "REPLAN_TEST_OPENPROJECT_TOKEN",
            "REPLAN_TEST_OPENPROJECT_TOKEN": "test-token",
            "REPLAN_OPENPROJECT_PERIMETER_KEY": "",
            "REPLAN_OVERLAY_PUBLISH_TARGET": "",
            "REPLAN_OPENPROJECT_FROM_FILE": "",
            "REPLAN_OPENPROJECT_IMPORT_JSON": "",
        }
        proc = subprocess.run(
            [sys.executable, "-m", module, *args], capture_output=True, text=True,
            env={**os.environ, "PYTHONPATH": LIB, **settings, **env}, timeout=60,
        )
        return proc.returncode, json.loads(proc.stdout)

    def start_server(self, handler):
        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        return f"http://127.0.0.1:{server.server_address[1]}"

    def write_project(self, tmp, tasks, dependencies, dependency_bindings=None):
        canonical = os.path.join(tmp, "canonical")
        os.makedirs(canonical)
        os.makedirs(os.path.join(tmp, ".replan"))
        for name in ("policy", "project"):
            with open(os.path.join(tmp, ".replan", name + ".yaml"), "w") as fh:
                yaml.safe_dump({name: {}}, fh)
        for name in ("actors", "resources", "resource_pools", "resource_demands", "capacities", "availability"):
            with open(os.path.join(canonical, name + ".yaml"), "w") as fh:
                yaml.safe_dump({name: []}, fh)
        with open(os.path.join(canonical, "tasks.yaml"), "w") as fh:
            yaml.safe_dump({"tasks": tasks}, fh)
        with open(os.path.join(canonical, "dependencies.yaml"), "w") as fh:
            yaml.safe_dump({"dependencies": dependencies}, fh)
        with open(os.path.join(canonical, "current_plan.yaml"), "w") as fh:
            yaml.safe_dump({"current_plan": {"included_tasks": [
                {"kind": "task", "id": task["id"]} for task in tasks
            ]}}, fh)
        bindings = os.path.join(tmp, "bindings.yaml")
        with open(bindings, "w") as fh:
            yaml.safe_dump({"openproject_private_bindings": {
                "tasks": [
                    {"replan_task_id": task["id"], "source_ref": {
                        "source": "openproject", "object_type": "work_package",
                        "object_id": str(index),
                    }}
                    for index, task in enumerate(tasks, 1)
                ],
                "dependencies": dependency_bindings or [],
                "resources": [],
            }}, fh)
        return bindings

    def relation_env(self, tmp, bindings, base):
        return {
            "REPLAN_PROJECT": tmp,
            "REPLAN_OPENPROJECT_BINDINGS_PATH": bindings,
            "REPLAN_OPENPROJECT_BASE_URL": base,
            "REPLAN_OPENPROJECT_PROJECT_ID": "test-project",
            "REPLAN_APPLY": "1",
        }

    def test_relation_apply_keeps_binding_added_during_remote_read(self):
        class OpenProject(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                # The relation helper has loaded its snapshot before this request.
                openproject_bindings.append_task_binding(bindings, "task.c", {
                    "source": "openproject", "object_type": "work_package", "object_id": "3",
                })
                relation = {"id": 9, "type": "relates", "_links": {
                    "from": {"href": "/api/v3/work_packages/1"},
                    "to": {"href": "/api/v3/work_packages/2"},
                }}
                body = json.dumps({"total": 1, "pageSize": 500, "offset": 1,
                                   "_embedded": {"elements": [relation]}}).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/hal+json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *_args):
                pass

        tasks = [{"id": "task.a", "title": "A"}, {"id": "task.b", "title": "B"}]
        dependencies = [{
            "id": "dep.related", "type": "relates",
            "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.b"},
        }]
        with tempfile.TemporaryDirectory() as tmp:
            bindings = self.write_project(tmp, tasks, dependencies)
            env = self.relation_env(tmp, bindings, self.start_server(OpenProject))
            code, out = self.run_module("apply_openproject_relations", "--root-dir", ROOT, env=env)
            self.assertEqual(code, 0, out)
            document = openproject_bindings.load(bindings)
            self.assertEqual(openproject_bindings.task_maps(document)[0], {
                "task.a": "1", "task.b": "2", "task.c": "3",
            })
            self.assertEqual(openproject_bindings.dependency_maps(document)[0], {"dep.related": "9"})

    def test_relates_dry_run_plans_create_and_matches_reverse_without_rescheduling(self):
        def handler(relations):
            class OpenProject(http.server.BaseHTTPRequestHandler):
                def do_GET(self):
                    body = json.dumps({
                        "total": len(relations), "pageSize": 500, "offset": 1,
                        "_embedded": {"elements": relations},
                    }).encode()
                    self.send_response(200)
                    self.send_header("Content-Type", "application/hal+json")
                    self.send_header("Content-Length", str(len(body)))
                    self.end_headers()
                    self.wfile.write(body)

                def do_POST(self):
                    raise AssertionError("dry run must not create a relation")

                def log_message(self, *_args):
                    pass
            return OpenProject

        tasks = [{"id": "task.a", "title": "A"}, {"id": "task.b", "title": "B"}]
        deps = [{
            "id": "dep.related", "type": "relates",
            "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.b"},
        }]
        cases = (
            ("missing", [], "create_relation", ""),
            ("reverse existing", [{
                "id": 9, "type": "relates", "_links": {
                    "from": {"href": "/api/v3/work_packages/2"},
                    "to": {"href": "/api/v3/work_packages/1"},
                },
            }], "match_existing_relation", "9"),
        )
        for name, relations, action, relation_id in cases:
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                bindings = self.write_project(tmp, tasks, deps)
                base = self.start_server(handler(relations))
                env = self.relation_env(tmp, bindings, base)
                env["REPLAN_APPLY"] = ""
                code, out = self.run_module(
                    "apply_openproject_relations", "--root-dir", ROOT, env=env,
                )
                self.assertEqual(code, 0, out)
                self.assertEqual(out["actions"][0]["action"], action)
                self.assertEqual(out["actions"][0]["relation_type"], "relates")
                self.assertEqual(out["actions"][0]["openproject_relation_id"], relation_id)
                self.assertEqual(out["restored_work_packages"], [])

    def test_unsupported_dependency_type_is_reported_in_errors(self):
        class OpenProject(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                body = json.dumps({"total": 0, "pageSize": 500, "offset": 1,
                                   "_embedded": {"elements": []}}).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/hal+json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def do_POST(self):
                raise AssertionError("an unsupported type must not create a relation")

            def log_message(self, *_args):
                pass

        tasks = [{"id": "task.a", "title": "A"}, {"id": "task.b", "title": "B"},
                 {"id": "task.unbound", "title": "U"}]
        deps = [
            {"id": "dep.input", "type": "requires_input_from",
             "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.b"}},
            {"id": "dep.unbound", "type": "relates",
             "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.missing"}},
        ]
        with tempfile.TemporaryDirectory() as tmp:
            bindings = self.write_project(tmp, tasks, deps)
            env = self.relation_env(tmp, bindings, self.start_server(OpenProject))
            env["REPLAN_APPLY"] = ""
            code, out = self.run_module("apply_openproject_relations", "--root-dir", ROOT, env=env)
        self.assertNotEqual(code, 0, out)
        self.assertFalse(out["ok"])
        self.assertEqual(out["counts"]["errors"], 2)
        self.assertEqual(sorted(out["error_codes"]), ["task_binding_missing", "unsupported_dependency_type"])
        unsupported = next(e for e in out["errors"] if e["code"] == "unsupported_dependency_type")
        self.assertEqual(unsupported["target"], {"kind": "dependency", "id": "dep.input"})
        self.assertEqual(unsupported["supported_types"], ["finish_to_start", "blocks", "relates"])
        self.assertIn("requires_input_from", unsupported["message"])

    def test_relation_pair_conflicts_are_skipped_before_post(self):
        def handler(relations):
            class OpenProject(http.server.BaseHTTPRequestHandler):
                def do_GET(self):
                    body = json.dumps({
                        "total": len(relations), "pageSize": 500, "offset": 1,
                        "_embedded": {"elements": relations},
                    }).encode()
                    self.send_response(200)
                    self.send_header("Content-Type", "application/hal+json")
                    self.send_header("Content-Length", str(len(body)))
                    self.end_headers()
                    self.wfile.write(body)

                def do_POST(self):
                    raise AssertionError("pair conflicts must be skipped before POST")

                def log_message(self, *_args):
                    pass
            return OpenProject

        tasks = [{"id": "task.a", "title": "A"}, {"id": "task.b", "title": "B"}]
        cases = (
            (
                "live pair",
                [{"id": "dep.related", "type": "relates", "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.b"}}],
                [{"id": 9, "type": "blocks", "_links": {"from": {"href": "/api/v3/work_packages/2"}, "to": {"href": "/api/v3/work_packages/1"}}}],
                "9", "blocks", "",
            ),
            (
                "plan pair",
                [
                    {"id": "dep.blocks", "type": "blocks", "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.b"}},
                    {"id": "dep.related", "type": "relates", "predecessor_ref": {"id": "task.b"}, "successor_ref": {"id": "task.a"}},
                ],
                [], "", "blocks", "dep.blocks",
            ),
            (
                "plan pair matching one live relation",
                [
                    {"id": "dep.related.one", "type": "relates", "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.b"}},
                    {"id": "dep.related.two", "type": "relates", "predecessor_ref": {"id": "task.b"}, "successor_ref": {"id": "task.a"}},
                ],
                [{"id": 9, "type": "relates", "_links": {"from": {"href": "/api/v3/work_packages/1"}, "to": {"href": "/api/v3/work_packages/2"}}}],
                "9", "relates", "dep.related.one",
            ),
        )
        for name, dependencies, relations, relation_id, relation_type, dependency_id in cases:
            with self.subTest(name), tempfile.TemporaryDirectory() as tmp:
                bindings = self.write_project(tmp, tasks, dependencies)
                base = self.start_server(handler(relations))
                env = self.relation_env(tmp, bindings, base)
                env["REPLAN_APPLY"] = ""
                code, out = self.run_module("apply_openproject_relations", "--root-dir", ROOT, env=env)
                self.assertEqual(code, 11, out)
                skipped = [item for item in out["actions"] if item["action"] == "skip_relation"]
                self.assertEqual(len(skipped), 1, out)
                self.assertEqual(skipped[0]["reason"], "openproject_pair_already_related")
                self.assertEqual(skipped[0]["existing_openproject_relation_id"], relation_id)
                self.assertEqual(skipped[0]["existing_relation_type"], relation_type)
                self.assertEqual(skipped[0]["existing_replan_dependency_id"], dependency_id)
                self.assertEqual(out["warning_codes"], ["openproject_pair_already_related"])
                self.assertEqual(out["counts"]["skipped_relation"], 1)

    def test_relation_pair_conflicts_apply_only_the_first_plan_dependency(self):
        posts = []

        class OpenProject(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                body = json.dumps({
                    "total": 0, "pageSize": 500, "offset": 1,
                    "_embedded": {"elements": []},
                }).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/hal+json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def do_POST(self):
                payload = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)))
                posts.append(payload)
                body = json.dumps({"id": 10, **payload}).encode()
                self.send_response(201)
                self.send_header("Content-Type", "application/hal+json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *_args):
                pass

        tasks = [{"id": "task.a", "title": "A"}, {"id": "task.b", "title": "B"}]
        dependencies = [
            {"id": "dep.blocks", "type": "blocks", "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.b"}},
            {"id": "dep.related", "type": "relates", "predecessor_ref": {"id": "task.b"}, "successor_ref": {"id": "task.a"}},
        ]
        with tempfile.TemporaryDirectory() as tmp:
            bindings = self.write_project(tmp, tasks, dependencies)
            base = self.start_server(OpenProject)
            code, out = self.run_module(
                "apply_openproject_relations", "--root-dir", ROOT,
                env=self.relation_env(tmp, bindings, base),
            )
        self.assertEqual(code, 7, out)
        self.assertEqual(len(posts), 1)
        self.assertEqual(posts[0]["type"], "blocks")
        self.assertEqual(out["counts"]["created_relation"], 1)
        self.assertEqual(out["counts"]["skipped_relation"], 1)
        skipped = next(item for item in out["actions"] if item["action"] == "skip_relation")
        self.assertEqual(skipped["existing_openproject_relation_id"], "10")
        self.assertEqual(skipped["existing_relation_type"], "blocks")
        self.assertEqual(out["warning_codes"], ["openproject_pair_already_related"])

    def test_relation_create_restores_successor_chain_roots_first(self):
        state = {
            "created": False,
            "patch_ids": [],
            "payloads": [],
            "dates": {
                "2": ["2026-10-25", "2026-10-25"],
                "3": ["2026-10-26", "2026-10-26"],
            },
            "manual": {"2": True, "3": False},
            "locks": {"2": 1, "3": 1},
            "collection_reads": 0,
        }

        class OpenProject(http.server.BaseHTTPRequestHandler):
            def reply(self, body, status=200):
                data = json.dumps(body).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/hal+json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):
                if self.path == "/api/v3/days/week":
                    self.reply(working_week())
                    return
                if self.path.startswith("/api/v3/relations?"):
                    self.reply({"total": 1, "pageSize": 500, "offset": 1, "_embedded": {"elements": [{
                        "id": 90, "type": "follows", "_links": {
                            "from": {"href": "/api/v3/work_packages/3"},
                            "to": {"href": "/api/v3/work_packages/2"},
                        },
                    }]}})
                    return
                if self.path.startswith("/api/v3/projects/test-project/work_packages?"):
                    state["collection_reads"] += 1
                    elements = [{
                        "id": int(wp_id), "lockVersion": state["locks"][wp_id],
                        "startDate": state["dates"][wp_id][0],
                        "dueDate": state["dates"][wp_id][1],
                        "scheduleManually": state["manual"][wp_id],
                    } for wp_id in ("2", "3")]
                    self.reply({
                        "total": len(elements), "pageSize": 500, "offset": 1,
                        "_embedded": {"elements": elements},
                    })
                    return
                wp_id = self.path.rsplit("/", 1)[-1]
                self.reply({
                    "id": int(wp_id), "lockVersion": state["locks"][wp_id],
                    "startDate": state["dates"][wp_id][0], "dueDate": state["dates"][wp_id][1],
                    "scheduleManually": state["manual"][wp_id],
                })

            def do_POST(self):
                self.rfile.read(int(self.headers.get("Content-Length") or 0))
                state["created"] = True
                state["dates"]["2"] = ["2026-11-03", "2026-11-03"]
                state["dates"]["3"] = ["2026-11-04", "2026-11-04"]
                state["manual"]["2"] = False
                self.reply({"id": 91, "type": "follows", "_links": {
                    "from": {"href": "/api/v3/work_packages/2"},
                    "to": {"href": "/api/v3/work_packages/1"},
                }}, 201)

            def do_PATCH(self):
                wp_id = self.path.rsplit("/", 1)[-1]
                payload = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)))
                state["patch_ids"].append(wp_id)
                state["payloads"].append(payload)
                state["dates"][wp_id] = [payload.get("startDate", ""), payload.get("dueDate", "")]
                state["manual"][wp_id] = payload["scheduleManually"]
                state["locks"][wp_id] += 1
                if wp_id == "2":
                    state["locks"]["3"] += 1
                self.reply({
                    "id": int(wp_id), "lockVersion": state["locks"][wp_id],
                    "startDate": state["dates"][wp_id][0], "dueDate": state["dates"][wp_id][1],
                    "scheduleManually": state["manual"][wp_id],
                })

            def log_message(self, *_args):
                pass

        with tempfile.TemporaryDirectory() as tmp:
            tasks = [{"id": f"task.{name}", "title": name.upper()} for name in ("a", "b", "c")]
            deps = [{"id": "dep.ab", "type": "finish_to_start", "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.b"}}]
            bindings = self.write_project(tmp, tasks, deps)
            base = self.start_server(OpenProject)
            code, out = self.run_module(
                "apply_openproject_relations", "--root-dir", ROOT,
                env=self.relation_env(tmp, bindings, base),
            )

        self.assertEqual(code, 0, out)
        self.assertEqual(out["warning_codes"], [])
        self.assertEqual(state["patch_ids"], ["2", "3"])
        self.assertEqual(
            [item["work_package_id"] for item in out["restored_work_packages"]],
            ["2", "3"],
        )
        self.assertIs(state["payloads"][0]["ignoreNonWorkingDays"], True)
        self.assertEqual(state["payloads"][1]["lockVersion"], 2)
        self.assertEqual(state["collection_reads"], 3)
        self.assertNotIn("rescheduled_work_packages", out)

    def test_project_snapshot_falls_back_for_an_id_missing_from_collection(self):
        class Client:
            def __init__(self):
                self.collection_reads = 0
                self.individual_reads = []

            def paginate(self, path, page_size, params):
                self.collection_reads += 1
                return [{
                    "id": 2, "lockVersion": 1, "startDate": "2026-11-10",
                    "dueDate": "2026-11-10", "scheduleManually": True,
                }]

            def request_json(self, method, path, expected):
                work_package_id = path.rsplit("/", 1)[-1]
                self.individual_reads.append(work_package_id)
                return 200, {
                    "id": int(work_package_id), "lockVersion": 2,
                    "startDate": "2026-11-11", "dueDate": "2026-11-11",
                    "scheduleManually": False,
                }

        client = Client()
        snapshots, unread = openproject_rescheduling.project_work_package_dates(
            client, "test-project", {"2", "3"}
        )

        self.assertEqual(client.collection_reads, 1)
        self.assertEqual(client.individual_reads, ["3"])
        self.assertEqual(set(snapshots), {"2", "3"})
        self.assertEqual(unread, [])

    def test_relation_create_post_read_failure_needs_attention_not_partial(self):
        state = {"created": False}

        class OpenProject(http.server.BaseHTTPRequestHandler):
            def reply(self, body, status=200):
                data = json.dumps(body).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/hal+json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):
                if self.path.startswith("/api/v3/relations?"):
                    self.reply({"total": 0, "pageSize": 500, "offset": 1, "_embedded": {"elements": []}})
                elif state["created"]:
                    self.reply({"message": "stand-in read failure"}, 500)
                else:
                    self.reply({"id": 2, "lockVersion": 1, "startDate": "2026-10-20", "dueDate": "2026-10-20"})

            def do_POST(self):
                self.rfile.read(int(self.headers.get("Content-Length") or 0))
                state["created"] = True
                self.reply({"id": 91, "type": "follows", "_links": {}}, 201)

            def log_message(self, *_args):
                pass

        with tempfile.TemporaryDirectory() as tmp:
            tasks = [{"id": "task.a", "title": "A"}, {"id": "task.b", "title": "B"}]
            deps = [{"id": "dep.ab", "type": "finish_to_start", "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.b"}}]
            bindings = self.write_project(tmp, tasks, deps)
            base = self.start_server(OpenProject)
            code, out = self.run_module(
                "apply_openproject_relations", "--root-dir", ROOT,
                env=self.relation_env(tmp, bindings, base),
            )

        self.assertEqual(code, 11, out)
        self.assertFalse(out["ok"])
        self.assertEqual(out["warning_codes"], ["rescheduling_unknown"])
        self.assertEqual(out["warnings"][0]["work_package_ids"], ["2"])
        self.assertEqual(out["counts"]["created_relation"], 1)

    def test_relation_create_without_date_move_has_no_new_warning_or_list(self):
        class OpenProject(http.server.BaseHTTPRequestHandler):
            def reply(self, body, status=200):
                data = json.dumps(body).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/hal+json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):
                if self.path.startswith("/api/v3/relations?"):
                    self.reply({"total": 0, "pageSize": 500, "offset": 1, "_embedded": {"elements": []}})
                else:
                    self.reply({"id": 2, "lockVersion": 1, "startDate": "2026-10-20", "dueDate": "2026-10-20"})

            def do_POST(self):
                self.rfile.read(int(self.headers.get("Content-Length") or 0))
                self.reply({"id": 91, "type": "follows", "_links": {}}, 201)

            def log_message(self, *_args):
                pass

        with tempfile.TemporaryDirectory() as tmp:
            tasks = [{"id": "task.a", "title": "A"}, {"id": "task.b", "title": "B"}]
            deps = [{"id": "dep.ab", "type": "finish_to_start", "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.b"}}]
            bindings = self.write_project(tmp, tasks, deps)
            base = self.start_server(OpenProject)
            code, out = self.run_module(
                "apply_openproject_relations", "--root-dir", ROOT,
                env=self.relation_env(tmp, bindings, base),
            )

        self.assertEqual(code, 0, out)
        self.assertEqual(out["warning_codes"], [])
        self.assertNotIn("rescheduled_work_packages", out)

    def test_relation_dry_run_plans_pending_and_automatic_reachable_restores(self):
        class OpenProject(http.server.BaseHTTPRequestHandler):
            def reply(self, body):
                data = json.dumps(body).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/hal+json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):
                if self.path.startswith("/api/v3/relations?"):
                    self.reply({"total": 1, "pageSize": 500, "offset": 1, "_embedded": {"elements": [{
                        "id": 90, "type": "follows", "_links": {
                            "from": {"href": "/api/v3/work_packages/3"},
                            "to": {"href": "/api/v3/work_packages/2"},
                        },
                    }]}})
                    return
                if self.path.startswith("/api/v3/projects/test-project/work_packages?"):
                    elements = [{
                        "id": int(wp_id), "lockVersion": 1,
                        "startDate": "2026-11-10", "dueDate": "2026-11-10",
                        "scheduleManually": wp_id == "2",
                    } for wp_id in ("2", "3")]
                    self.reply({"total": 2, "pageSize": 500, "offset": 1, "_embedded": {"elements": elements}})
                    return
                wp_id = self.path.rsplit("/", 1)[-1]
                self.reply({
                    "id": int(wp_id), "lockVersion": 1,
                    "startDate": "2026-11-10", "dueDate": "2026-11-10",
                    "scheduleManually": wp_id == "2",
                })

            def log_message(self, *_args):
                pass

        with tempfile.TemporaryDirectory() as tmp:
            tasks = [{"id": f"task.{name}", "title": name.upper()} for name in ("a", "b", "c")]
            deps = [{"id": "dep.ab", "type": "finish_to_start", "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.b"}}]
            bindings = self.write_project(tmp, tasks, deps)
            env = self.relation_env(tmp, bindings, self.start_server(OpenProject))
            env["REPLAN_APPLY"] = ""
            code, out = self.run_module(
                "apply_openproject_relations", "--root-dir", ROOT, env=env,
            )

        self.assertEqual(code, 0, out)
        self.assertEqual(out["mode"], "dry_run")
        self.assertEqual(out["warning_codes"], [])
        self.assertEqual(
            [item["work_package_id"] for item in out["restored_work_packages"]],
            ["2", "3"],
        )
        self.assertTrue(all(item["action"] == "restore_manual_schedule" for item in out["restored_work_packages"]))

    def test_relation_apply_makes_an_already_automatic_successor_manual(self):
        state = {"created": False, "payload": None}

        class OpenProject(http.server.BaseHTTPRequestHandler):
            def reply(self, body, status=200):
                data = json.dumps(body).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/hal+json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):
                if self.path == "/api/v3/days/week":
                    self.reply(working_week())
                elif self.path.startswith("/api/v3/relations?"):
                    self.reply({"total": 0, "pageSize": 500, "offset": 1, "_embedded": {"elements": []}})
                else:
                    self.reply({"id": 2, "lockVersion": 4, "startDate": "2026-11-10", "dueDate": "2026-11-10", "scheduleManually": state["payload"] is not None})

            def do_POST(self):
                self.rfile.read(int(self.headers.get("Content-Length") or 0))
                state["created"] = True
                self.reply({"id": 91, "type": "follows", "_links": {}}, 201)

            def do_PATCH(self):
                state["payload"] = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)))
                self.reply({"id": 2, "lockVersion": 5, "startDate": "2026-11-10", "dueDate": "2026-11-10", "scheduleManually": True})

            def log_message(self, *_args):
                pass

        with tempfile.TemporaryDirectory() as tmp:
            tasks = [{"id": "task.a", "title": "A"}, {"id": "task.b", "title": "B"}]
            deps = [{"id": "dep.ab", "type": "finish_to_start", "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.b"}}]
            bindings = self.write_project(tmp, tasks, deps)
            code, out = self.run_module(
                "apply_openproject_relations", "--root-dir", ROOT,
                env=self.relation_env(tmp, bindings, self.start_server(OpenProject)),
            )

        self.assertEqual(code, 0, out)
        self.assertIs(state["payload"]["scheduleManually"], True)
        self.assertEqual(state["payload"]["startDate"], "2026-11-10")
        self.assertEqual(len(out["restored_work_packages"]), 1)

    def test_relation_rerun_repairs_an_existing_automatic_successor(self):
        state = {"manual": False, "patches": 0}

        class OpenProject(http.server.BaseHTTPRequestHandler):
            def reply(self, body):
                data = json.dumps(body).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/hal+json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):
                if self.path == "/api/v3/days/week":
                    self.reply(working_week())
                elif self.path.startswith("/api/v3/relations?"):
                    self.reply({"total": 1, "pageSize": 500, "offset": 1, "_embedded": {"elements": [{
                        "id": 91, "type": "follows", "_links": {
                            "from": {"href": "/api/v3/work_packages/2"},
                            "to": {"href": "/api/v3/work_packages/1"},
                        },
                    }]}})
                else:
                    self.reply({"id": 2, "lockVersion": 4, "startDate": "2026-11-03", "dueDate": "2026-11-03", "scheduleManually": state["manual"]})

            def do_PATCH(self):
                payload = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)))
                state["patches"] += 1
                state["manual"] = True
                self.reply({"id": 2, "lockVersion": 5, "startDate": payload["startDate"], "dueDate": payload["dueDate"], "scheduleManually": True})

            def log_message(self, *_args):
                pass

        dep_binding = {
            "replan_dependency_id": "dep.ab",
            "source_ref": {"source": "openproject", "object_type": "relation", "object_id": "91"},
            "relation_type": "follows", "from_work_package_id": "2", "to_work_package_id": "1",
        }
        with tempfile.TemporaryDirectory() as tmp:
            tasks = [{"id": "task.a", "title": "A"}, {"id": "task.b", "title": "B"}]
            deps = [{"id": "dep.ab", "type": "finish_to_start", "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.b"}}]
            bindings = self.write_project(tmp, tasks, deps, [dep_binding])
            code, out = self.run_module(
                "apply_openproject_relations", "--root-dir", ROOT,
                env=self.relation_env(tmp, bindings, self.start_server(OpenProject)),
            )

        self.assertEqual(code, 0, out)
        self.assertEqual(state["patches"], 1)
        self.assertEqual(out["counts"]["created_relation"], 0)
        self.assertEqual(out["restored_work_packages"][0]["work_package_id"], "2")

    def test_relation_restore_can_be_disabled(self):
        state = {"created": False, "patches": 0}

        class OpenProject(http.server.BaseHTTPRequestHandler):
            def reply(self, body, status=200):
                data = json.dumps(body).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/hal+json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):
                if self.path.startswith("/api/v3/relations?"):
                    self.reply({"total": 0, "pageSize": 500, "offset": 1, "_embedded": {"elements": []}})
                else:
                    date = "2026-11-03" if state["created"] else "2026-11-10"
                    self.reply({"id": 2, "lockVersion": 2, "startDate": date, "dueDate": date, "scheduleManually": False})

            def do_POST(self):
                self.rfile.read(int(self.headers.get("Content-Length") or 0))
                state["created"] = True
                self.reply({"id": 91, "type": "follows", "_links": {}}, 201)

            def do_PATCH(self):
                state["patches"] += 1

            def log_message(self, *_args):
                pass

        with tempfile.TemporaryDirectory() as tmp:
            tasks = [{"id": "task.a", "title": "A"}, {"id": "task.b", "title": "B"}]
            deps = [{"id": "dep.ab", "type": "finish_to_start", "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.b"}}]
            bindings = self.write_project(tmp, tasks, deps)
            env = self.relation_env(tmp, bindings, self.start_server(OpenProject))
            env["REPLAN_OPENPROJECT_KEEP_AUTOMATIC_SCHEDULING"] = "1"
            code, out = self.run_module(
                "apply_openproject_relations", "--root-dir", ROOT, env=env,
            )

        self.assertEqual(code, 0, out)
        self.assertEqual(state["patches"], 0)
        self.assertEqual(out["restored_work_packages"], [])
        self.assertEqual(out["warning_codes"], ["openproject_rescheduled"])

    def test_relation_restore_failure_reports_applied_restore_steps(self):
        state = {"created": False, "patch_ids": []}

        class OpenProject(http.server.BaseHTTPRequestHandler):
            def reply(self, body, status=200):
                data = json.dumps(body).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/hal+json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):
                if self.path == "/api/v3/days/week":
                    self.reply(working_week())
                elif self.path.startswith("/api/v3/relations?"):
                    self.reply({"total": 1, "pageSize": 500, "offset": 1, "_embedded": {"elements": [{
                        "id": 90, "type": "follows", "_links": {"from": {"href": "/api/v3/work_packages/3"}, "to": {"href": "/api/v3/work_packages/2"}},
                    }]}})
                elif self.path.startswith("/api/v3/projects/test-project/work_packages?"):
                    moved = state["created"]
                    elements = [{
                        "id": int(wp_id), "lockVersion": 2,
                        "startDate": "2026-11-03" if moved else "2026-11-10",
                        "dueDate": "2026-11-03" if moved else "2026-11-10",
                        "scheduleManually": not moved,
                    } for wp_id in ("2", "3")]
                    self.reply({"total": 2, "pageSize": 500, "offset": 1, "_embedded": {"elements": elements}})
                else:
                    wp_id = self.path.rsplit("/", 1)[-1]
                    moved = state["created"]
                    self.reply({"id": int(wp_id), "lockVersion": 2, "startDate": "2026-11-03" if moved else "2026-11-10", "dueDate": "2026-11-03" if moved else "2026-11-10", "scheduleManually": not moved})

            def do_POST(self):
                self.rfile.read(int(self.headers.get("Content-Length") or 0))
                state["created"] = True
                self.reply({"id": 91, "type": "follows", "_links": {}}, 201)

            def do_PATCH(self):
                wp_id = self.path.rsplit("/", 1)[-1]
                payload = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)))
                state["patch_ids"].append(wp_id)
                if wp_id == "3":
                    self.reply({"message": "stand-in restore failure"}, 500)
                else:
                    self.reply({"id": 2, "lockVersion": 3, "startDate": payload["startDate"], "dueDate": payload["dueDate"], "scheduleManually": True})

            def log_message(self, *_args):
                pass

        with tempfile.TemporaryDirectory() as tmp:
            tasks = [{"id": f"task.{name}", "title": name.upper()} for name in ("a", "b", "c")]
            deps = [{"id": "dep.ab", "type": "finish_to_start", "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.b"}}]
            bindings = self.write_project(tmp, tasks, deps)
            code, out = self.run_module(
                "apply_openproject_relations", "--root-dir", ROOT,
                env=self.relation_env(tmp, bindings, self.start_server(OpenProject)),
            )

        self.assertEqual(code, 7, out)
        self.assertEqual(state["patch_ids"], ["2", "3"])
        self.assertEqual(out["failed_step"]["action"], "restore_manual_schedule")
        self.assertEqual(out["failed_step"]["work_package_id"], "3")
        self.assertTrue(any(
            item.get("action") == "restore_manual_schedule" and item.get("work_package_id") == "2"
            for item in out["applied_so_far"]
        ))

    def date_push(
        self, tmp, tasks, live, handler, dependencies=None, dependency_bindings=None,
        dep_candidates=None, fixture=False, *, apply=True, task_bindings=None,
        import_warnings=(), host_header="", forwarded_proto="",
    ):
        dependencies = dependencies or []
        bindings = self.write_project(tmp, tasks, dependencies, dependency_bindings)
        if task_bindings is not None:
            document = openproject_bindings.load(bindings)
            openproject_bindings.root(document)["tasks"] = task_bindings
            openproject_bindings.write(bindings, document)
        import_path = os.path.join(tmp, "import.json")
        with open(import_path, "w") as fh:
            json.dump({"ok": True, "warnings": list(import_warnings), "result": {
                "task_candidates": live,
                "dependency_candidates": dep_candidates or [],
            }}, fh)
        base = self.start_server(handler)
        return self.run_module(
            "push_openproject_date_drift", "--import-json", import_path,
            "--tmp-dir", tmp, "--root-dir", ROOT,
            env={
                "REPLAN_PROJECT": tmp,
                "REPLAN_OPENPROJECT_BINDINGS_PATH": bindings,
                "REPLAN_OPENPROJECT_BASE_URL": base,
                "REPLAN_OPENPROJECT_PROJECT_ID": "test-project",
                "REPLAN_OPENPROJECT_HOST_HEADER": host_header,
                "REPLAN_OPENPROJECT_FORWARDED_PROTO": forwarded_proto,
                "REPLAN_OPENPROJECT_IMPORT_JSON": import_path if fixture else "",
                "REPLAN_APPLY": "1" if apply else "",
            },
        )

    def test_aligned_date_push_apply_is_a_no_op_success(self):
        requests = []

        class OpenProject(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                requests.append(("GET", self.path))
                self.send_error(500)

            def do_PATCH(self):
                requests.append(("PATCH", self.path))
                self.send_error(500)

            def log_message(self, *_args):
                pass

        task = {
            "id": "task.a", "title": "A", "tracking_status": "in_progress",
            "planned_start": "2026-10-21", "planned_finish": "2026-10-22",
        }
        live = [{
            "source_id": "1", "title": "A", "source_status": "In progress",
            "mapped_status": "in_progress", "start_date": "2026-10-21",
            "due_date": "2026-10-22",
        }]
        with tempfile.TemporaryDirectory() as tmp:
            code, out = self.date_push(tmp, [task], live, OpenProject)

        self.assertEqual(code, 0, out)
        self.assertTrue(out["ok"], out)
        self.assertTrue(out["no_op"], out)
        self.assertEqual(out["date_push_status"], "aligned")
        self.assertEqual(out["counts"]["planned_actions"], 0)
        self.assertEqual(out["counts"]["applied_actions"], 0)
        self.assertEqual(out["apply_blocked_reason"], "")
        self.assertEqual(out["blocked_action_groups"], {
            category: {"count": 0, "indices": []}
            for category in ("informational_relates", "dependency", "work_package_identity", "other")
        })
        self.assertFalse(any("REPLAN_APPLY=1" in step for step in out["operator_next_steps"]))
        self.assertEqual(requests, [])

    def test_aligned_date_push_apply_still_refuses_import_fixture(self):
        class OpenProject(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_error(500)

            def do_PATCH(self):
                self.send_error(500)

            def log_message(self, *_args):
                pass

        task = {
            "id": "task.a", "title": "A", "tracking_status": "in_progress",
            "planned_start": "2026-10-21", "planned_finish": "2026-10-22",
        }
        live = [{
            "source_id": "1", "title": "A", "source_status": "In progress",
            "mapped_status": "in_progress", "start_date": "2026-10-21",
            "due_date": "2026-10-22",
        }]
        with tempfile.TemporaryDirectory() as tmp:
            code, out = self.date_push(tmp, [task], live, OpenProject, fixture=True)

        self.assertEqual(code, 11, out)
        self.assertFalse(out["ok"], out)
        self.assertFalse(out["no_op"], out)
        self.assertEqual(
            out["apply_blocked_reason"],
            "apply_not_allowed_with_import_json_fixture",
        )

    def test_review_only_date_push_apply_is_still_refused(self):
        class OpenProject(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_error(500)

            def do_PATCH(self):
                self.send_error(500)

            def log_message(self, *_args):
                pass

        task = {
            "id": "task.a", "title": "A", "tracking_status": "accepted",
            "planned_start": "2026-10-21", "planned_finish": "2026-10-22",
        }
        live = [{
            "source_id": "1", "title": "A", "source_status": "Closed",
            "mapped_status": "accepted", "start_date": "2026-10-20",
            "due_date": "2026-10-20",
        }]
        with tempfile.TemporaryDirectory() as tmp:
            code, out = self.date_push(tmp, [task], live, OpenProject)

        self.assertEqual(code, 11, out)
        self.assertFalse(out["ok"], out)
        self.assertFalse(out["no_op"], out)
        self.assertEqual(out["counts"]["planned_actions"], 0)
        self.assertEqual(out["counts"]["review_actions"], 1)
        self.assertEqual(out["counts"]["applied_actions"], 0)
        self.assertEqual(out["apply_blocked_reason"], "review_actions_present")

    def test_blocked_date_push_apply_is_still_refused(self):
        class OpenProject(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_error(500)

            def do_PATCH(self):
                self.send_error(500)

            def log_message(self, *_args):
                pass

        task = {
            "id": "task.a", "title": "A", "tracking_status": "in_progress",
            "planned_start": "2026-10-21", "planned_finish": "2026-10-22",
        }
        live = [
            {
                "source_id": "1", "title": "A", "source_status": "In progress",
                "mapped_status": "in_progress", "start_date": "2026-10-21",
                "due_date": "2026-10-22",
            },
            {
                "source_id": "2", "title": "Extra", "source_status": "New",
                "mapped_status": "not_started", "start_date": "",
                "due_date": "",
            },
        ]
        with tempfile.TemporaryDirectory() as tmp:
            code, out = self.date_push(tmp, [task], live, OpenProject)

        self.assertEqual(code, 11, out)
        self.assertFalse(out["ok"], out)
        self.assertFalse(out["no_op"], out)
        self.assertEqual(out["counts"]["planned_actions"], 0)
        self.assertEqual(out["counts"]["blocked_actions"], 1)
        self.assertEqual(out["counts"]["applied_actions"], 0)
        self.assertEqual(out["apply_blocked_reason"], "blocked_actions_present")

    def test_date_push_informational_relates_policy(self):
        patches = []
        reads_after_patch = []
        tasks = [
            {"id": "task.a", "title": "A", "planned_start": "2026-10-21", "planned_finish": "2026-10-22"},
            {"id": "task.b", "title": "B"},
            {"id": "task.c", "title": "C"},
        ]
        live = [
            {"source_id": "1", "title": "A", "start_date": "2026-10-20", "due_date": "2026-10-20",
             "matched_task_id": "task.a", "match_reason": "title"},
            {"source_id": "2", "title": "B", "matched_task_id": "task.b", "match_reason": "title"},
            {"source_id": "3", "title": "C", "matched_task_id": "task.c", "match_reason": "title"},
        ]
        tasks[1]["source_refs"] = [{
            "source": "openproject", "object_type": "work_package", "object_id": "2002",
        }]
        relates = {
            "source_id": "91", "dependency_type": "relates", "relation_type": "relates",
            "predecessor_task_id": "task.b", "successor_task_id": "task.a",
            "predecessor_source_id": "2", "successor_source_id": "1",
            "from_work_package_id": "2", "to_work_package_id": "1",
        }
        another = {
            **relates, "source_id": "92", "predecessor_task_id": "task.c",
            "predecessor_source_id": "3", "from_work_package_id": "3",
        }

        def raw(relation_id, from_id, to_id, relation_type="relates"):
            return {"id": relation_id, "type": relation_type, "_links": {
                "from": {"href": f"/api/v3/work_packages/{from_id}"},
                "to": {"href": f"/api/v3/work_packages/{to_id}"},
            }}

        raw_rows = [raw(91, 2, 1), raw(92, 3, 1), raw(93, 4, 5, "includes")]
        raw_rows[1]["_links"]["from"]["href"] = "https://op.example.test/api/v3/work_packages/3"
        invalid_json = False
        initial = {"id": 1, "lockVersion": 2, "_links": {"project": {"href": "/api/v3/projects/9"}}, "startDate": "2026-10-20", "dueDate": "2026-10-20"}
        work_package = initial.copy()

        class OpenProject(http.server.BaseHTTPRequestHandler):
            def reply(self, body):
                self.send_response(200)
                self.end_headers()
                self.wfile.write(json.dumps(body).encode())

            def do_GET(self):
                if self.path == "/api/v3/projects/test-project":
                    return self.reply({"id": 9, "identifier": "test-project"})
                if self.path == "/api/v3/days/week":
                    self.reply(working_week())
                elif self.path.startswith("/api/v3/relations?"):
                    if invalid_json:
                        self.send_response(200)
                        self.end_headers()
                        self.wfile.write(b"{")
                    else:
                        self.reply({"total": len(raw_rows), "_embedded": {"elements": raw_rows}})
                elif self.path == "/api/v3/work_packages/1":
                    if patches:
                        reads_after_patch.append(work_package.copy())
                    self.reply(work_package)
                else:
                    self.send_error(404)

            def do_PATCH(self):
                payload = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)))
                patches.append((self.path, payload))
                work_package.update(payload, lockVersion=3)
                self.reply(work_package)

            def log_message(self, *_args):
                pass

        for apply in (False, True):
            with self.subTest(apply=apply), tempfile.TemporaryDirectory() as tmp:
                code, out = self.date_push(
                    tmp, tasks, live, OpenProject, dep_candidates=[relates, another], apply=apply,
                    host_header="op.example.test", forwarded_proto="https",
                )
                self.assertEqual(code, 0, out)
                self.assertEqual(out["blocked_actions"], [])
                self.assertEqual(out["date_push_status"], "applied" if apply else "planned")
                warnings = [item for item in out["warnings"] if item["code"] == "extra_informational_relates"]
                self.assertEqual([
                    (item["relation_id"], item["predecessor_task_id"], item["successor_task_id"],
                     item["from_work_package_id"], item["to_work_package_id"])
                    for item in warnings
                ], [("91", "task.b", "task.a", "2", "1"), ("92", "task.c", "task.a", "3", "1")])
                self.assertEqual(len(patches), int(apply))

        self.assertEqual(patches, [("/api/v3/work_packages/1", {
            "startDate": "2026-10-21", "dueDate": "2026-10-22",
            "scheduleManually": True, "lockVersion": 2,
        })])
        self.assertEqual([(wp["startDate"], wp["dueDate"]) for wp in reads_after_patch],
                         [("2026-10-21", "2026-10-22")])

        patches.clear()
        work_package.update(initial)
        raw_rows[:] = [raw(91, 2, 1)]
        task_bindings = [
            {"replan_task_id": task["id"], "source_ref": {
                "source": "openproject", "object_type": "work_package", "object_id": str(index),
            }}
            for index, task in enumerate(tasks, 1)
        ]
        cases = (
            ("mixed", live, [relates, {**another, "dependency_type": "blocks", "relation_type": "blocks"}], {}),
            ("title drift", [*live[:2], {**live[2], "title": "Renamed"}], [relates], {}),
            ("missing dependency binding", live, [relates], {"dependencies": [{
                "id": "dep.ac", "type": "finish_to_start",
                "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.c"},
            }]}),
            ("duplicate live work package", [*live, live[1]], [relates], {}),
            ("duplicate task binding", live, [relates], {"task_bindings": [*task_bindings, task_bindings[1]]}),
            ("unbound endpoint", live, [relates], {"task_bindings": [task_bindings[0], task_bindings[2]]}),
            ("binding endpoint mismatch", live, [relates], {"task_bindings": [
                task_bindings[0], {**task_bindings[1], "replan_task_id": "task.c"},
                {**task_bindings[2], "replan_task_id": "task.b"},
            ]}),
            ("duplicate relation ID", live, [relates, {**another, "source_id": "91"}], {}),
            ("reverse tuple collision", live, [relates, {
                **relates, "source_id": "92", "predecessor_task_id": "task.a", "successor_task_id": "task.b",
                "predecessor_source_id": "1", "successor_source_id": "2",
                "from_work_package_id": "1", "to_work_package_id": "2",
            }], {}),
            ("missing raw type", live, [{key: value for key, value in relates.items() if key != "relation_type"}], {}),
            ("conflicting raw type", live, [{**relates, "relation_type": "blocks"}], {}),
            ("malformed endpoint", live, [{**relates, "from_work_package_id": ["2"]}], {}),
            ("conflicting source endpoint", live, [{**relates, "predecessor_source_id": "3"}], {}),
            ("unknown task", live, [{**relates, "predecessor_task_id": "task.unknown"}], {}),
            ("swapped task endpoints", live, [{**relates, "predecessor_task_id": "task.c"}], {}),
            ("matched task conflict", [live[0], {**live[1], "matched_task_id": "task.c"}, live[2]], [relates], {}),
            ("relation already bound", live, [relates], {"dependency_bindings": [{
                "replan_dependency_id": "dep.other",
                "source_ref": {"source": "openproject", "object_type": "relation", "object_id": "91"},
            }]}),
        )
        for name, candidates, relations, options in cases:
            with self.subTest(case=name), tempfile.TemporaryDirectory() as tmp:
                code, out = self.date_push(tmp, tasks, candidates, OpenProject, dep_candidates=relations, **options)
                self.assertEqual(code, 11, out)
                self.assertEqual(out["apply_blocked_reason"], "blocked_actions_present")
                self.assertEqual(out["counts"]["applied_actions"], 0)
                self.assertNotIn("extra_informational_relates", out["warning_codes"])
                self.assertEqual(patches, [])
                if name == "duplicate task binding":
                    self.assertIn({"kind": "duplicate_task_binding", "task_id": "task.b"}, out["blocked_actions"])
                if name == "mixed":
                    groups = out["blocked_action_groups"]
                    self.assertEqual(groups["informational_relates"]["indices"], [0])
                    self.assertEqual(groups["dependency"]["indices"], [1])
                    self.assertEqual(out["blocked_actions"][0]["relation_id"], "91")

        with tempfile.TemporaryDirectory() as tmp:
            code, out = self.date_push(tmp, tasks, live, OpenProject, dep_candidates=[relates], fixture=True)
            self.assertEqual(code, 11, out)
            self.assertEqual(out["apply_blocked_reason"], "apply_not_allowed_with_import_json_fixture")
            self.assertEqual(patches, [])

        with tempfile.TemporaryDirectory() as tmp:
            work_package["startDate"] = "2026-10-19"
            code, out = self.date_push(tmp, tasks, live, OpenProject, dep_candidates=[relates])
            self.assertEqual(code, 11, out)
            self.assertEqual(out["apply_blocked_reason"], "stale_live_dates")
            self.assertEqual(out["error_codes"], ["openproject_write_guard_failed"])
            self.assertIn("extra_informational_relates", out["warning_codes"])
            self.assertEqual(patches, [])
            work_package.update(initial)

        with tempfile.TemporaryDirectory() as tmp:
            completed = [{**live[0], "mapped_status": "accepted"}, *live[1:]]
            code, out = self.date_push(tmp, tasks, completed, OpenProject, dep_candidates=[relates])
            self.assertEqual(code, 11, out)
            self.assertEqual(out["apply_blocked_reason"], "review_actions_present")
            self.assertIn("extra_informational_relates", out["warning_codes"])
            self.assertEqual(patches, [])

        for rows in ([raw(91, 2, 1), raw(93, 1, 2)], [raw(91, 2, 1), raw(91, 3, 1)],
                     [raw(91, 2, 1, "blocks")], [raw(91, "bad", 1)]):
            with self.subTest(raw_rows=rows), tempfile.TemporaryDirectory() as tmp:
                raw_rows[:] = rows
                code, out = self.date_push(tmp, tasks, live, OpenProject, dep_candidates=[relates])
                self.assertEqual(code, 11, out)
                self.assertEqual(out["blocked_actions"][0]["relation_verification"],
                                 "missing_conflicting_or_duplicate_live_relation")
                self.assertEqual(patches, [])

        for label, relation_type, import_warnings in (
            ("unsupported skipped on import", "includes", [{
                "code": "openproject_relation_type_unsupported",
                "target": {"kind": "openproject_relation", "id": "93"},
            }]),
            ("unsupported disappeared after import", None, [{
                "code": "openproject_relation_type_unsupported",
                "target": {"kind": "openproject_relation", "id": "93"},
            }]),
            ("new dependency on reread", "blocks", []),
            ("new unsupported relation on reread", "includes", []),
        ):
            with self.subTest(label=label), tempfile.TemporaryDirectory() as tmp:
                raw_rows[:] = [raw(91, 2, 1)]
                if relation_type is not None:
                    raw_rows.append(raw(93, 3, 1, relation_type))
                code, out = self.date_push(
                    tmp, tasks, live, OpenProject, dep_candidates=[relates], import_warnings=import_warnings,
                )
                self.assertEqual(code, 11, out)
                self.assertNotIn("extra_informational_relates", out["warning_codes"])
                self.assertEqual(patches, [])

        for href in (
            "/prefix/api/v3/work_packages/2", "/api/v3/work_packages/2?",
            "https://wrong.example/api/v3/work_packages/2",
            "https://user@op.example.test/api/v3/work_packages/2",
            "http://[malformed/api/v3/work_packages/2",
        ):
            with self.subTest(href=href), tempfile.TemporaryDirectory() as tmp:
                raw_rows[:] = [raw(91, 2, 1)]
                raw_rows[0]["_links"]["from"]["href"] = href
                code, out = self.date_push(
                    tmp, tasks, live, OpenProject, dep_candidates=[relates],
                    host_header="op.example.test", forwarded_proto="https",
                )
                self.assertEqual(code, 11, out)
                self.assertEqual(patches, [])

        cancelled = {
            "id": "dep.ca", "type": "blocks", "status": "cancelled",
            "predecessor_ref": {"id": "task.c"}, "successor_ref": {"id": "task.a"},
        }
        imported_block = {**another, "dependency_type": "blocks", "relation_type": "blocks"}
        for live_blocks, expected in (
            ([raw(92, 3, 1, "blocks")], 0),
            ([raw(92, 1, 3, "blocked")], 11),
            ([], 11),
        ):
            with self.subTest(live_blocks=live_blocks), tempfile.TemporaryDirectory() as tmp:
                raw_rows[:] = [raw(91, 2, 1), *live_blocks]
                code, out = self.date_push(
                    tmp, tasks, live, OpenProject, dependencies=[cancelled],
                    dep_candidates=[relates, imported_block], apply=bool(expected),
                )
                self.assertEqual(code, expected, out)
                self.assertIn("cancelled_dependency_still_live", out["warning_codes"])
                self.assertEqual(patches, [])

        invalid_json = True
        with tempfile.TemporaryDirectory() as tmp:
            code, out = self.date_push(tmp, tasks, live, OpenProject, dep_candidates=[relates])
            self.assertEqual(code, 11, out)
            self.assertEqual(patches, [])

    def test_date_push_reports_sunday_changed_in_patch_response(self):
        self.check_sunday_reschedule(in_response=True)

    def test_date_push_reports_sunday_changed_after_confirmed_patch(self):
        self.check_sunday_reschedule(in_response=False)

    def check_sunday_reschedule(self, *, in_response):
        state = {"patched": False, "payload": {}}

        class OpenProject(http.server.BaseHTTPRequestHandler):
            def reply(self, body):
                data = json.dumps(body).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/hal+json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):
                if self.path == "/api/v3/projects/test-project":
                    return self.reply({"id": 9, "identifier": "test-project"})
                if self.path == "/api/v3/days/week":
                    self.reply(working_week())
                    return
                value = "2026-10-26" if state["patched"] else "2026-10-23"
                self.reply({"id": 1, "lockVersion": 4 if state["patched"] else 2,
                            "_links": {"project": {"href": "/api/v3/projects/9"}},
                            "startDate": value, "dueDate": value})

            def do_PATCH(self):
                state["payload"] = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)))
                state["patched"] = True
                saved = {"id": 1, "_links": {"project": {"href": "/api/v3/projects/9"}},
                         **state["payload"], "lockVersion": 3}
                if in_response:
                    saved.update(startDate="2026-10-26", dueDate="2026-10-26")
                self.reply(saved)

            def log_message(self, *_args):
                pass

        with tempfile.TemporaryDirectory() as tmp:
            task = {"id": "task.a", "title": "A", "tracking_status": "in_progress", "planned_start": "2026-10-25", "planned_finish": "2026-10-25"}
            live = [{"source_id": "1", "title": "A", "source_status": "In progress", "mapped_status": "in_progress", "start_date": "2026-10-23", "due_date": "2026-10-23"}]
            code, out = self.date_push(tmp, [task], live, OpenProject)

        self.assertEqual(code, 6 if in_response else 7, out)
        self.assertFalse(out["ok"])
        self.assertIs(state["payload"]["ignoreNonWorkingDays"], True)
        evidence = out["failed_step"] if in_response else out
        self.assertEqual([(d["field"], d["sent"], d["stored"], d["likely_reason"])
                          for d in evidence["stored_date_differences"]], [
            ("startDate", "2026-10-25", "2026-10-26", "non_working_day"),
            ("dueDate", "2026-10-25", "2026-10-26", "non_working_day"),
        ])
        if in_response:
            self.assertEqual(out["error_codes"], ["openproject_unexpected_status"])
            self.assertNotIn("stored_date_differences", out)
            self.assertFalse(out.get("applied_actions"))
            self.assertTrue(out["failed_step"]["may_have_been_applied"])
            self.assertEqual(out["failed_step"]["unconfirmed_fields"], ["startDate", "dueDate"])
            self.assertNotIn("applied_so_far", out)
            return
        self.assertEqual(out["warning_codes"], ["openproject_stored_other_dates"])
        self.assertNotIn("failed_step", out)
        self.assertEqual(out["applied_so_far"][0]["updated_openproject_start_date"], "2026-10-25")
        self.assertTrue(out["applied_actions"][0]["set_ignore_non_working_days"])
        self.assertIn("Sunday", out["applied_actions"][0]["ignore_non_working_days_reason"])
        self.assertNotIn("rescheduled_work_packages", out)

    def test_date_push_reports_a_moved_successor(self):
        state = {"patched": False}

        class OpenProject(http.server.BaseHTTPRequestHandler):
            def reply(self, body):
                data = json.dumps(body).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/hal+json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):
                if self.path == "/api/v3/projects/test-project":
                    return self.reply({"id": 9, "identifier": "test-project"})
                if self.path == "/api/v3/days/week":
                    self.reply(working_week())
                    return
                wp_id = self.path.rsplit("/", 1)[-1]
                if wp_id == "1":
                    dates = ("2026-10-20", "2026-10-20") if not state["patched"] else ("2026-10-21", "2026-10-22")
                else:
                    dates = ("2026-10-23", "2026-10-24") if not state["patched"] else ("2026-10-24", "2026-10-25")
                self.reply({"id": int(wp_id), "lockVersion": 3 if state["patched"] else 2,
                            "_links": {"project": {"href": "/api/v3/projects/9"}}, "startDate": dates[0], "dueDate": dates[1]})

            def do_PATCH(self):
                self.rfile.read(int(self.headers.get("Content-Length") or 0))
                state["patched"] = True
                self.reply({"id": 1, "lockVersion": 3, "_links": {"project": {"href": "/api/v3/projects/9"}}, "startDate": "2026-10-21", "dueDate": "2026-10-22", "scheduleManually": True})

            def log_message(self, *_args):
                pass

        dep = {"id": "dep.ab", "type": "finish_to_start", "predecessor_ref": {"id": "task.a"}, "successor_ref": {"id": "task.b"}}
        dep_binding = {"replan_dependency_id": "dep.ab", "source_ref": {"source": "openproject", "object_type": "relation", "object_id": "9"}, "relation_type": "follows", "from_work_package_id": "2", "to_work_package_id": "1"}
        dep_candidate = {"source_id": "9", "dependency_type": "finish_to_start", "predecessor_task_id": "task.a", "successor_task_id": "task.b"}
        tasks = [
            {"id": "task.a", "title": "A", "tracking_status": "in_progress", "planned_start": "2026-10-21", "planned_finish": "2026-10-22"},
            {"id": "task.b", "title": "B", "tracking_status": "in_progress", "planned_start": "2026-10-23", "planned_finish": "2026-10-24"},
        ]
        live = [
            {"source_id": "1", "title": "A", "source_status": "In progress", "mapped_status": "in_progress", "start_date": "2026-10-20", "due_date": "2026-10-20"},
            {"source_id": "2", "title": "B", "source_status": "In progress", "mapped_status": "in_progress", "start_date": "2026-10-23", "due_date": "2026-10-24"},
        ]
        with tempfile.TemporaryDirectory() as tmp:
            code, out = self.date_push(tmp, tasks, live, OpenProject, [dep], [dep_binding], [dep_candidate])

        self.assertEqual(code, 0, out)
        self.assertEqual(out["warning_codes"], ["openproject_rescheduled"])
        self.assertEqual({item["work_package_id"] for item in out["rescheduled_work_packages"]}, {"2"})
        self.assertEqual(out["rescheduled_work_packages"][0]["caused_by_date_push"]["task_id"], "task.a")

    def test_date_push_exact_storage_has_no_new_output(self):
        state = {"patched": False}

        class OpenProject(http.server.BaseHTTPRequestHandler):
            def reply(self, body):
                data = json.dumps(body).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/hal+json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):
                if self.path == "/api/v3/projects/test-project":
                    return self.reply({"id": 9, "identifier": "test-project"})
                if self.path == "/api/v3/days/week":
                    self.reply(working_week())
                    return
                dates = ("2026-10-21", "2026-10-22") if state["patched"] else ("2026-10-20", "2026-10-20")
                self.reply({"id": 1, "lockVersion": 3 if state["patched"] else 2,
                            "_links": {"project": {"href": "/api/v3/projects/9"}}, "startDate": dates[0], "dueDate": dates[1]})

            def do_PATCH(self):
                self.rfile.read(int(self.headers.get("Content-Length") or 0))
                state["patched"] = True
                self.reply({"id": 1, "lockVersion": 3, "_links": {"project": {"href": "/api/v3/projects/9"}}, "startDate": "2026-10-21", "dueDate": "2026-10-22", "scheduleManually": True})

            def log_message(self, *_args):
                pass

        with tempfile.TemporaryDirectory() as tmp:
            task = {"id": "task.a", "title": "A", "tracking_status": "in_progress", "planned_start": "2026-10-21", "planned_finish": "2026-10-22"}
            live = [{"source_id": "1", "title": "A", "source_status": "In progress", "mapped_status": "in_progress", "start_date": "2026-10-20", "due_date": "2026-10-20"}]
            code, out = self.date_push(tmp, [task], live, OpenProject)

        self.assertEqual(code, 0, out)
        self.assertEqual(out["warning_codes"], [])
        self.assertNotIn("stored_date_differences", out)
        self.assertNotIn("rescheduled_work_packages", out)


if __name__ == "__main__":
    unittest.main()
