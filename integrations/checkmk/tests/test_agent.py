import contextlib
import http.server
import importlib.machinery
import importlib.util
import io
import json
import threading
import unittest
from pathlib import Path
from unittest import mock

PATH = Path(__file__).resolve().parents[1] / "smokeng" / "libexec" / "agent_smokeng"
loader = importlib.machinery.SourceFileLoader("agent_smokeng", str(PATH))
agent = importlib.util.module_from_spec(importlib.util.spec_from_loader("agent_smokeng", loader))
loader.exec_module(agent)


def series(name, host="10.0.0.1", **kw):
    return {"key": "1:0:v4", "name": name, "path": name, "host": host, "state": "ok", **kw}


STATUS = {"schema": 1, "series": [series("/Home/gw", "gw.lan"), series("/Home/ap", "ap.lan"), series("/Home/gw2", "gw.lan")]}


class Render(unittest.TestCase):
    def test_plain(self):
        out = agent.render(STATUS)
        self.assertEqual(out[0], "<<<smokeng:sep(0)>>>")
        self.assertEqual(len(out), 4)
        self.assertEqual(json.loads(out[1])["name"], "/Home/gw")
        self.assertNotIn(" ", out[1])  # compact

    def test_empty_still_has_header(self):
        self.assertEqual(agent.render({"schema": 1, "series": []}), ["<<<smokeng:sep(0)>>>"])

    def test_piggyback_host_groups(self):
        out = agent.render(STATUS, "host")
        # The source host keeps an empty section, else Checkmk flags missing data.
        self.assertEqual(out[:2], ["<<<smokeng:sep(0)>>>", "<<<<gw.lan>>>>"])
        self.assertEqual(out.count("<<<<>>>>"), 2)
        self.assertEqual(out.index("<<<<ap.lan>>>>"), 6)
        self.assertEqual(sum(1 for line in out if line.startswith("{")), 3)

    def test_piggyback_name_is_last_component(self):
        out = agent.render({"schema": 1, "series": [series("/Home/gw")]}, "name")
        self.assertEqual(out[1], "<<<<gw>>>>")

    def test_piggyback_without_host_goes_to_main(self):
        out = agent.render({"schema": 1, "series": [series("/x", host="")]}, "host")
        self.assertEqual(out[0], "<<<smokeng:sep(0)>>>")
        self.assertTrue(out[1].startswith("{"))

    def test_piggyback_host_is_a_plain_name(self):
        for host, want in (("../etc", "_etc"), ("a/b c", "a_b_c"), ("gw.lan", "gw.lan"), ("..", "")):
            self.assertEqual(agent._piggyback_host({"host": host}, "host"), want)

    def test_malformed_refused(self):
        for bad in ([], {"schema": 1, "series": [1]}, {"schema": 1, "series": {"a": 1}}):
            with self.assertRaises(agent.AgentError):
                agent.render(bad)

    def test_schema_refused(self):
        for bad in ({"schema": 2, "series": []}, {"series": []}):
            with self.assertRaises(agent.AgentError):
                agent.render(bad)


class _Handler(http.server.BaseHTTPRequestHandler):
    seen: dict = {}

    def do_GET(self):
        _Handler.seen = dict(self.headers)
        code, body, extra = {
            "/ok/api/v1/status": (200, json.dumps(STATUS), {}),
            "/denied/api/v1/status": (401, "{}", {}),
            "/moved/api/v1/status": (302, "", {"Location": "/ok/api/v1/status"}),
            "/junk/api/v1/status": (200, "<html>", {}),
        }[self.path]
        self.send_response(code)
        for k, v in extra.items():
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(body.encode())

    def log_message(self, *args):
        pass


class Fetch(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.srv = http.server.HTTPServer(("127.0.0.1", 0), _Handler)
        threading.Thread(target=cls.srv.serve_forever, daemon=True).start()
        cls.base = f"http://127.0.0.1:{cls.srv.server_port}"

    @classmethod
    def tearDownClass(cls):
        cls.srv.shutdown()
        cls.srv.server_close()

    def test_sends_bearer(self):
        self.assertEqual(agent.fetch(self.base + "/ok/", "smka_t", 5, True), STATUS)
        self.assertEqual(_Handler.seen.get("Authorization"), "Bearer smka_t")

    def test_401(self):
        with self.assertRaisesRegex(agent.AgentError, "token rejected"):
            agent.fetch(self.base + "/denied", "smka_t", 5, True)

    def test_redirect_not_followed(self):
        # Following it would send the bearer to wherever Location points.
        with self.assertRaisesRegex(agent.AgentError, "HTTP 302"):
            agent.fetch(self.base + "/moved", "smka_t", 5, True)

    def test_not_json(self):
        with self.assertRaisesRegex(agent.AgentError, "did not return JSON"):
            agent.fetch(self.base + "/junk", None, 5, True)


class Main(unittest.TestCase):
    def run_main(self, **kw):
        err, out = io.StringIO(), io.StringIO()
        with mock.patch.object(agent, "fetch", **kw), contextlib.redirect_stderr(err), contextlib.redirect_stdout(out):
            rc = agent.main(["--url", "http://x", "--piggyback", "off"])
        return rc, out.getvalue(), err.getvalue()

    def test_ok(self):
        rc, out, _ = self.run_main(return_value=STATUS)
        self.assertEqual(rc, 0)
        self.assertIn("<<<smokeng:sep(0)>>>", out)

    def test_schema_exit_2(self):
        rc, out, err = self.run_main(return_value={"schema": 9, "series": []})
        self.assertEqual((rc, out), (2, ""))
        self.assertIn("schema", err)

    def test_fetch_error_exit_2(self):
        rc, _, err = self.run_main(side_effect=agent.AgentError("token rejected"))
        self.assertEqual(rc, 2)
        self.assertIn("token rejected", err)


if __name__ == "__main__":
    unittest.main()
