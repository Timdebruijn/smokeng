import ast
import importlib.util
import io
import json
import stat
import tarfile
import tempfile
import unittest
import unittest.mock
from pathlib import Path

PATH = Path(__file__).resolve().parents[3] / "scripts" / "mkp.py"
spec = importlib.util.spec_from_file_location("mkp", PATH)
mkp = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mkp)


class Mkp(unittest.TestCase):
    def test_version_rule(self):
        for given, want in (("v0.38.0", "0.38.0"), ("0.38.0", "0.38.0"),
                            ("v0.37.0-3-gabc1234", "0.37.0+3.gabc1234"),
                            ("v0.37.0-3-gabc1234-dirty", "0.37.0+3.gabc1234.dirty"),
                            ("abc1234", "0.0.0+abc1234"), ("dev", "0.0.0+dev")):
            self.assertEqual(mkp.mkp_version(given), want)

    def test_archive(self):
        data = mkp.build("0.38.0")
        self.assertEqual(data, mkp.build("0.38.0"))  # reproducible
        outer = tarfile.open(fileobj=io.BytesIO(data), mode="r:gz")
        self.assertEqual(sorted(outer.getnames()), ["cmk_addons_plugins.tar", "info", "info.json", "notifications.tar"])
        info = ast.literal_eval(outer.extractfile("info").read().decode())
        self.assertEqual(info, json.load(outer.extractfile("info.json")))
        self.assertEqual((info["name"], info["version"], info["version.min_required"], info["version.packaged"],
                          info["version.usable_until"], info["author"], info["download_url"]),
                         ("smokeng", "0.38.0", "2.5.0", "2.5.0", None, "smokeng", "https://github.com/Timdebruijn/smokeng"))
        inner = tarfile.open(fileobj=outer.extractfile("cmk_addons_plugins.tar"))
        self.assertEqual(inner.getnames(), info["files"]["cmk_addons_plugins"])
        for want in ("smokeng/agent_based/smokeng.py", "smokeng/rulesets/special_agent.py",
                     "smokeng/server_side_calls/special_agent.py", "smokeng/graphing/smokeng.py",
                     "smokeng/libexec/agent_smokeng"):
            self.assertIn(want, inner.getnames())
        self.assertEqual(stat.S_IMODE(inner.getmember("smokeng/libexec/agent_smokeng").mode), 0o755)
        self.assertEqual(inner.getmember("smokeng/graphing/smokeng.py").mtime, mkp.MTIME)
        # The notification script sits at the top of its part, as Checkmk looks for it there.
        notify = tarfile.open(fileobj=outer.extractfile("notifications.tar"))
        self.assertEqual(notify.getnames(), ["smokeng"])
        self.assertEqual(info["files"]["notifications"], ["smokeng"])
        self.assertEqual(stat.S_IMODE(notify.getmember("smokeng").mode), 0o755)

    def test_stray_files_left_out(self):
        with tempfile.TemporaryDirectory() as d:
            base = Path(d) / mkp.PLUGIN_FAMILY
            for rel in ("libexec/agent_smokeng", "agent_based/smokeng.py", ".DS_Store", "agent_based/.smokeng.py.swp",
                        "agent_based/smokeng.py~", "agent_based/__pycache__/smokeng.cpython-313.pyc"):
                (base / rel).parent.mkdir(parents=True, exist_ok=True)
                (base / rel).write_bytes(b"x")
            with unittest.mock.patch.object(mkp, "SRC", Path(d)):
                names = [n for n, _, _ in mkp.plugin_files()]
            self.assertEqual(names, ["smokeng/agent_based/smokeng.py", "smokeng/libexec/agent_smokeng"])

    def test_plugin_sources_compile_and_agree_on_the_name(self):
        # rulesets, server_side_calls and graphing import the real Checkmk API: compile them at least.
        base = Path(__file__).resolve().parents[1] / "smokeng"
        for p in base.rglob("*.py"):
            compile(p.read_text(), str(p), "exec")
        # One name ties the rule, the server-side call and libexec/agent_<name> together.
        for rel in ("rulesets/special_agent.py", "server_side_calls/special_agent.py", "rulesets/notification.py"):
            self.assertIn('\n    name="smokeng",', (base / rel).read_text())
        self.assertTrue((base / "libexec" / "agent_smokeng").exists())
        # The notification rule's name is the script's file name.
        script = base.parent / "notifications" / "smokeng"
        self.assertTrue(script.exists())
        compile(script.read_text(), str(script), "exec")

    def test_cli_writes_named_file(self):
        with tempfile.TemporaryDirectory() as d:
            import subprocess, sys
            out = subprocess.run([sys.executable, "-I", str(PATH), "--version", "v1.2.3", "--out", d],
                                 capture_output=True, text=True, check=True).stdout.strip()
            self.assertEqual(Path(out).name, "smokeng-checkmk-1.2.3.mkp")
            self.assertTrue(Path(out).exists())


if __name__ == "__main__":
    unittest.main()
