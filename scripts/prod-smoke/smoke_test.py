#!/usr/bin/env python3
"""Tests for smoke.py against a fake platform on localhost: python3 scripts/prod-smoke/smoke_test.py
No real install is called."""
import io
import json
import os
import signal
import sys
import tempfile
import threading
import unittest
from contextlib import redirect_stderr
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import smoke

OLD = "2026-12-09T01:00:00.123456789Z"
NOW = "2026-12-10T04:00:00+07:00"

PASSWORD, SESSION, KEY, ACCESS = "pw-secret-1", "session-secret-2", "key-secret-3", "access-secret-4"
ME = "user-1"


class Fake:
    """The slice of the platform the smoke talks to, with switches for the cases under test."""

    def __init__(self, containers=False):
        self.containers = containers
        self.orgs = []
        self.databases = {}   # id -> {projectId, projectName, orgId, status}
        self.boxes = {}       # id -> {id, orgId, name}
        self.requests = []    # (method, path)
        self.deleted = []
        self.delete_bodies = {}  # id -> JSON body sent with the DELETE
        self.pausing_polls = 0   # GETs that still answer PAUSING after an ACTIVE database was deleted
        self.redirect_to = ""    # when set, /api/provision/ GETs answer 302 to this URL
        self.html_status = ""    # when set, the first GET of an ACTIVE database answers 200 with an HTML page
        self.html_served = False
        self.seen_auth = []      # (path, Authorization header) for every request
        self.org_create_status = 201
        self.final_status = "ACTIVE"
        self.engine_returns_row = True
        self.lose_create_answer = False
        self.purge_fails = False  # a delete of a non-ACTIVE database leaves BACKUPS_PENDING_DELETE behind
        self.next_id = 0

    def live(self):
        """Databases that still hold something: not removed, not in their deletion grace."""
        return {k: v for k, v in self.databases.items() if v["status"] != "PENDING_DELETION"}

    def box_view(self, box):
        """A native container (migration 000156) stays ACTIVE whatever its databases do; it lists what it holds."""
        mine = [d for d in self.databases.values() if d.get("containerId") == box["id"]]
        services = [{"kind": "database", "id": d["projectId"], "name": d["projectName"], "status": d["status"],
                     **({"noDatabase": True} if d.get("noDatabase") else {})} for d in mine]
        return dict(box, status="ACTIVE", services=services)

    def new_id(self, prefix):
        self.next_id += 1
        return f"{prefix}-{self.next_id}"


