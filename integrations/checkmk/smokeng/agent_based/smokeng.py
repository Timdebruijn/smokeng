import json
import time
from collections.abc import Mapping
from typing import Any

from cmk.agent_based.v2 import (
    AgentSection,
    CheckPlugin,
    CheckResult,
    DiscoveryResult,
    Metric,
    Result,
    Service,
    ServiceLabel,
    State,
    StringTable,
)

_STATES = {"ok": State.OK, "warning": State.WARN, "critical": State.CRIT}


def parse_smokeng(string_table: StringTable) -> Mapping[str, Mapping[str, Any]]:
    """One JSON object per line, keyed by series name. Malformed lines are skipped."""
    section: dict[str, Mapping[str, Any]] = {}
    for row in string_table:
        try:
            series = json.loads(" ".join(row))
        except ValueError:
            continue
        if isinstance(series, dict) and isinstance(series.get("name"), str):
            section[series["name"]] = series
    return section


agent_section_smokeng = AgentSection(name="smokeng", parse_function=parse_smokeng)


def discover_smokeng(section: Mapping[str, Mapping[str, Any]]) -> DiscoveryResult:
    for name, series in section.items():
        # The key is what smokeng's ack endpoint takes; the notification
        # method reads it back from this label.
        key = series.get("key")
        labels = [ServiceLabel("smokeng/key", key)] if isinstance(key, str) and key else []
        yield Service(item=name, labels=labels)


def _when(ts: Any) -> str:
    return time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(ts)) if isinstance(ts, (int, float)) else "never"


def check_smokeng(item: str, section: Mapping[str, Mapping[str, Any]]) -> CheckResult:
    if (s := section.get(item)) is None:
        return  # vanished: no result, Checkmk marks the service as it normally does

    state = _STATES.get(s.get("state"), State.UNKNOWN)
    details = [
        f"Probe type: {s.get('probe_type', '?')}",
        f"Agent: {s.get('agent', '?')}",
        f"Family: {s.get('family', '?')}",
        f"Measured at: {_when(s.get('measured_at'))}",
    ]
    if s.get("reason"):
        details.append(f"Reason: {s['reason']}" + (f" ({s['detail']})" if s.get("detail") else ""))
    for a in s.get("alerts") or []:
        flags = [f for f in ("acked", "silenced") if a.get(f)]
        details.append(
            f"Alert: {a.get('rule') or a.get('metric', '?')}, {a.get('severity', '?')}"
            + (f", {', '.join(flags)}" if flags else "")
        )
    if s.get("url"):
        details.append(f"URL: {s['url']}")
    yield Result(state=state, summary=s.get("summary") or str(s.get("state", "unknown")), details="\n".join(details))

    m = s.get("metrics") or {}
    for key, name in (("median_ms", "smokeng_rtt_median"), ("p95_ms", "smokeng_rtt_p95"), ("spread_ms", "smokeng_rtt_spread")):
        if isinstance(m.get(key), (int, float)):
            yield Metric(name, m[key] / 1000.0)
    if isinstance(m.get("loss_pct"), (int, float)):
        yield Metric("smokeng_loss", m["loss_pct"], boundaries=(0, 100))


check_plugin_smokeng = CheckPlugin(
    name="smokeng",
    service_name="smokeng %s",
    discovery_function=discover_smokeng,
    check_function=check_smokeng,
)
