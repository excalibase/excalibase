#!/usr/bin/env python3
"""Tests for smoke.py against a fake platform on localhost: python3 scripts/prod-smoke/smoke_test.py
No real install is called."""
import io
import json
import os
import sys
import tempfile
import threading
import unittest
from contextlib import redirect_stderr
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import smoke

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
        self.org_create_status = 201
        self.final_status = "ACTIVE"
        self.engine_returns_row = True
        self.lose_create_answer = False
        self.next_id = 0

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
            body = self.read() if method == "POST" else {}
            bearer = (self.headers.get("Authorization") or "").removeprefix("Bearer ")
            if path.startswith("/api/admin/"):
                return self.reply(403, {"error": "behind Cloudflare Access"})
            if path == "/api/config":
                return self.reply(200, {"apiUrl": f"http://127.0.0.1:{self.server.server_port}", "features": {"projectcontainers": fake.containers}})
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
                return self.reply(200, list(fake.boxes.values()))
            if path == "/api/projects":
                box = {"id": fake.new_id("prj"), "orgId": body["orgId"], "name": body["name"]}
                fake.boxes[box["id"]] = box
                return self.reply(201, box)
            if path.endswith("/query"):
                fake.marker = body["query"].split("VALUES ('")[1].split("'")[0]
                return self.reply(200, {})
            if path.endswith("/sdk-keys/"):
                return self.reply(201, {"plaintext": KEY})
            ident = path.strip("/").split("/")[-1]
            if method == "DELETE":
                fake.deleted.append(ident)
                fake.databases.pop(ident, None)
                fake.boxes.pop(ident, None)
                return self.reply(202)
            if ident in fake.databases:
                return self.reply(200, fake.databases[ident])
            return self.reply(404)

        def create_database(self, path, body):
            name = body.get("projectName") or "inside-" + path.split("/")[3]
            db = {"projectId": fake.new_id("proj"), "projectName": name, "orgId": body.get("orgId") or fake.boxes[path.split("/")[3]]["orgId"],
                  "status": fake.final_status}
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
                             ready_timeout=ready_timeout, delete_timeout=60, sleep=clock.sleep, clock=clock, out=self.lines.append)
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
        self.assertEqual(len(self.fake.deleted), 2)
        self.assertTrue(self.fake.deleted[0].startswith("proj-") and self.fake.deleted[1].startswith("prj-"))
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
        self.assertEqual(self.fake.databases, {})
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
        self.assertEqual(self.fake.databases, {})

    def test_a_create_whose_answer_was_lost_is_found_by_its_name_and_deleted(self):
        self.fake.lose_create_answer = True
        code, _ = self.run_smoke()
        self.assertEqual(code, 1)
        self.assertEqual(self.fake.databases, {})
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