def handler_for(fake):
    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def reply(self, status, body=None):
            raw = json.dumps(body if body is not None else {}).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

        def read(self):
            size = int(self.headers.get("Content-Length") or 0)
            return json.loads(self.rfile.read(size)) if size else {}

        def do_GET(self):
            self.route("GET")

        def do_POST(self):
            self.route("POST")

        def do_DELETE(self):
            self.route("DELETE")

        def route(self, method):
            path = self.path.split("?")[0]
            fake.requests.append((method, path))
            body = self.read() if method in ("POST", "DELETE") else {}
            bearer = (self.headers.get("Authorization") or "").removeprefix("Bearer ")
            fake.seen_auth.append((path, self.headers.get("Authorization")))
            if fake.redirect_to and path.startswith("/api/") and path != "/api/config":
                self.send_response(302)
                self.send_header("Location", fake.redirect_to)
                self.send_header("Content-Length", "0")
                self.end_headers()
                return
            if path.startswith("/api/admin/"):
                return self.reply(403, {"error": "behind Cloudflare Access"})
            if path == "/api/config" and bearer != SESSION:
                # Anonymous callers get only what the sign-in pages read.
                return self.reply(200, {"deploymentMode": "cloud", "features": {}})
            if path == "/api/config":
                api_url = getattr(fake, "api_url_override", "") or f"http://127.0.0.1:{self.server.server_port}"
                return self.reply(200, {"apiUrl": api_url, "features": {"projectcontainers": fake.containers}})
            if path == "/api/auth/login":
                ok = body.get("username") == "admin" and body.get("password") == PASSWORD
                return self.reply(200, {"token": SESSION}) if ok else self.reply(401, {"error": "invalid"})
            if path.startswith("/auth/"):
                return self.reply(200, {"accessToken": ACCESS}) if body.get("api_key") == KEY else self.reply(401)
            if path.endswith(("/graphql", "/api/v1/notes")):
                return self.engine(path, bearer, body)
            if bearer != SESSION:
                return self.reply(401, {"error": "sign in"})
            self.platform(method, path, body)

        def engine(self, path, bearer, body):
            if bearer != ACCESS:
                return self.reply(401, {"error": "no token"})
            row = [{"id": 1, "body": fake.marker}] if fake.engine_returns_row else []
            return self.reply(200, {"data": {"publicNotes": row}} if path.endswith("graphql") else {"data": row})

        def platform(self, method, path, body):
            if path == "/api/auth/me":
                return self.reply(200, {"id": ME, "username": "admin"})
            if path == "/api/orgs/" and method == "GET":
                return self.reply(200, fake.orgs)
            if path == "/api/orgs/":
                if fake.org_create_status != 201:
                    return self.reply(fake.org_create_status, {"error": "you already own a free organization"})
                org = {"id": fake.new_id("org"), "name": body["name"], "slug": body["slug"], "ownerId": ME}
                fake.orgs.append(org)
                return self.reply(201, org)
            if path == "/api/provision/" and method == "GET":
                return self.reply(200, list(fake.databases.values()))
            if path == "/api/provision/" or path.endswith("/databases"):
                return self.create_database(path, body)
            if path == "/api/projects" and method == "GET":
                return self.reply(200, [fake.box_view(b) for b in fake.boxes.values()])
            if path == "/api/projects":
                box = {"id": fake.new_id("prj"), "orgId": body["orgId"], "name": body["name"], "createdAt": NOW}
                fake.boxes[box["id"]] = box
                return self.reply(201, box)
            if path.endswith("/query"):
                fake.marker = body["query"].split("VALUES ('")[1].split("'")[0]
                return self.reply(200, {})
            if path.endswith("/sdk-keys/"):
                return self.reply(201, {"plaintext": KEY})
            ident = path.strip("/").split("/")[-1]
            if method == "DELETE":
                return self.delete(ident, body)
            if ident in fake.databases:
                if fake.html_status and fake.databases[ident]["status"] == "ACTIVE" and not fake.html_served:
                    fake.html_served = True
                    raw = b"<html>challenge</html>"
                    self.send_response(200)
                    self.send_header("Content-Length", str(len(raw)))
                    self.end_headers()
                    self.wfile.write(raw)
                    return
                db = fake.databases[ident]
                if db["status"] == "DELETING":
                    fake.pausing_polls -= 1
                    if fake.pausing_polls <= 0:
                        fake.databases.pop(ident)
                        return self.reply(404)
                if db["status"] == "PAUSING" and fake.pausing_polls <= 0:
                    db["status"] = "PENDING_DELETION"
                elif db["status"] == "PAUSING":
                    fake.pausing_polls -= 1
                return self.reply(200, db)
            return self.reply(404)

        def delete(self, ident, body):
            """The server's DELETE: an ACTIVE database is stopped and kept for its grace period, anything else
            goes at once; a container holding any database row, pending ones included, is refused."""
            fake.deleted.append(ident)
            fake.delete_bodies[ident] = body
            db = fake.databases.get(ident)
            at_once = body.get("deleteNow") is True
            if at_once and body.get("confirm") != ident:
                return self.reply(400, {"error": "confirm the id"})
            if db and at_once and db["status"] == "ACTIVE":
                if fake.pausing_polls:
                    db["status"] = "DELETING"
                else:
                    fake.databases.pop(ident)
                return self.reply(202, {"projectId": ident, "status": "DELETING"})
            if not db and at_once:
                for held in [k for k, v in fake.databases.items() if v.get("containerId") == ident and v.get("noDatabase")]:
                    fake.databases.pop(held)
            if db and db["status"] == "ACTIVE":
                db["status"] = "PAUSING" if fake.pausing_polls else "PENDING_DELETION"
                return self.reply(202, {"projectId": ident, "status": db["status"]})
            if db and db["status"] == "PENDING_DELETION":
                return self.reply(202, {"projectId": ident, "status": db["status"]})
            if db and fake.purge_fails:
                db["status"] = "BACKUPS_PENDING_DELETE"
                return self.reply(202, {"projectId": ident, "status": db["status"]})
            fake.databases.pop(ident, None)
            if any(d.get("containerId") == ident for d in fake.databases.values()):
                return self.reply(409, {"error": "project is not empty"})
            fake.boxes.pop(ident, None)
            return self.reply(202)

        def create_database(self, path, body):
            name = body.get("projectName") or "inside-" + path.split("/")[3]
            box = path.split("/")[3] if path.endswith("/databases") else ""
            db = {"projectId": fake.new_id("proj"), "projectName": name, "orgId": body.get("orgId") or fake.boxes[box]["orgId"],
                  "status": fake.final_status, "containerId": box}
            fake.databases[db["projectId"]] = db
            if fake.lose_create_answer:
                return self.reply(500, {"error": "gateway timeout"})
            return self.reply(202, {"projectId": db["projectId"], "status": "PROVISIONING"})
    return Handler


