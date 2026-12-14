import contextlib
import http.server
import importlib.machinery
import importlib.util
import io
import json
import socket
import threading
import unittest
from pathlib import Path

PATH = Path(__file__).resolve().parents[1] / "notifications" / "smokeng"
loader = importlib.machinery.SourceFileLoader("smokeng_notify", str(PATH))
notify = importlib.util.module_from_spec(importlib.util.spec_from_loader("smokeng_notify", loader))
loader.exec_module(notify)


def ack(**kw):
    env = {"NOTIFY_NOTIFICATIONTYPE": "ACKNOWLEDGEMENT", "NOTIFY_WHAT": "SERVICE",
           "NOTIFY_SERVICEDESC": "smokeng /Home/gw", notify.LABEL: "4:0:v4",
           "NOTIFY_SERVICEACKAUTHOR": "tim"}
    env.update(kw)
    return {k: v for k, v in env.items() if v is not None}


class Decide(unittest.TestCase):
    def test_ack_gives_key_and_author(self):
        self.assertEqual(notify.decide(ack()), (None, "4:0:v4", "tim"))
        # Without an ack author, the notification's author.
        env = ack(NOTIFY_SERVICEACKAUTHOR=None, NOTIFY_NOTIFICATIONAUTHOR="ops")
        self.assertEqual(notify.decide(env)[2], "ops")

    def test_everything_else_is_ignored(self):
        for env in (ack(NOTIFY_NOTIFICATIONTYPE="PROBLEM"), ack(NOTIFY_WHAT="HOST"),
                    ack(**{notify.LABEL: None, "NOTIFY_SERVICEDESC": "CPU load"})):
            self.assertEqual(notify.decide(env)[0], notify.OK, env)

    def test_smokeng_service_without_label_gives_up(self):
        code, _, why = notify.decide(ack(**{notify.LABEL: None}))
        self.assertEqual(code, notify.GIVE_UP)
        self.assertIn("service discovery", why)

    def test_by_is_what_smokeng_accepts(self):
        self.assertEqual(notify.clean_by("tim\u202emoc\nx\u2028\u2029\udcff"), "timmocx")
        self.assertEqual(notify.clean_by("a" * 129), "a" * 128)
        long = "é" * 100  # 200 bytes
        cut = notify.clean_by(long)
        self.assertLessEqual(len(cut.encode()), notify.MAX_BY)
        self.assertEqual(cut, "é" * 64)


class _Handler(http.server.BaseHTTPRequestHandler):
    seen: dict = {}

    def do_POST(self):
        body = self.rfile.read(int(self.headers["Content-Length"]))
        _Handler.seen = {"path": self.path, "auth": self.headers.get("Authorization"), "body": json.loads(body)}
        code, out, extra = {
            "/ok/api/v1/status/ack": (200, '{"acked": 2, "firing": 2}', {}),
            "/denied/api/v1/status/ack": (401, '{"error": "rejected"}', {}),
            "/busy/api/v1/status/ack": (503, "", {}),
            "/gone/api/v1/status/ack": (404, "", {}),
            "/old/api/v1/status/ack": (405, "", {}),
            "/slow/api/v1/status/ack": (429, "", {}),
            "/login/api/v1/status/ack": (200, "<html>sign in</html>", {}),
            "/list/api/v1/status/ack": (200, "[]", {}),
            "/moved/api/v1/status/ack": (308, "", {"Location": "/ok/api/v1/status/ack"}),
        }[self.path]
        self.send_response(code)
        for k, v in extra.items():
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(out.encode())

    def log_message(self, *args):
        pass


class Post(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.srv = http.server.HTTPServer(("127.0.0.1", 0), _Handler)
        threading.Thread(target=cls.srv.serve_forever, daemon=True).start()
        cls.base = f"http://127.0.0.1:{cls.srv.server_port}"

    @classmethod
    def tearDownClass(cls):
        cls.srv.shutdown()
        cls.srv.server_close()

    def run_main(self, path, **kw):
        env = ack(**{"NOTIFY_PARAMETER_URL": self.base + path, "NOTIFY_PARAMETER_TIMEOUT": "5.0",
                     "NOTIFY_PARAMETER_VERIFY_TLS": "True", **kw})
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = notify.main(env, token=lambda: "smka_t")
        return code, out.getvalue() + err.getvalue()

    def test_ack_sent(self):
        code, msg = self.run_main("/ok/")
        self.assertEqual(code, notify.OK)
        self.assertIn("acknowledged 2 of 2", msg)
        self.assertEqual(_Handler.seen, {"path": "/ok/api/v1/status/ack", "auth": "Bearer smka_t",
                                         "body": {"key": "4:0:v4", "by": "tim"}})

    def test_exit_codes(self):
        for path, want in (("/denied", notify.GIVE_UP), ("/gone", notify.GIVE_UP), ("/old", notify.GIVE_UP),
                           ("/moved", notify.GIVE_UP), ("/login", notify.GIVE_UP), ("/list", notify.GIVE_UP),
                           ("/busy", notify.RETRY), ("/slow", notify.RETRY)):
            self.assertEqual(self.run_main(path)[0], want, path)
        # Nothing listens there (a port just closed): try again later.
        s = socket.socket()
        s.bind(("127.0.0.1", 0))
        port = s.getsockname()[1]
        s.close()
        self.assertEqual(notify.post(f"http://127.0.0.1:{port}", "t", "k", "", 2, True)[0], notify.RETRY)

    def test_no_url_gives_up_and_ignored_sends_nothing(self):
        _Handler.seen = {}
        for url in ("", "smokeng.example.org"):
            self.assertEqual(self.run_main("/ok", NOTIFY_PARAMETER_URL=url)[0], notify.GIVE_UP, url)
        code, _ = self.run_main("/ok", NOTIFY_NOTIFICATIONTYPE="RECOVERY")
        self.assertEqual((code, _Handler.seen), (notify.OK, {}))

    def test_token_unreadable_gives_up(self):
        def broken():
            raise KeyError("NOTIFY_PARAMETER_TOKEN_1")
        env = ack(NOTIFY_PARAMETER_URL=self.base + "/ok")
        with contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(notify.main(env, token=broken), notify.GIVE_UP)


if __name__ == "__main__":
    unittest.main()
