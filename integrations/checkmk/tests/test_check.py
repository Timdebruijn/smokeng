import enum
import sys
import types
import unittest
from collections import namedtuple
from pathlib import Path


def _stub():
    """Only the names the plugin imports from cmk.agent_based.v2."""
    class State(enum.IntEnum):
        OK, WARN, CRIT, UNKNOWN = 0, 1, 2, 3

    Result = namedtuple("Result", "state summary details")
    Metric = namedtuple("Metric", "name value boundaries", defaults=(None,))
    Service = namedtuple("Service", "item labels", defaults=(None,))
    ServiceLabel = namedtuple("ServiceLabel", "name value")
    Plugin = lambda **kw: types.SimpleNamespace(**kw)  # noqa: E731
    v2 = types.ModuleType("cmk.agent_based.v2")
    v2.__dict__.update(AgentSection=Plugin, CheckPlugin=Plugin, CheckResult=object, DiscoveryResult=object,
                       StringTable=list, State=State, Result=Result, Metric=Metric, Service=Service,
                       ServiceLabel=ServiceLabel)
    for name, mod in (("cmk", types.ModuleType("cmk")), ("cmk.agent_based", types.ModuleType("cmk.agent_based")),
                      ("cmk.agent_based.v2", v2)):
        sys.modules.setdefault(name, mod)
    return v2


v2 = _stub()
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "smokeng" / "agent_based"))
import smokeng  # noqa: E402


def row(**kw):
    import json
    return [json.dumps({"name": "/a", "state": "ok", "summary": "OK: fine", **kw})]


class Check(unittest.TestCase):
    def test_parse_skips_malformed(self):
        sec = smokeng.parse_smokeng([["not json"], ['{"no":"name"}'], ["[1]"], *[row()[:1]]])
        self.assertEqual(list(sec), ["/a"])

    def test_discovery_item_per_series(self):
        sec = smokeng.parse_smokeng([row(), row(name="/b")[:1]])
        self.assertEqual([s.item for s in smokeng.discover_smokeng(sec)], ["/a", "/b"])
        self.assertEqual(smokeng.check_plugin_smokeng.service_name, "smokeng %s")

    def test_discovery_labels_the_key(self):
        # The notification method reads the series key back from this label.
        sec = smokeng.parse_smokeng([row(key="4:0:v4"), row(name="/b")[:1]])
        labels = {s.item: s.labels for s in smokeng.discover_smokeng(sec)}
        self.assertEqual(labels["/a"], [v2.ServiceLabel("smokeng/key", "4:0:v4")])
        self.assertEqual(labels["/b"], [])  # no key, no label
        for bad in (4, ""):
            sec = smokeng.parse_smokeng([row(key=bad)])
            self.assertEqual([s.labels for s in smokeng.discover_smokeng(sec)], [[]], bad)

    def test_state_map_and_metrics(self):
        for state, want in (("ok", 0), ("warning", 1), ("critical", 2), ("unknown", 3), ("weird", 3)):
            sec = smokeng.parse_smokeng([row(state=state)])
            self.assertEqual(list(smokeng.check_smokeng("/a", sec))[0].state, want)
        sec = smokeng.parse_smokeng([row(metrics={"median_ms": 12.5, "p95_ms": 20, "spread_ms": 3, "loss_pct": 0})])
        res = list(smokeng.check_smokeng("/a", sec))
        m = {r.name: r.value for r in res[1:]}
        self.assertEqual(m, {"smokeng_rtt_median": 0.0125, "smokeng_rtt_p95": 0.02,
                             "smokeng_rtt_spread": 0.003, "smokeng_loss": 0})  # loss 0 is a value, not absent

    def test_metrics_only_when_present(self):
        sec = smokeng.parse_smokeng([row(metrics={"median_ms": 1})])
        self.assertEqual([r.name for r in list(smokeng.check_smokeng("/a", sec))[1:]], ["smokeng_rtt_median"])
        self.assertEqual(len(list(smokeng.check_smokeng("/a", smokeng.parse_smokeng([row()])))), 1)

    def test_details(self):
        sec = smokeng.parse_smokeng([row(probe_type="icmp", agent="local", url="http://x/?target=1", reason="stale",
                                         alerts=[{"rule": "loss", "severity": "critical", "acked": True}])])
        d = list(smokeng.check_smokeng("/a", sec))[0].details
        for want in ("icmp", "local", "Alert: loss, critical, acked", "http://x/?target=1", "stale"):
            self.assertIn(want, d)

    def test_vanished_item_gives_nothing(self):
        self.assertEqual(list(smokeng.check_smokeng("/gone", smokeng.parse_smokeng([row()]))), [])


if __name__ == "__main__":
    unittest.main()
