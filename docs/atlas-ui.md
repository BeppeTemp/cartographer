# The Atlas in the browser

What the Atlas shows and how it behaves once it is open; how Meridian serves it, with its routes and settings, is in
[deployment.md](deployment.md) §The embedded Atlas UI.

## Live updates

An open Atlas follows the KB live (D337): while the tab is visible it asks
`/api/ui/v1/kbs/<kb>/revision` every ten seconds and, when the answer changes,
refetches the open view in place — graph, concept, findings and lists — without
a reload or a blank frame. The graph keeps every node it already has: new
concepts appear beside a neighbour, removed ones go, and every change —
nodes or links — gives the whole network a small knock that fades with
distance (a few changes share one knock, no node moves faster than a single
knock would move it, and a bulk change of more than 20 origins reheats the
simulation instead of pushing), while the camera and its slow turn carry on undisturbed. A hidden tab does not poll and checks once on
return. A caller that cannot see the whole KB gets no revision, so its Atlas
does not refresh by itself. The revision of a KB also moves when a KB it is
cross-linked with, in either direction, and the caller reads whole, changes; a KB with no
cross link keeps the same token, and a caller who reads the linked KB only in part is
not refreshed by it (its view refreshes on the next change of this KB or a reload).

## The KB map

With two or more KBs visible, the top bar has a *KB map* button (hidden on a server that answers 404 on `/api/ui/v1/kb-map`). The panel (`?panel=kbmap`) draws one tree per hierarchy; when a KB declares `contains` the trees are the containment ones (a root is a KB that contains something and is contained by none, its children the KBs it contains, a KB under several parents sitting under the first in alphabetical order and naming the others, *also in*) and each card shows its dependencies as *needs* chips, otherwise the dependency trees described next: a root KB (one with dependents and no declared dependency) above the KBs that depend on it, each hierarchy in its own hue; a KB with several dependencies sits under the first in alphabetical order and names the others, and a root whose dependents are all drawn elsewhere names them (*needed by*), and a KB no tree reaches (a cycle of relations) or with no relation at all is listed under *Standalone*. Every KB card has the same rows and height, so late answers do not move the page; the panel uses the whole width of the main area, a hierarchy's cards shrink (128px at least) so that its leaves fit the panel, and a hierarchy that still does not fit scrolls horizontally inside its own panel. Each KB card shows its pages, its page changes of the last 7 days that the caller can see (the `work` changes of `changes_by_day`, not the whole-KB commit count, which a partial reader gets as 0) as a captioned *7-day activity* bar (log scale against the busiest KB, drawn once every KB's figures have answered) and an *N changes / 7d* count (*no changes* for none, with an empty bar, a dash while loading or when unreadable), its lint findings when there are any (each half shown on its own when the other request fails) (read from `GET /kbs/{kb}/lint?limit=1` and `GET /kbs/{kb}/changes?since=7d&limit=1`, once per set of KBs), and its outgoing cross-KB link counts; the *Cross-KB links* list appears when there is a link. A card opens that KB's atlas; a KB whose relations could not be read is listed with the reason (a remote not fetched yet says to sync first; a failed read says the cause is in the server log, then to sync and reload). It draws what `GET /kb-map` says and computes no visibility, and refetches while the tab is visible (a repeat is a `304`).

## The 3D graph

