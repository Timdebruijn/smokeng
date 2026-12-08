from cmk.graphing.v1 import Title, graphs, metrics, perfometers

_SECONDS = metrics.Unit(metrics.TimeNotation())
_PERCENT = metrics.Unit(metrics.DecimalNotation("%"))

metric_smokeng_rtt_median = metrics.Metric(
    name="smokeng_rtt_median", title=Title("Median round trip"), unit=_SECONDS, color=metrics.Color.BLUE
)
metric_smokeng_rtt_p95 = metrics.Metric(
    name="smokeng_rtt_p95", title=Title("95th percentile round trip"), unit=_SECONDS, color=metrics.Color.ORANGE
)
metric_smokeng_rtt_spread = metrics.Metric(
    name="smokeng_rtt_spread", title=Title("Round trip spread"), unit=_SECONDS, color=metrics.Color.PURPLE
)
metric_smokeng_loss = metrics.Metric(
    name="smokeng_loss", title=Title("Packet loss"), unit=_PERCENT, color=metrics.Color.RED
)

graph_smokeng_rtt = graphs.Graph(
    name="smokeng_rtt",
    title=Title("smokeng round trip"),
    simple_lines=["smokeng_rtt_median", "smokeng_rtt_p95", "smokeng_rtt_spread"],
    optional=["smokeng_rtt_p95", "smokeng_rtt_spread"],
)

perfometer_smokeng_loss = perfometers.Perfometer(
    name="smokeng_loss",
    focus_range=perfometers.FocusRange(perfometers.Closed(0), perfometers.Closed(100)),
    segments=["smokeng_loss"],
)
