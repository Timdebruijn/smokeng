# Accessibility statement for smokeng

This statement covers the web interface that the smokeng binary serves. It follows the structure of the [W3C accessibility statement](https://www.w3.org/WAI/planning/statements/) and describes smokeng v0.37.0.

## Conformance status

smokeng is **partially conformant** with the [Web Content Accessibility Guidelines (WCAG) 2.2](https://www.w3.org/TR/WCAG22/), level AA. Partially conformant means that some parts of the content do not fully conform to the accessibility standard. Those parts are listed under [Known limitations](#known-limitations).

## How this was assessed

This is a self-evaluation. Nobody outside the project has audited smokeng.

In November 2026 the interface was audited against all 55 level A and AA criteria of WCAG 2.2: by reading the source, with automated checks in a browser, with scripted keyboard walks through every screen, and with measurements of contrast and layout in Chrome at 1280, 900 and 390 px, in the light and the dark theme. Most of what that found was fixed in v0.28.0, v0.28.1 and v0.29.0, and each fix was measured again in a running instance.

On 25 November 2026 the interface was audited again in the same way. That audit counted 16 of the 55 criteria as not met, most of them in one or two places. What it found that needs no visible change was fixed in v0.30.0 and measured again: that was everything it had listed under seven of the 16, and part of an eighth. Reading the code against this statement afterwards turned up more of the same kind under two of those seven, focus and announcements; that was fixed too, together with two of the visible findings (the contrast of the count on the bell, and revoking a token without confirmation).

On 1 December 2026 the interface, then v0.34.3, was audited a third time in the same way, now also at 320 px, and on an instance that showed what the earlier ones could not: alerts firing on real loss, probes that fail with a reason, a webhook whose deliveries fail and an agent that has never reported. It covered everything added since v0.30.0, most of which had until then been reviewed in the source only. It counted 17 of the 55 criteria as not met: eight through limitations this statement already listed, eight through things that need no visible change, and one, the size of two checkboxes, that does. The eight that need no visible change were fixed in v0.35.0 and measured again, together with the browser's back button, which is not a criterion but left the application for everyone.

For v0.36.0 there was no fourth audit. The interface changes of this release were measured by their authors in a running instance, each as its pull request describes: mostly by reading the DOM and computed styles in Chrome at 1024 and 390 px, some by looking at the page in a browser at desktop width and at 390 px, one of them (the target list on Graphs above the plots) also at 320 px, and the comparison's text alternative only in tests. On 2 December 2026 the changes that had not touched this statement were read in the source against it, and the lists below were corrected where they no longer fitted.

For v0.37.0 there was no audit either. It changes the interface in two places, both measured by their authors in a running instance as their pull requests describe: `quic` as a probe type in the add form and on a target's page, at desktop width and at 390 px, and a status line that says smokeng is not answering while it restarts, read in the DOM at desktop width and at 390 px (#260). On 2 December 2026 both were read in the source against this statement.

What is left, from all of this, is listed under [Known limitations](#known-limitations).

Not part of any of these assessments:

- a test with a real screen reader (NVDA, JAWS, VoiceOver) or with voice control;
- a test with people who rely on assistive technology;
- Safari and Firefox;
- the sign-in screen, the user menu and what someone who is not an administrator sees, because the test instances ran without authentication;
- the extra plots: those of an irtt target whose server answers, and those of http, https, ntp and stamp targets (the phases of a request, the clock offset of a time server, the time a far end held a packet).

The round that would cover most of this is written out in [Testing accessibility by hand](docs/accessibility-testing.md).

## What the interface provides

- Keyboard use: a skip link, one visible focus ring on every control, and plots whose cursor moves with the arrow keys; on a target's plot, Enter zooms in around it. The forms for adding a target, adding or editing a rule, a silence, an agent, a grant or an API token, and the custom window on Graphs and on a target's detail, take the focus when they open and give it back when they close; a control that removes itself, such as a confirmed delete or "reset zoom", leaves the focus at the start of the screen; a header menu closes when the focus leaves it.
- Each screen has its own address, so the browser's back and forward buttons move between screens and a reload stays on the same one. Back and forward put the focus at the start of the screen they bring, as a tab does, and close an open header menu or command palette. The tabs, the brand, a target's row on Overview, its title and Detail link on Graphs, the two links on a detail screen, a target's path where it opens that target (the firing list, the history, the overview's panels), the bell's rows and its link to Alerts, Graphs on a target's pane on Targets and Open Targets on an empty overview are real links with that address, so they can be opened in a new tab or window and their address copied; a link is activated with Enter, not Space.
- What an action did is announced: acknowledging, silencing, saving, creating and deleting, every change of the time window on Graphs and on a target's detail, and the log scale. While smokeng is not answering, as during a restart, a status line says so and the screen keeps its last figures; that smokeng answers again is announced. The outcome of an action that changed something (saving, creating, deleting, acknowledging, silencing, copying) is also shown for about five seconds in a bar at the bottom of the screen; the bar is hidden from assistive technology, so nothing is read twice.
- Structure a screen reader can use: a heading on every screen and on each target's plot on Graphs, lists for repeated rows, and a target tree whose rows say whether they are a group or a target and how deep they sit. Buttons in a row name the rule, agent, token, grant or target they act on.
- When the server refuses one of the forms and its message names one field, that field is marked and takes the focus.
- Plots are drawn on a canvas. Each has a text summary of its figures, given when the plot takes the keyboard focus, and a keyboard cursor that reads the interval under it, and the series behind each plot can be downloaded as a CSV file. The figures of the window (the number of intervals, the lowest and highest point of the median line, loss) also stand as a line of ordinary text under each plot on Graphs and under each extra series on a target's detail, where they follow the reader's zoom, font and colours. The round-trip plot on a target's detail has the tiles above it instead.
- Status dots have a shape besides their colour, and a text label for screen readers. The lines of a comparison have a dash pattern besides their colour.
- In a plot the median line has an edge in the colour of the card, so it stands apart from the smoke it runs through, and the colours of the loss rail are at least 3 to 1 against the card in both themes.
- The `Aa` menu offers a higher-contrast palette, larger text and a colour-blind-safe palette. The interface follows the system's light or dark theme, its request for more contrast, reduced motion and forced colours.
- With more contrast, from the menu or from the system, the plots change with the rest: the smoke is drawn in four flat steps of which the faintest is 3 to 1 against the card, the median line, the labels, the crosshair and the readout take the text colour, and the readout and, where they fit, the labels are larger. A plot draws again when the setting or the theme changes.
- Screens that refresh themselves can be paused.
- Every screen that was measured fits a window 320 px wide, which is what a desktop shows at 400 % zoom, without scrolling sideways. On Graphs the target list, where it sits above the plots, scrolls away with the page instead of staying over them, also with the larger text of the `Aa` menu.
- Deleting a target, an alert rule, a silence, an agent or a grant, revoking an enrolment token or an API token and clearing a rule's captured reference ask for confirmation first.

## Known limitations

- **Explanations that only show on hover.** The "down" toggle on a target's detail and acknowledge in the bell menu explain themselves only in a tooltip, which keyboard and touch users cannot open. What acknowledge, silence, and capture and clear reference do is written on the Alerts screen, but only while something is firing or a rule that compares against a captured reference exists. (WCAG 3.3.2)
- **No data table behind a plot.** The series behind a plot can be downloaded as CSV and the keyboard cursor reads one interval at a time, but there is no table on the screen.
- **Thin smoke and the crosshair, without the contrast setting.** The smoke of a plot is a density: where few samples fell it is faint by design, under 3 to 1 against the card below about half density. The crosshair is 2.9 to 1 in the light theme. "Higher contrast" in the `Aa` menu, or the system's own setting, brings both to 3 to 1 or more against the card, at the cost of the fine gradations in the smoke; where the crosshair crosses dense smoke it is still under 3 to 1 against the smoke. The figures under a plot, the readout and the CSV carry the same data. The lines of a comparison keep their own colours with that setting. (WCAG 1.4.11)
- **Lines of a comparison that look alike.** A comparison has eight pairs of colour and dash pattern. From the ninth line on they repeat, so two lines can look the same. With deuteranopia the third and fourth line (green and pink) come out close in lightness, so their dash pattern is what tells them apart, and in a simulation of it the second and sixth (amber and orange) come out as one olive with dashes that differ by a pixel; the colour-blind-safe palette does not change the comparison's lines. The keyboard cursor reads each line by name. (WCAG 1.4.1)
- **Contrast of the address in the selected tree row.** It is 4.2 to 1 in the light theme, just under the 4.5 asked for. (WCAG 1.4.3)
- **The selected row of the target tree** is shown by a faint tint: 1.2 to 1 against the rows beside it in the light theme, 1.4 to 1 in the dark. A screen reader is told which row is current. (WCAG 1.4.11 and 1.4.1)
- **Errors as the server wrote them.** A refusal comes in one of three ways. Some the server words as a sentence for a person: a rule name that exists, a rule for a node that does not exist, and, with the Go package name dropped, a duplicate target name. Some the form puts into its own words from the table in `formMessage` (`web/src/format.ts`): a silence without an end, a host with a character it cannot have, a setting out of range or a timeout longer than the interval, a rule or grant missing a field. Anything else is shown as the server wrote it, and can name an API field instead of a label or not say what to do. (WCAG 3.3.3) The fields and settings that are edited in place on Targets, and the group a target is moved to, report a refusal at the top of the screen and not at the field. (WCAG 3.3.1)
- **"ack" in the bell menu, "acknowledge" on Alerts**, for the same action. (WCAG 3.2.4)
- **The format of a host** is given in the field's placeholder only, which disappears once you type. (WCAG 3.3.2)
- **Long screens for a keyboard without assistive technology.** The headings are something to jump to for a screen reader and for voice control. With the Tab key alone there are about twenty-six stops on Graphs before the first plot on an instance with seven targets, and more with more targets.
- **Where the focus lands after a control removes itself.** After a confirmed delete, a silence set from a firing row or "reset zoom", the focus goes to the start of the screen and not to the list or the toolbar the control was in.
- **Turning the comparison on or off** changes the plots without a message. (WCAG 4.1.3)
- **Wider text spacing on Targets.** With the text spacing of WCAG 1.4.12, the settings table makes the page scroll sideways at a window width of about 900 px. No text is lost.
- **The count on the bell** is of the firing alerts that are neither acknowledged nor silenced, and its name calls that "alerts firing". The Firing tile on the Overview counts all of them, so after an acknowledgement or a silence the two differ.
- **Two small checkboxes.** In the Add target form the boxes that choose the agents are 13 px in a label 18 px high, under the 24 px asked for. (WCAG 2.5.8)
- **Text sizes set in pixels.** About two thirds of the text sizes do not follow the default font size set in the browser. Zooming the page does, and so does the larger text of the `Aa` menu.
- **Wording.** A rule that fires after one interval reads "for 1 intervals", and the availability on a target's page counts "outage(s)" whatever the number. The explanation above the rules on Alerts is one paragraph of about a hundred words.

## Compatibility

smokeng is tested in a current version of Chrome on a desktop. It relies on features that current versions of Edge, Firefox and Safari also have, among them the Popover API and the CSS `light-dark()` function, but it has not been tested there.

## Technologies

The interface relies on HTML, CSS, JavaScript and WAI-ARIA. JavaScript is required.

## Feedback

If something in smokeng does not work for you, open an issue at <https://github.com/Timdebruijn/smokeng/issues> and say which screen, which browser and which assistive technology. smokeng is maintained by one person in spare time; there is no promised response time.

## Date

This statement was written on 25 November 2026 for v0.30.0, reviewed on 26 November 2026 for v0.31.0, on 27 November 2026 for v0.32.0, v0.33.0 and v0.34.0, on 1 December 2026 for v0.35.0, after the third audit, and on 2 December 2026 for v0.36.0 and v0.37.0, in the source and without a new audit. It is reviewed with every release that changes the interface.

What v0.31.0 to v0.34.0 added had mostly been reviewed in the source when it was released: settings edited in place, a probe type in the add form and an irtt key block on Targets; the Overview and Graphs grouped by target group; the text that says by what a series is flagged, why a probe failed and that an agent has gone quiet; the warning when webhook deliveries fail; and the header in two rows on a phone. The audit of 1 December 2026 checked all of it in a browser, with the keyboard and in the accessibility tree. No screen reader was tried on it.

Of what those reviews noted, two things still hold: at 320 px the header takes about a fifth of a phone's screen, and the tab row on a phone hides its scrollbar and shows that there is more by fading its edge. The third, that the sticky header might cover a focused element around 150 % zoom, was measured at 150 and 200 % and did not happen.
