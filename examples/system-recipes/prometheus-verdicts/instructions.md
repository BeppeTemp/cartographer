A group is one responsibility of the system: a service or a class of hosts. Its unit carries one line per signal,
`<signal>: <verdict>`, and one per alert rule, `alert <name>: <verdict>`. A verdict is one word of the scale `ok`,
`watch`, `no data`, `bad`, from best to worst. There are no values: a line changes only when its verdict does.

The targets are the pages the plan's ownership table says own that service's state: a service page, an environment
page, and the group's existing gap pages `gaps/verdict-<group>-<line>`. Extract the verdict lines into the dated state
section. Verify that the section states the Observed block with its date and that every line that moved towards `bad`
has its history line in an open gap, or on the service page when no gap is a target. The executor is `any`.

The loop writes the targets and nothing else, except a new `Contradiction` in the Map of a target: a gap is created
only when another gap page (a `gaps/` target) makes `gaps` that Map. Never ask for a write to a page that is neither.

Copy these rules into the body word for word, for every group:

- For each line of the Change that moved towards `bad`, add `<date> <line>: <from> -> <to>` under `## History` of the
  gap `gaps/verdict-<group>-<line>` (group and line in lowercase, every other character a hyphen) when it is a target;
  set `resolution_status: open` if it is resolved. If it is missing, create it as an `open_question` Contradiction
  whose `involves` is the service page, with `index_entry: true`, only when a `gaps/` page is a target; otherwise
  write the history line under `## History` of the service page and leave the gap to the next unit.
- For each line that moved towards `ok`, add the same history line if the gap is a target, and create nothing.
- On a first observation nothing has moved: treat a line that is not `ok` as moved from `ok`.