class FakeClock:
    def __init__(self):
        self.now = 0.0

    def sleep(self, seconds):
        self.now += seconds

    def __call__(self):
        return self.now


class SmokeTest(unittest.TestCase):
    def setUp(self):
        self.fake = Fake()
        self.fake.marker = ""
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), handler_for(self.fake))
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        self.lines = []

    def run_smoke(self, password=PASSWORD, ready_timeout=900, org_slug="smoke"):
        clock = FakeClock()
        runner = smoke.Smoke(f"http://127.0.0.1:{self.server.server_port}", "admin", password, org_slug, "Smoke tests",
                             ready_timeout=ready_timeout, delete_timeout=60, sleep=clock.sleep, clock=clock, out=self.lines.append,
                             wall=lambda: smoke.parse_time("2026-12-09T21:00:00Z"))
        self.runner = runner
        err = io.StringIO()
        with redirect_stderr(err):
            code = runner.run()
        return code, err.getvalue()

    def assert_clean(self, err):
        everything = "\n".join(self.lines) + err
        for secret in (PASSWORD, SESSION, KEY, ACCESS):
            self.assertNotIn(secret, everything)
        self.assertFalse([p for _, p in self.fake.requests if p.startswith("/api/admin/")], "the smoke called /api/admin")

    def test_passes_with_containers_off_and_deletes_what_it_made(self):
        self.fake.orgs.append({"id": "org-default", "slug": "default", "ownerId": ME})
        self.fake.databases["proj-mcp-test"] = {"projectId": "proj-mcp-test", "orgId": "org-default", "status": "ACTIVE"}
        code, err = self.run_smoke()
        self.assertEqual((code, err), (0, ""))
        self.assertEqual(len(self.fake.deleted), 1)
        self.assertIn("proj-mcp-test", self.fake.databases)
        self.assertTrue(self.lines[-1].startswith("OK "))
        self.assertTrue(all(line.endswith("s)") or line.startswith(("INFO", "base", "OK")) for line in self.lines))
        self.assertIn("INFO containers off", self.lines)
        self.assert_clean(err)

    def test_passes_with_containers_on_and_removes_database_then_project(self):
        self.fake.containers = True
        code, err = self.run_smoke()
        self.assertEqual((code, err), (0, ""))
        self.assertEqual([d.split("-")[0] for d in self.fake.deleted], ["proj", "prj"])
        box = self.fake.deleted[1]
        self.assertEqual(self.fake.delete_bodies[box], {"deleteNow": True, "confirm": box})
        self.assertEqual((self.fake.databases, self.fake.boxes), ({}, {}))
        self.assertIn("INFO containers on", self.lines)
        self.assert_clean(err)

    def test_creates_its_org_once_and_reuses_it(self):
        self.run_smoke()
        self.run_smoke()
        created = [r for r in self.fake.requests if r == ("POST", "/api/orgs/")]
        self.assertEqual(len(created), 1)
        self.assertEqual([o["slug"] for o in self.fake.orgs], ["smoke"])

    def test_never_adopts_an_org_another_account_created(self):
        self.fake.orgs.append({"id": "org-x", "slug": "smoke", "ownerId": "someone-else"})
        code, err = self.run_smoke()
        self.assertEqual(code, 1)
        self.assertIn("did not create it", err)
        self.assertEqual(self.fake.deleted, [])

    def test_org_limit_is_one_clear_line(self):
        self.fake.org_create_status = 409
        code, err = self.run_smoke()
        self.assertEqual(code, 1)
        self.assertEqual(len(err.strip().splitlines()), 1)
        self.assertIn("dedicated account", err)

    def test_leftover_in_the_org_fails_and_is_not_deleted(self):
        self.fake.orgs.append({"id": "org-1", "slug": "smoke", "ownerId": ME})
        self.fake.databases["proj-old"] = {"projectId": "proj-old", "orgId": "org-1", "status": "ACTIVE"}
        code, err = self.run_smoke()
        self.assertEqual(code, 1)
        self.assertIn("proj-old", err)
        self.assertEqual(self.fake.deleted, [])
        self.assertIn("proj-old", self.fake.databases)

    def test_failure_midway_still_cleans_up(self):
        self.fake.engine_returns_row = False
        code, err = self.run_smoke()
        self.assertEqual(code, 1)
        self.assertEqual(len(err.strip().splitlines()), 1)
        self.assertIn("GraphQL", err)
        self.assertEqual(self.fake.live(), {})
        self.assertEqual(len(self.fake.deleted), 1)
        self.assert_clean(err)

    def test_failed_database_is_reported_and_cleaned(self):
        self.fake.containers = True
        self.fake.final_status = "FAILED"
        code, err = self.run_smoke()
        self.assertEqual(code, 1)
        self.assertIn("database failed", err)
        self.assertEqual((self.fake.databases, self.fake.boxes), ({}, {}))

    def test_slow_database_times_out_and_is_cleaned(self):
        self.fake.final_status = "PROVISIONING"
        code, err = self.run_smoke(ready_timeout=30)
        self.assertEqual(code, 1)
        self.assertIn("timed out", err)
        self.assertEqual(self.fake.live(), {})

    def test_a_create_whose_answer_was_lost_is_found_by_its_name_and_deleted(self):
        self.fake.lose_create_answer = True
        code, _ = self.run_smoke()
        self.assertEqual(code, 1)
        self.assertEqual(self.fake.live(), {})
        self.assertEqual(len(self.fake.deleted), 1)

    def test_refuses_to_delete_what_it_did_not_create(self):
        self.run_smoke()
        self.fake.databases["proj-mcp-test"] = {"projectId": "proj-mcp-test", "orgId": "org-default", "status": "ACTIVE"}
        with self.assertRaises(smoke.Refused):
            self.runner.delete_owned("proj-mcp-test", "/api/provision/proj-mcp-test/")
        self.assertEqual(len(self.fake.deleted), 1)
        self.assertNotIn("proj-mcp-test", self.fake.deleted)

    def test_refuses_to_delete_something_it_made_that_left_its_org(self):
        self.fake.orgs.append({"id": "org-1", "slug": "smoke", "ownerId": ME})
        self.fake.final_status = "PROVISIONING"
        self.run_smoke(ready_timeout=10)
        self.fake.databases["proj-9"] = {"projectId": "proj-9", "orgId": "org-other", "status": "ACTIVE"}
        self.runner.created["proj-9"] = "database"
        before = list(self.fake.deleted)
        with self.assertRaises(smoke.Refused):
            self.runner.delete_owned("proj-9", "/api/provision/proj-9/")
        self.assertEqual(self.fake.deleted, before)

    def test_wrong_password_fails_in_one_line_and_creates_nothing(self):
        code, err = self.run_smoke(password="wrong-pw")
        self.assertEqual(code, 1)
        self.assertEqual(len(err.strip().splitlines()), 1)
        self.assertNotIn("wrong-pw", err)
        self.assertEqual((self.fake.databases, self.fake.boxes, self.fake.orgs), ({}, {}, []))

    # --- EXC-813 review findings ----------------------------------------------------------
    def test_the_database_is_deleted_at_once_with_its_id_typed(self):
        code, err = self.run_smoke()
        self.assertEqual((code, err), (0, ""))
        (ident,) = self.fake.deleted
        self.assertEqual(self.fake.delete_bodies[ident], {"deleteNow": True, "confirm": ident, "confirmDeleteBackups": True})
        self.assertEqual(self.fake.databases, {})

    def test_waits_until_a_delete_in_progress_has_finished(self):
        self.fake.pausing_polls = 2
        code, err = self.run_smoke()
        self.assertEqual((code, err), (0, ""))
        self.assertEqual(self.fake.databases, {})

    def test_a_database_in_its_grace_period_does_not_block_the_next_run(self):
        for _ in range(3):
            code, err = self.run_smoke()
            self.assertEqual((code, err), (0, ""))
        self.assertEqual(len(self.fake.deleted), 3)

    def test_containers_on_runs_repeat_and_leave_nothing_behind(self):
        self.fake.containers = True
        for _ in range(2):
            code, err = self.run_smoke()
            self.assertEqual((code, err), (0, ""))
        self.assertEqual(len(self.fake.deleted), 4)
        self.assertEqual(self.fake.boxes, {})

    def test_an_empty_container_an_earlier_run_left_is_removed_before_the_next_run(self):
        self.fake.containers = True
        self.fake.orgs.append({"id": "org-1", "slug": "smoke", "ownerId": ME})
        self.fake.boxes["prj-old"] = {"id": "prj-old", "orgId": "org-1", "name": "smoke-0a1b2c3d", "createdAt": OLD}
        code, err = self.run_smoke()
        self.assertEqual((code, err), (0, ""))
        self.assertNotIn("prj-old", self.fake.boxes)
        self.assertIn("prj-old", self.fake.deleted)

    def test_a_left_project_holding_only_its_placeholder_is_removed_and_does_not_block(self):
        self.fake.containers = True
        self.fake.orgs.append({"id": "org-1", "slug": "smoke", "ownerId": ME})
        self.fake.boxes["prj-old"] = {"id": "prj-old", "orgId": "org-1", "name": "smoke-0a1b2c3d", "createdAt": OLD}
        self.fake.databases["proj-stub"] = {"projectId": "proj-stub", "projectName": "smoke-0a1b2c3d", "orgId": "org-1",
                                            "status": "NO_DATABASE", "containerId": "prj-old", "noDatabase": True}
        code, err = self.run_smoke()
        self.assertEqual((code, err), (0, ""))
        self.assertNotIn("prj-old", self.fake.boxes)
        self.assertNotIn("proj-stub", self.fake.deleted)

    def test_the_sweep_leaves_alone_what_is_not_an_empty_smoke_container_of_this_org(self):
        self.fake.containers = True
        self.fake.orgs.append({"id": "org-1", "slug": "smoke", "ownerId": ME})
        self.fake.boxes["prj-other-org"] = {"id": "prj-other-org", "orgId": "org-x", "name": "smoke-0a1b2c3d", "createdAt": OLD}
        self.fake.boxes["prj-grace"] = {"id": "prj-grace", "orgId": "org-1", "name": "smoke-11111111", "createdAt": OLD}
        self.fake.databases["proj-grace"] = {"projectId": "proj-grace", "projectName": "g", "orgId": "org-1",
                                             "status": "PENDING_DELETION", "containerId": "prj-grace"}
        code, err = self.run_smoke()
        self.assertEqual((code, err), (0, ""))
        self.assertEqual({"prj-other-org", "prj-grace"} - set(self.fake.boxes), set())
        self.assertFalse({"prj-other-org", "prj-grace", "proj-grace"} & set(self.fake.deleted))

    def test_an_empty_container_with_another_name_is_not_swept_and_blocks(self):
        self.fake.containers = True
        self.fake.orgs.append({"id": "org-1", "slug": "smoke", "ownerId": ME})
        self.fake.boxes["prj-mine"] = {"id": "prj-mine", "orgId": "org-1", "name": "my app", "createdAt": OLD}
        code, err = self.run_smoke()
        self.assertEqual(code, 1)
        self.assertIn("prj-mine", err)
        self.assertEqual(self.fake.deleted, [])

    def test_a_container_with_a_live_service_blocks_and_is_not_deleted(self):
        self.fake.containers = True
        self.fake.orgs.append({"id": "org-1", "slug": "smoke", "ownerId": ME})
        self.fake.boxes["prj-busy"] = {"id": "prj-busy", "orgId": "org-1", "name": "smoke-22222222", "createdAt": OLD}
        self.fake.databases["proj-busy"] = {"projectId": "proj-busy", "projectName": "b", "orgId": "org-1",
                                            "status": "ACTIVE", "containerId": "prj-busy"}
        code, err = self.run_smoke()
        self.assertEqual(code, 1)
        self.assertIn("prj-busy", err)
        self.assertEqual(self.fake.deleted, [])

    def test_a_young_empty_container_of_another_run_blocks_and_is_not_swept(self):
        self.fake.containers = True
        self.fake.orgs.append({"id": "org-1", "slug": "smoke", "ownerId": ME})
        self.fake.boxes["prj-young"] = {"id": "prj-young", "orgId": "org-1", "name": "smoke-33333333", "createdAt": "2026-12-09T20:50:00Z"}
        self.fake.boxes["prj-undated"] = {"id": "prj-undated", "orgId": "org-1", "name": "smoke-44444444"}
        code, err = self.run_smoke()
        self.assertEqual(code, 1)
        self.assertIn("prj-young", err)
        self.assertIn("prj-undated", err)
        self.assertEqual(self.fake.deleted, [])

    def test_a_failed_backup_purge_is_reported_as_not_cleaned_up(self):
        self.fake.final_status = "FAILED"
        self.fake.purge_fails = True
        code, err = self.run_smoke(ready_timeout=30)
        self.assertEqual(code, 1)
        self.assertIn("NOT CLEANED UP", err)

    def test_a_leftover_that_is_still_active_still_blocks(self):
        self.fake.orgs.append({"id": "org-1", "slug": "smoke", "ownerId": ME})
        self.fake.databases["proj-old"] = {"projectId": "proj-old", "orgId": "org-1", "status": "PENDING_DELETION"}
        self.fake.databases["proj-live"] = {"projectId": "proj-live", "orgId": "org-1", "status": "ACTIVE"}
        code, err = self.run_smoke()
        self.assertEqual(code, 1)
        self.assertIn("proj-live", err)
        self.assertNotIn("proj-old", err)

    def test_an_unexpected_error_still_cleans_up_and_is_one_scrubbed_line(self):
        self.fake.html_status = "on"
        code, err = self.run_smoke(ready_timeout=30)
        self.assertEqual(code, 1)
        self.assertEqual(len(err.strip().splitlines()), 1)
        self.assertEqual(self.fake.live(), {})
        self.assertEqual(len(self.fake.deleted), 1)
        self.assertNotIn("Traceback", err)

    def test_an_error_inside_a_delete_is_reported_not_raised(self):
        self.runner_boom = True
        original = smoke.Smoke.lookup

        def boom(runner, ident):
            raise AttributeError("'str' object has no attribute 'get' " + PASSWORD)
        self.addCleanup(setattr, smoke.Smoke, "lookup", original)
        smoke.Smoke.lookup = boom
        code, err = self.run_smoke()
        self.assertEqual(code, 1)
        self.assertEqual(len(err.strip().splitlines()), 1)
        self.assertIn("NOT CLEANED UP", err)
        self.assertNotIn(PASSWORD, err)

    def test_a_redirect_is_never_followed_and_the_token_goes_nowhere_else(self):
        other = Fake()
        other.marker = ""
        target = ThreadingHTTPServer(("127.0.0.1", 0), handler_for(other))
        threading.Thread(target=target.serve_forever, daemon=True).start()
        self.addCleanup(target.server_close)
        self.addCleanup(target.shutdown)
        self.fake.redirect_to = f"http://127.0.0.1:{target.server_port}/api/auth/me"
        code, err = self.run_smoke()
        self.assertEqual(code, 1)
        self.assertIn("302", err)
        self.assertEqual(other.requests, [])

    def test_sign_in_does_not_follow_a_redirect_either(self):
        other = Fake()
        target = ThreadingHTTPServer(("127.0.0.1", 0), handler_for(other))
        threading.Thread(target=target.serve_forever, daemon=True).start()
        self.addCleanup(target.server_close)
        self.addCleanup(target.shutdown)
        self.fake.redirect_to = f"http://127.0.0.1:{target.server_port}/api/auth/login"
        code, err = self.run_smoke()
        self.assertEqual(code, 1)
        self.assertEqual(other.requests, [])
        self.assertNotIn(PASSWORD, err)

    def test_the_engine_address_must_be_https_unless_local(self):
        self.run_smoke()  # signs in once; the fake's apiUrl is http://127.0.0.1, which is allowed
        for url in ("http://engine.example.com", "ftp://engine.example.com", "engine.example.com"):
            runner = smoke.Smoke("http://127.0.0.1:1", "admin", PASSWORD, "smoke", "Smoke", api_url=url)
            with self.assertRaises(smoke.SmokeError):
                runner.check_engine_url()
        for url in ("https://engine.example.com", "http://localhost:8080", "http://127.0.0.1:9", "http://[::1]:9"):
            smoke.Smoke("http://127.0.0.1:1", "admin", PASSWORD, "smoke", "Smoke", api_url=url).check_engine_url()

    def test_a_plain_http_engine_address_from_config_fails_before_any_credential_is_sent(self):
        self.fake.api_url_override = "http://engine.example.com"
        code, err = self.run_smoke()
        self.assertEqual(code, 1)
        self.assertIn("https", err)
        # The platform sign-in is the platform's own; nothing is sent to the engine address.
        self.assertFalse([path for _, path in self.fake.requests if path.startswith("/auth/") or path.endswith("graphql")])

    def test_the_config_is_read_with_the_session_not_anonymously(self):
        self.run_smoke()
        reads = [auth for path, auth in self.fake.seen_auth if path == "/api/config"]
        self.assertEqual(reads, ["Bearer " + SESSION])

    def test_a_signal_mid_run_runs_the_cleanup_and_a_second_one_cannot_cut_it_short(self):
        sent = []
        clock = FakeClock()

        def sleep(seconds):
            clock.sleep(seconds)
            if len(sent) < 2:
                sent.append(1)
                os.kill(os.getpid(), signal.SIGTERM)
        self.fake.engine_returns_row = False  # the engine poll sleeps: the first signal lands in the steps
        self.fake.pausing_polls = 3  # the cleanup's delete polls, so the second signal lands inside it
        runner = smoke.Smoke(f"http://127.0.0.1:{self.server.server_port}", "admin", PASSWORD, "smoke", "Smoke",
                             ready_timeout=900, delete_timeout=60, sleep=sleep, clock=clock, out=self.lines.append)
        err = io.StringIO()
        with redirect_stderr(err):
            code = runner.run()
        self.assertEqual(code, 1)
        self.assertIn("interrupted", err.getvalue())
        self.assertEqual(len(sent), 2)
        self.assertEqual(self.fake.live(), {})
        self.assertEqual(len(self.fake.deleted), 1)

    def test_a_signal_after_the_steps_but_before_cleanup_cannot_skip_it(self):
        runner = smoke.Smoke(f"http://127.0.0.1:{self.server.server_port}", "admin", PASSWORD, "smoke", "Smoke",
                             delete_timeout=60, sleep=lambda _s: None, out=self.lines.append)
        original = runner.query_engine

        def then_signal():
            original()
            os.kill(os.getpid(), signal.SIGTERM)
            os.kill(os.getpid(), signal.SIGTERM)
        runner.query_engine = then_signal
        err = io.StringIO()
        with redirect_stderr(err):
            code = runner.run()
        self.assertEqual(code, 1)
        self.assertEqual(self.fake.live(), {})
        self.assertEqual(len(self.fake.deleted), 1)

    def test_the_signal_handler_interrupts_once_and_only_while_armed(self):
        runner = smoke.Smoke("http://127.0.0.1:1", "admin", PASSWORD, "smoke", "Smoke")
        runner.on_signal()  # disarmed: nothing
        runner.armed = True
        with self.assertRaises(smoke.SmokeError):
            runner.on_signal()
        runner.on_signal()  # it disarmed itself: a second signal cannot interrupt the cleanup

    def test_run_puts_the_signal_handlers_back(self):
        marker = lambda *_: None
        signal.signal(signal.SIGTERM, marker)
        signal.signal(signal.SIGINT, marker)
        before = (signal.getsignal(signal.SIGTERM), signal.getsignal(signal.SIGINT))
        self.run_smoke()
        self.assertEqual((signal.getsignal(signal.SIGTERM), signal.getsignal(signal.SIGINT)), before)

    def test_settings(self):
        with tempfile.NamedTemporaryFile("w", suffix=".pw") as handle:
            handle.write(PASSWORD + "\n")
            handle.flush()
            got = smoke.settings({"SMOKE_PASSWORD_FILE": handle.name})
        self.assertEqual((got["password"], got["base"], got["org_slug"], got["username"]), (PASSWORD, "https://app.excalibase.io", "smoke", "admin"))
        for env in ({}, {"SMOKE_PASSWORD": "x", "SMOKE_BASE_URL": "http://app.example.com"}, {"SMOKE_PASSWORD_FILE": "/nonexistent/pw"}):
            with self.assertRaises(smoke.SmokeError):
                smoke.settings(env)
        self.assertEqual(smoke.settings({"SMOKE_PASSWORD": "x", "SMOKE_BASE_URL": "http://localhost:9"})["base"], "http://localhost:9")

    def test_main_exits_2_on_bad_settings(self):
        err = io.StringIO()
        with redirect_stderr(err):
            self.assertEqual(smoke.main({}), 2)
        self.assertEqual(len(err.getvalue().strip().splitlines()), 1)


if __name__ == "__main__":
    unittest.main()
