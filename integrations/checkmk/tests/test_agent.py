import contextlib
import importlib.machinery
import importlib.util
import io
import json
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

    def test_schema_refused(self):
        for bad in ({"schema": 2, "series": []}, {"series": []}):
            with self.assertRaises(agent.AgentError):
                agent.render(bad)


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
