# Documentation screenshots

The README and the docs reference these files directly; captions and alt text live with each
reference.

| File | View | Referenced from |
| --- | --- | --- |
| `banner.svg` | The wordmark (`smoke` + `ng` in the accent) beside the smoke ribbon, with the tagline. The lettering is IBM Plex Sans drawn as outlines; light and dark through `prefers-color-scheme`. | `README.md` |
| `tour.gif` | A short tour: overview, graphs, a crosshair sweep, a brush-zoom, a detail page, alerts. 960 px wide, 17 frames. | `README.md` |
| `graphs.png` | **Graphs** — an uplink with a stretch of congestion and loss, an irtt target with its userspace badges, a wifi access point that splits into two bands. | `README.md`, `reading-graphs.md` |
| `overview.png` | **Overview** — the stat strip, the per-series list with sparklines, firing alerts and measurement quality. | `README.md`, `getting-started.md` |
| `compare.png` | **Compare** — two datacenter targets, each from the master and from a branch-office agent. | `README.md`, `reading-graphs.md` |
| `detail.png` | **Detail** — median, p95, spread and loss above the full-height smoke of the bimodal target. | `README.md`, `reading-graphs.md` |
| `alerts.png` | **Alerts** — a firing bimodality rule and a latency rule, the rule list, silences, history. | `README.md`, `alerting.md` |
| `targets.png` | **Targets** — the tree admin with values set on the node next to inherited ones. | `README.md` |

Stills are 1280 logical pixels wide at 2× device scale, light theme, browser set to English (US); the GIF is captured at
1×. Their heights follow the page: `graphs.png` ends under its third plot and `detail.png` under the plot. The header
shows the build's `git describe` version, since the shots are taken from a build of main rather than a release.

## How they were made

From a demo lab, not a production instance: [`make/`](make/) holds everything.

- `make/lab.sh up` builds the lab on a throwaway Linux host: five network namespaces behind one
  bridge, each answering through `netem` on its own way out (the delay has to sit on the reply
  side: kernel transmit stamps are taken after the qdisc, so a delay on the sending host is
  correctly not measured). An uplink, a wifi access point that sends a random 45% of its replies
  through a slower band, an irtt server, and two datacenter targets. A sixth namespace runs an
  agent with 20 ms of WAN in front of it for the compare view. `make/targets.toml` is the tree
  and its three alert rules; two public resolvers are measured with the dns probe.
- `make/weather.sh` gives the uplink four minutes of congestion and loss in every twelve, so
  the alerts in the shots fired for real. The capture waits for the uplink's latency alert to
  fire rather than staging it.
- `make/shoot.mjs` takes the stills and `make/tour.mjs` the frames of the tour, both with
  `playwright-core` against the system Chrome, on the 15m range; `make/gif.py` joins the frames
  with Pillow using one palette built from every frame. Neither is a dependency of this
  repository: see the first lines of each script. The lab's master listens on `10.210.0.1:8300`
  on its host; forward that port to `127.0.0.1:8300` or set `SMOKENG_URL`.

Let the lab run for a quarter of an hour before shooting, so the 15-minute window is full. A
young demo shows low availability *coverage* over 7 days, which is true and would read as
broken in a screenshot, so the detail shot stops above the availability panel.