The Atlas draws its graph in 3D, as a live force-directed network (D234, D235): it breathes and turns slowly on its own; drag to orbit, zoom with the
wheel or a pinch, click a concept to select it (nodes are not dragged). A *Motion* toggle, remembered per browser,
pauses the drift, the slow panorama and the signals a selection sends along its
links; `prefers-reduced-motion` starts it paused. The simulation advances at a
fixed 60 Hz whatever the display's refresh rate, so the motion has the same
pace on a 60 Hz and a 120 Hz screen (D736). A network whose simulation costs
more than a quarter of a 60 Hz frame per tick drifts at half rate, which still
breathes at half the CPU; only a tick past 12 ms rests the drift: it settles and stops, as with
motion off, while the panorama and the signals still run; a smaller Map opened in
its place breathes again (D889, D1044). With a concept open the network's
breathing eases down to a fifth over about two seconds and, after the same quiet
as the panorama, the camera circles the concept at a third of the panorama's pace. While the panorama turns with nobody at
the controls, the camera eases slowly onto the fit, so hours of drift never carry
the network off screen. The view draws only when something moves or changes, at most about 60
times a second whatever the display's refresh, so an untouched graph at rest
costs no drawing at all. There is no 2D view: when
the WebGL context is lost the graph area says so. The view draws up to the graph API's ceiling of concepts.
On a KB whose list row (`GET /kbs`, `concepts_total`) counts more visible concepts than the threshold of the
clusters route (1,200), the Atlas reads `/api/ui/v1/kbs/<kb>/graph/clusters`
instead of `/graph`, unless the URL says `graph=nodes`; the mode is known before the
first graph request, which does not wait for the overview or the artifacts
(D2077). The unfolded cluster ids live in the URL
(`unfold=`, emptied on a KB switch); an id the server reports in
`dropped_unfolds` leaves it, and the selected concept rides every request as
`focus`, so a live refresh keeps it drawn and opening one that sits in a folded
cluster asks for it once. A static snapshot always reads the flat graph. In the cluster view each folded
large, dense community is a super-node (D2076; the overview is mixed: the server folds the largest communities of 10
or more concepts until at most 200 elements are drawn, and every other community stays open as plain concepts with their real edges, so the
picture says how large the KB is and no cluster is smaller than 10; the small communities are grouped by Map only when they alone exceed the
budget): a flat, unlit hexagon in its colour (a fixed orientation, always facing the camera; concepts are discs and artifacts diamonds in the same language, every body one camera-facing quad shaped and given a 1.25 px darker border by the fragment shader, one program and no extra draw call), a glyph no concept has, its radius following its concept count (square-root scale, 1.6x to 2x an average concept's),
named "name · count" on hover (no always-on labels), and
coloured as its members are in the flat view (a community past the palette, or a Map group, wears its dominant Map's hue, so none is grey).
The layout treats super-nodes as bodies: each super-edge is one spring, shorter and stiffer as it stands for more links, larger ones repel harder
across the whole picture, a collision of the glyph's drawn size plus a margin keeps them apart, and a centring (firmest on a cluster with no
super-edge) keeps the lightly linked ones near the group; the concepts the overview leaves open are held among the glyphs (a short spring to the glyph they link or, with no link to a glyph, to a glyph of their own Map, spread over the Map's glyphs by their id, resting 12 to 30 units outside it, and a firm spring to a linked glyph), never on a ring around them. The links between two clusters are one super-edge drawn with three to eight overlaid strokes as it stands for more
links (WebGL lines are one pixel wide); a link from a concept of an open cluster to a folded one ends on the super-node.
At most one cluster is open, an accordion: opening another folds the first, and `?unfold=` holds one id (an older link's list keeps its last).
Clicking a super-node, or zooming in on it near the middle of the canvas (never under reduced motion), opens it in place, as the simulation's own motion (never a planned move): its
members are put over the glyph, with their real links, and grow in there while the cluster that was open shrinks into its glyph; nothing else is moved, and the simulation is reheated (0.3 opening, 0.25 folding) and cools at the default rate, so the neighbours adapt only as much as the physics wants; under reduced motion it is laid out at once. There is no hull outline: an open cluster's members mix into the graph by the general forces, with no room of their own, and a folded cluster has a soft hexagonal aura and an inner contour. Every glyph, loose concept and member keeps its normal colour and opacity whether a cluster is open or not, coloured by Map; leaf concepts' colours recede towards the background by weight (tone depth 0.4).
The camera aims at the predicted rest of the picture for a graph of up to 600 nodes (`predictSettle`) and, for a larger graph still spreading, leads it by its velocity (lookahead), zooming out only as far as the larger picture needs and back in on a fold, never onto the opened zone, also when the page opens with `?unfold=`; the follow of a transition yields to a drag or a wheel of the reader. A breadcrumb at the top left, quiet text without a pill, says where the
reader is: the KB's name (a link that folds the open cluster back to the overview), a chevron, and the open cluster with its count.
The rail's Type and Status chips are asked of the server while grouped (`type=`, `status=` on the clusters request): a cluster none of whose members matches recedes, and the "hidden by filters" notice shows only when no concept of the KB matches, counted against the KB total. Folding is Escape, the breadcrumb or the legend's Compact; a click on the background only deselects. In the Nodes view and
inside an open cluster, past 6,000 links each node keeps its strongest links (towards its best-connected neighbours) and the rest are not
drawn or laid out. The keyboard and a screen reader reach each folded cluster as a button
named "cluster <name>, <n> concepts" (with a concept open or on a Map, the palette's
pick of a folded concept unfolds its cluster). There is no banner and no cluster list: the legend is a fixed-width card of seven rows on a clustered KB, as on a flat one (six Maps and "N more Maps"): three clusters (the open one included), "N more clusters", two Maps of the concepts left open and "N more Maps", counting the KB's concepts and links. On a KB served clustered the legend has one button that cycles Compact (an open cluster folds, and the selected concept is cleared), Expand (label: Show all concepts: the flat `/graph`, `graph=nodes` in the URL, up to 7,500 concepts) and Group (Group into clusters: `/graph/clusters`). The mode is not remembered: a large KB always opens grouped. Expand and Group are a morph between two layouts (the layout is kept per mode), not a rebuild. Above 1,500 nodes the entrance opens as a flower, from the centre outwards and up to 2.6 times longer, the repulsion is coarser (theta 1.2) and applied every other tick at double strength, and a costly simulation runs at most one tick per frame. The graph waits for the KB's artifacts (up to 5 s) so they enter with it. A clustered scene breathes when idle exactly as a flat KB does. The
growth replay is off in the cluster view. A browser without WebGL
gets the concept list, search and inspector, with a note where the graph would
be. The UI follows the system's light or dark scheme until the viewer picks one
(D233). The reading panel is resizable: drag its left edge, or focus the edge
and use the arrow keys (Shift for larger steps, Home/End for the extremes,
Enter or a double-click for the default 420px). The width is remembered per
browser (`cartographer.inspector.width` in localStorage) and clamped between
320px and the smaller of what leaves 280px of graph beside the rail and what
the concept's prose can use — its 68ch reading measure plus padding (D281).
Widening the panel reframes the selected concept in the graph it still shows;
on a narrow screen the panel is a sheet and has no splitter (D239).

## Opening a KB, growth replay and video export

Opening a KB, or switching to another, grows the graph from a seed at the
orbit's centre: the nodes burst outward to their places, the edges fade in
behind them, and the camera settles on a framing fitted to the KB's size,
whatever it is. The graph is drawn as soon as it and the KB's artifacts arrive:
the rail's Maps and counts fill in on their own, since they wait on the whole-KB
lint (D736). A view seen before in the session is shown at once from memory
while it refreshes. Choosing another Map of the same KB does not regrow it: the
concepts both views draw keep their places, those leaving shrink away, those
entering grow in beside a neighbour already placed, and the camera eases onto
the new set (with reduced motion the swap is instant). Leaving the Atlas for
another panel and coming back shows the graph settled where it was left, camera
included. Selecting a concept, or closing the reading panel, fades the rest of
the graph out or back in while the camera moves, rather than recolouring it at
once. Every move the reader starts -- a camera flight, the Map contract sliding
in with the canvas narrowing beside it, a folded group turning its chevron, a
count running to its new value -- is timed on the one `--motion-*` scale of
`web/src/styles/tokens.css`, the JavaScript ones included, and none lasts
longer than `--motion-deliberate` (520 ms); with reduced motion each is
instant. The *Replay growth* control replays how the KB
grew (D367): the concepts appear in the order their files were first committed,
those born in one commit along their links, in 8 to 20 seconds whatever the
KB's size, under a timeline with one bar per day that saw concepts born. It can
be paused, dragged or stepped with the arrow keys, keeps every node in frame,
hides the legend and the camera controls while it runs, and stays open at the
end until closed.

*Export video*, a button of the replay's control bar, renders that replay as a
clip to share (D691, which replaces D677's recorder), entirely in the browser
and in the background: the Atlas stays usable while it runs, a hidden tab does
not slow it, and switching KB or Map does not end it. A small progress pill
("Exporting video 42 %", Cancel) shows how far it is, and the file downloads
when it is done. The frames are not captured from the screen: a second scene,
in a detached container, is advanced by a virtual clock of exactly 1/60 s and
drawn at twice the export size, then downsampled, so every frame is rendered
and encoded at 60 fps, sharp on thin edges. Frames go through WebCodecs and
the mediabunny muxer: H.264 High (level 4.2) in an MP4 where the browser
encodes it (Chrome and Edge, Safari), else VP9 in a WebM (Firefox, Chromium
builds without H.264), which the dialog says; no WebCodecs, no button. Sizes
are 16:9 (1920×1080), 9:16 (1080×1920, the default) or 1:1 (1080×1080), at
at most about 8 Mbit/s for 1080p (variable rate, a keyframe every 2 s), so a
clip stays under some 25 MB and is far smaller on a small KB. The clip opens on a 1 s card with
the Cartographer mark and the KB name (frame 0, so the thumbnail a messaging
app shows is the logo, not a black frame), then the replay at its own pace
(8 to 20 s) with the KB name, the date being replayed and the concept count
(no node labels), 1.5 s on the full graph, and a 2.5 s end card.

## Selection, search and the reading panel

A selected concept is the orbit's pivot: dragging turns the graph around it,
while it stays centred in the strip the panels leave visible, and everything
outside its neighbourhood recedes. The skills, agents and hooks that reference
concepts are drawn as diamonds linked to them; clicking one opens it on the
Artifacts panel (D286). The legend colours nodes by Map, as the rail does (there is no community mode), never by
lint findings: on a real KB a finding colour painted most of the graph one
colour, and a KB's health is read on the Health panel (D307). The legend folds to its
actions and counts, remembered per browser (`cartographer.panel.legend`). Ctrl/Cmd+K searches titles and ids at once and, after a
pause in typing, the full text through the `search` tool, showing the excerpt
that matched; it is the way to a concept, and there is no concept list beside
the canvas. The brand in the top bar returns to the atlas on *All*, nothing selected; Meridian's version
sits at the foot of the rail (a button: it opens the release history), and the connection status appears only when the
server is unreachable. The rail lists the KB's Maps and Journals in two
groups, *All* first, each with its count; a Map with a `description` shows it
on a second line, cut to one line, and as the row's tooltip; a click always opens the Atlas on
that Map, and the rail marks a Map only while the Atlas is open (Work, Activity
and Health filter by Map inside the page).

The reading panel folds the concept's outline into *On this page*, drops the
body's leading title (the header shows it) and hides a trailing links section
that lists nothing the *Links* tab does not already show (D287). The *Links*
tab lists links by title — *Links to*, *Linked from*, and *Used by* for the
artifacts that reference the concept.

## The reading panels and Activity

Activity, Work and Health are reading panels built from one page kit (D339):
a header that says the answer in a sentence with its count in bold (long
explanations behind a *?*), an open hero with no box around it — large
figures, a chart where there is a series, and filters as pills (a pressed one
lights up in its Map's colour) — then dense rows. They share one width, Map colours mark every
row, and nothing is said twice: a count in the title is not repeated in the
band, a section with nothing in it is left out rather than shown empty, and an
empty answer is said in one line with a check.

The **Activity** panel is `changes_since` for the reader: the concepts changed
in the last day, week, month, quarter, year or ever (up to 500). With a Surveyor on the KB (D1985: at least one run
reported for it in the `components` read, or a change made by a Surveyor) it has two tabs beside the window selector,
**Users** and **Surveyor** (the control is labelled "Activity of"; the window is shared, the tab is local state and not
in the URL); without one there is no control and the page is Users.

**Users** (title "What users changed") is the people's changes. A change whose authors are all Surveyor authors
(`surveyor/<perimeter>/<replica>`) is left out, and a shared one shows its human authors only; there is no Surveyor tag on a
row. A concept is *edited*, *new* or *reorganised* (moved, superseded, removed) by its latest content change
(`last_edit_at`, `added`), and one only the background repair touched is *maintenance*, hidden unless the reader
ticks the Maintenance chip. The hero has five figure tiles (*New*, *Edited*, *Reorganised*, *Retired*, *Touched*, the
distinct concepts changed), a **When** strip, and the filters as chips: *Where* (one per Map, with its count) and *Who*
(one avatar per author, busiest first, when there is more than one, and the Maintenance chip). The strip is a stacked
smooth area per kind over hours, days, weeks or months by window size, drawn from the concepts of the answer; hovering it
shows a card with the time, one row per kind and the total. A concept the KB retired (`GET .../retired`) wears its
status instead of the kind of change, says what replaced it, why and where it was (D1146), and is counted in *Retired*.
Below the hero the timeline groups the concepts by the day each one last changed, newest first, one row each on a rail
in its Map's colour: time, title, Map, the kind of change when it is not a plain edit, the first recorded reason
(upkeep reasons dropped when there is another) and the author of that time (`last_author`; every author of the window when
the server sends none), with the window's earlier authors apart, muted, as "also" (when the newest change was the Surveyor's the
row names no one as its author and the people are "also"). Changing the window keeps the current answer on
screen, dimmed, until the new one arrives. A window with no change shows a quiet notice with a button to the next wider
window in place of the hero, followed by *Earlier*: the newest 20 earlier changes on the same timeline, read in the same
round as the window.

A row does not open the page: clicking it opens, under it, the concept's diff over the window
(`GET /api/ui/v1/kbs/{kb}/diff`, warmed when the pointer reaches the row; D2436). The diff names the
revisions it runs between and lists each file of the concept folded to its path, status and +/− counts; a file opens its
changed lines with three lines of context, the rest folded. Each file has two icon buttons in a fixed place: *view file*
(the whole file as it is at the end of the span; disabled for a binary or a deleted file) and *open page* (the page in the
inspector; disabled when the page is gone). The inspector's × returns to the page it was opened from, with the row's diff
open again. A static export has no diff route (its key is a time span, `demo/export.mjs`): the row then opens the page, as before.

Under the timeline, the *Journal* section shows the tail of the KB's log
(`log_append`) grouped by day under the same day headings and drawn on the same rail, one entry per
`## <timestamp>`: its time and a node coloured by the Map of the first concept ID the entry names. A tool line
(`concept_patch: map/id`) is one compact line whose concept opens; an agent's note shows its first line as the lead,
the rest clamped with a Show more, as written and not rendered as Markdown.

**Surveyor** (title "What the Surveyor did", D2437) is the runs of this KB: the server keeps the last 20 per perimeter in memory, and its persisted
daily counters (`GET /api/ui/v1/kbs/{kb}/surveyor-history`, `control-plane.md` §Surveyor runs and alarms) reach back 90 days. The hero has five tiles: *Runs* (failed ones named in its
tooltip), *Pages written* (created plus changed, counted from the Surveyor's commits, which are durable, so right for
every window), *Tokens*, *Tokens wasted* (spent by runs that wrote no page) and *Last run*; a **When** strip of the
runs per day by task, with failed ones apart; and the chips *What* (the task: poll, ingest, doctor, repair, synthesis)
and *Where* (the Maps of the pages it wrote). When the counters reach back to the window's start the Runs, Tokens and failed figures are exact and carry no note;
otherwise (a window that starts before the server began counting, 1y and All, an older server, or a caller that does not see the KB whole,
answering 404) they count the kept runs, and when the window starts before the oldest kept run or a perimeter holds exactly 20 the Runs
tile says "since <date>" (the first day of the counters when the server answered them, else the oldest kept run), after any failed count
in its tooltip. Under the hero, a **Runs per day** trend draws one column per day of the window (at most 90) from the counters, stacked ok,
skipped and failed, with the same numbers in a table under "Runs per day as a table"; a server with no data directory adds "Kept in memory
only: a restart forgets it." Below, the runs are grouped by day, newest first,
every day open: each run is a head row on the rail in its task's colour (red when it failed or exhausted its budget)
with "<Task> run", an outcome pill, the duration, the number of pages it wrote ("nothing written", or "N pages, M new"),
the error when it failed, a bar for its tokens on the window's scale and its replica's avatar. The pages it wrote hang
under it as Users rows, each with its own diff, whose span is the run (a minute of slack either side). Runs carry no
page of their own: the pages of a run are the window's changes whose author is a Surveyor named by the run's replica
(the exact path segment) and that carry the run's id (the `Surveyor-Run` trailer of the commit, returned per concept by
`changes_since` as `surveyor_runs`; a change carrying other ids is never matched by time) or, when a change carries no id,
whose time falls inside the run (start to start + duration, 5 s of slack for the two clocks); a page is listed under one
run only, the newest that claims it. No wire field carries them, so a concept
someone changed after the run is listed under that author on Users, not under the run (the changes route keeps each
concept's newest change). What and Where narrow the runs (Where keeps the runs that wrote a page in that Map and only
those pages). Ages are worded against the server's clock (`server.now` of the read), not the browser's. Work carries
nothing of the Surveyor: its replicas, budgets and alarms are in Health.

Below it, **Report candidates** (D1925) lists what the Surveyors noticed that a person might report to the
Cartographer project, per Surveyor: the kind in words (tool error, protocol mismatch, contract mismatch), the tool and the
code, how many times it was seen and when it was last seen (the server's stamp, worded against the server's clock). It is
read from `GET /api/ui/v1/feedback/candidates`, which is server-wide and already filtered by what the caller sees whole;
the Atlas shows the candidates that name the picked KB or none, starts blank when the KB changes, and reads the
list again every minute while the tab is visible (candidates live in the server's memory and change without a commit). The section stands on
its own, not inside the Surveyor tab: a protocol mismatch can be held with no run reported. Each row has a
**Draft report** button: it asks `GET /api/ui/v1/feedback/candidates/draft?id=` (a `GET`, pure computation: the Atlas
stays read-only and no model runs) and opens, under the row, the redacted title and body in read-only fields, the
duplicate-search link first (GitHub destinations only), then **Open the report form**, a link that opens in a new tab
(`target="_blank"`, `rel="noopener noreferrer"`; only an `http(s)` address is ever linked), and the sentence "Nothing has
been sent: review the text, then submit it yourself." When the destination's URL carries the title only (the body is too
long for a URL) the body has a **Copy the text** button. Nothing is opened or navigated on its own. The section is absent
with no candidate, and when the operator set `feedback.destination: off` (the routes answer `404` `feedback_off`); any other
failure of the read (a `5xx`, a `404` after a restart) keeps the last list and tries again with back-off, and a draft that fails says so and
can be asked for again.

## Work and component status

The **Work** panel is where a person answers or decides (D302, D948). It is `work_list` for the reader:
the concepts in an open phase, the concepts that are work by their `reason` (open contradictions, open gaps,
pages past their `review_after`) and the unchecked items, to which it adds what has no page of its own, the
searches that found nothing and the doctor's proposals. The band filters by Map (*Where*), by column and by
staleness, each with its count; there is no text filter. The board lays the work out by
column, in the order work moves: *to resolve* (an open contradiction: `commit_gate` blocks until someone decides
which page holds), decision-needed, blocked, in-progress, open, *to answer* (the open gaps, `missing_context` and
`open_question`, and the searches of `kb_status.search_misses` that found nothing; one that finds something now
leaves the column and is listed under *Answered since*, D319), proposed, *to review* (a page past its `review_after`
that is neither open by its status nor finished), *to decide* (the proposals of `kb_review`, `observation` items
included, `GET /api/ui/v1/kbs/<kb>/maintenance/review`), *to ingest* (pending sources) and *unchecked items* (a
closed concept listed only for them); any other status a map's `open_statuses` names follows. The columns wrap into a grid (at least 300px wide) instead of scrolling sideways, all of one capped height, and a column's cards scroll inside it with a fade where more lies above or below. A card shows its Map, title, type (a contradiction its
kind) and age (stale ones flagged), expands to its items, and opens the concept on the atlas; a search opens
nothing. It is read-only: work changes through the agents' write tools. The pending sources, `kb_status` and the
review list are each optional: without one (a caller that cannot see the whole KB has no `kb_status`) the board
shows the rest. Above the board a strip lists, read-only, the live `cartographer surveyor` processes that declared the KB
(perimeter and state, last run, one bar per model profile with `spent / limit` and its tier, when it was last seen,
its next window; `GET /api/ui/v1/kbs/<kb>/components`), then the Sources whose last poll failed (title, shape, the error,
when it was checked, a link to the concept; `.../feeds`, keyed on the `feed_error` field). On top of the strip
come the Surveyor alarms, one `error` row each with a one-line cause and the server's time (never one a Surveyor declared): an
the alarms the `components` read carries for this KB or for none, in words (silent, degraded, protocol skew, and the ones a
Surveyor reported; an alarm that names another KB is left out), and a replica whose budget is spent (once per replica). Nothing renders when all three
are empty, and a failing or `404` route leaves the page as it was.
When the Surveyors hold report candidates for the KB, a line under the strip counts them and points to Activity
(nothing renders without one, or with feedback off).

The components' live status (D1901) is the read-only answer to "what is deployed and healthy", and it sits at the top of
each component's Settings tab, above its configuration: Meridian (version, start, the protocol it speaks and the range
it serves), Compass (the machines that reported, their version and last sync) and, for the picked KB, the Surveyor
(per perimeter tab: its health state, whether the registry expects it, its replicas against `min_replicas` with version,
protocol and skew in words, tasks, state, last beat, budgets and next window, its recent runs and its alarms; an alarm
tied to no KB shows its code and time only; with nothing deployed or expected it says so and links here). A read that
fails or answers `404` (an older server) leaves the block out and the configuration stays. It starts nothing. The old
`panel=components` link lands on Settings.

## Health

The **Health** panel (D338, D365, D947, D948) shows what is wrong with the pages and nothing else: the lint's
findings. What a person has to answer or decide is in Work. One read-only line under the lede says
which Surveyor maintains the KB, who repairs it (that Surveyor, or Meridian) and when a doctor session last closed
("Maintained by team-a (2 replicas, running) · repairs by team-a · last doctor 2026-01-01 · next due 2026-01-15"); it
is upkeep, not a finding, and renders only while a live Surveyor names the KB and the caller sees the whole KB. When
the registry expects a Surveyor that is silent (or short of replicas) a notice line says so, and says that Meridian
is repairing the KB meanwhile when it has taken the repair back; the rail's Health mark lights too. Neither is in the
lint report or in the counts. With a Surveyor holding the repair, the findings that fix themselves name it instead of
Cartographer. The page is about the KB alone, with no tab bar: the issues
are the page, and a link at the bottom, *What Health checks*, shows *What it checks* in its place, with a link back.
The components that serve the KB are in Settings.

*Issues*: the title counts the kinds of issue found ("Cartographer found N kinds
of issues"), the line under it every occurrence and how many pages carry one.
The **page field** draws one square per page, clustered by Map under the Map's
hue. A page with a problem takes the colour of the category of each of its problems (up to four, drawn as halves,
stripes or quadrants); a page without one is dark (the legend names the categories present, and *fine*). A lit
square opens its page, a Map's name filters the page to it (`hmap=` in the URL, one whole-KB
`GET /api/ui/v1/kbs/<kb>/lint` filtered by path, counts over the unfiltered
findings) and pressing it again returns to the KB. Under it the issues are grouped by the category of the check,
in the catalog's order (pages, templates, validity, links, values, maps, artifacts, the KB itself), each category
with its own colour, the same in the squares, the legend and the bars, and folding: one card, a row per category
with its count of kinds, only the first open. A lint finding is a problem and has no
severity (D947): there are no bands of problems and suggestions, no count by severity and no trend. The doctor's
`kb_review` items, observations included, are decisions, and the open contradictions too: both are in Work.
In each category one row per kind, the heaviest first: its name, a bar for its weight against the heaviest row, and
its count in its own unit (pages, maps, files, terms, templates…); a kind
Cartographer fixes by itself says *fixes itself*. Hovering a row lights its pages
in the field. An open row says *What it is* and *To
fix*, then one line per case with its page count; the pages unfold on click,
named by their last segment, and a file that is no page is named without a link.
The rail does not filter here: a Map click
opens the Atlas on it, and the Type and Status filters step aside.

When nothing is found the page keeps its shape and says what was read instead of what was found: the field
turns green, one square per page, and under it one row per family of rules says how many of its rules ran and
found nothing; a family whose rules have nothing to read in this KB (D371) says so instead of claiming a pass.
A row opens *What it checks* (the same view the bottom link opens).

*What it checks* (`GET /api/ui/v1/kbs/<kb>/checks`): how checking works in three steps (fixed rules, no AI; the
sure fixes applied by Cartographer; the rest shown under *Issues*), the result on
this KB (rules that pass, that found something, that have nothing to read here),
then one folded line per category with what its rules read and
what they found. Open, each rule is one line — its name, what it looks for, a
mark when Cartographer fixes it by itself, its count — those that found
something first; a rule that cannot run on this KB is greyed out with its reason
(D371) instead of a zero.

Like the rest of the UI the panel writes nothing. A caller that cannot see the whole KB gets the issues it can
see. The rail marks Health with a dot while there are problems. The `panel=observatory` and
`panel=maintenance` links open Health.

## Artifacts and secrets

The **Artifacts** section, last in the rail, shows what the KB ships to agent
clients. It has tabs, each its own panel in the URL (D1057): **Agent kit**
(`panel=artifacts`: skills, subagents, hooks and MCP descriptors, as tiles with
a detail beside them), **Instructions** (`panel=instructions`: the curated
`instructions.md` shown as its source), **Templates** (`panel=templates`: one
card per type, busiest first, with how many concepts carry it — a button that
opens the atlas filtered to the type — the one-line brief its template asks
for, the frontmatter fields it adds beyond the common ones and the sections a
new page starts with) and **Secrets**. The agent kit and the templates are catalog pages built like the
others (D339): the title counts the artifacts of the tab, the line under it
gives the findings of the tab's artifacts ("No artifact findings" when clean) and says when no client has reported a use yet. There is
no text filter: the hero filters the agent kit by kind (each with its own mark
and colour) and, when there is something to show, to the recently used, the
idle (never used, or not in the last 42 days) or those with findings. Below,
each kind is a section saying what that kind is — and, when all its artifacts
go to the same clients, how many — with one tile per artifact: name, worst
finding, two lines of description, its clients when they differ, and its last
use once any use has been reported. Bundled skills are not listed: they belong
to the binary; skills left out for failing validation are listed above the
catalog.

The **Instructions** tab is not a catalog: the instructions are one text every
client receives as it is, so the page shows the file itself in the frame
Settings shows its YAML in — file name and line count in the head, a copy
button, numbered lines, Cmd/Ctrl-A selecting the file alone — under a line
naming the clients whose instruction file it is written into. A KB without
instructions shows the kind's empty tile. The **Templates** tab lists the
template tiles; a template is not followed by the usage scanner, so it has no
last-use cell, and it offers the atlas filtered to the concepts of its type.
An artifact link from before the tabs (`panel=artifacts&artifact=template/<name>`)
opens the Templates tab with that template, and one to the instructions the
Instructions tab; `artifactPanel(kind)` in `web/src/lib/viewstate.ts` is where a
kind chooses its tab, and a kind nobody routes there lands in the agent kit.

Every kind a tab lists gets a chip (the agent kit) and a section, **whether or
not the KB ships one** (D864): the page is also how a reader learns what a KB
can provide to its agent clients. An empty kind is an outline tile where its first artifact would go (D948): what the kind
is, where its files go in the KB (`skills/<name>/SKILL.md`, shown as text), the clients that receive it or "Stays in the KB: no client receives it" for a
template, and a *Docs* link to the page that explains it on GitHub (the
repository's `main`, in a new tab). The kinds, their order, paths and docs come
from Meridian (`kinds` in `GET …/artifacts`, from `contract.Kinds`); the
blurb, the glyph and the colour of a kind are the page's own, and a kind it does
not know gets a neutral glyph and no blurb. A *Show* slice hides the
empty kinds, so "no match" still reads as no match, and a KB with nothing at all
shows the empty kinds of the tab instead of a page-level empty state. Against a server
that sends no `kinds` the page behaves as before: only the kinds that have an
artifact, and the page-level empty state.

Each client of an artifact carries its `mode` (D1697), the answer of the resolver a sync runs: `native` is the plain
case and shows no tag; `degraded` (an agent a client without subagents receives as a skill), `skipped` and
`unverified` show a tag whose title is the reason (`clients[].reason`). A requirement on an artifact the KB does not ship
reads `unverified`, "depends on another KB": it may come from another KB bound to the same client. The kind tiles list
the clients that receive agents as skills too. Against a server that sends no `mode` the page shows the names alone.

Selecting a tile opens the artifact beside the catalog, as the reading panel
opens beside the atlas, with a close button; on a narrow screen it takes the
whole width with a way back. The detail gives its description, its signature,
content hash and last use as one line of pills, the clients sync writes it to
as a sentence, and its files: Markdown rendered (frontmatter as a light table
without the name and description the header already shows, list values such
as `tools` as chips folded past eight, nested values as a folded YAML block),
anything else as plain text, a binary or over-256-KiB file named but not shown.
Its findings are listed under **Findings**. A skill, agent or hook lists the
concepts it reads, each opening on the atlas. The selection is in the URL
(`panel=artifacts&artifact=<kind>/<name>`, or `panel=templates&artifact=template/<name>`). The section exists only for a
principal that can read the whole KB, since artifacts are whole-KB resources
(D238); the rail entry carries no count.

The **Secrets** panel lists the KB's `secrets/*.sops.yaml` files (D708): per
file its path, value count, last change and age recipients, then one row per
value — its JSON pointer, its type and the concepts whose `secret_refs` name it —
with the values masked. Key names are readable without a key, as they are in
git. Pasting an age identity (`AGE-SECRET-KEY-1…`) and pressing *Decrypt* opens
the values **in the browser**: Meridian only serves the ciphertext, never sees
the key and never runs sops. Each value can then be shown or copied; *Lock*, closing
the panel or switching KB forgets them, and the identity itself is not kept
after the decryption. A key that is not a recipient of any file is reported as
such. A KB with no secrets says where a file goes (`secrets/<name>.sops.yaml`,
from the `kind` the route sends, D864) and links the docs. Like the Artifacts
panel it exists only for a principal that can read the whole KB.
