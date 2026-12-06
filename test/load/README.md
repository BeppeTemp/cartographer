# test/load: a hand-run load harness

Run by hand on a quiet build host, **never in CI**: no workflow and no `make` target runs it, and
`go test ./test/load` only runs its unit tests. It imports nothing from `internal/` (the tests apart): it
drives the built binary (`make build` first; the harness never builds) through HTTP and the CLI.

The server it starts gets a throwaway `HOME` and a built environment (`HOME` and a fixed `PATH`, nothing
inherited, so no `CARTOGRAPHER_*` variable and not the real home), a loopback port other than the default,
and KBs named `kb-0001`... under one root, with no network remote. The generated config leaves
`maintenance.auto_repair` at its default and turns the update check off.

## Commands

```
go run ./test/load gen      -kbs 50 -root /tmp/load      # only generate
go run ./test/load probe    -kbs 3 -bin bin/cartographer # one quick pass, printed
go run ./test/load phase-a  -kbs 50,100,300 -bin bin/cartographer -out load-report
go run ./test/load phase-a  -quick                       # N=20, 5 s wait: checks the harness
```

Phase A (many KBs, one client) measures `initialize.instructions` with and without `?provisioned=1`,
`tools/list`, the managed block, `/health` (anonymous and with a token, cold and warm, at +5 s and +90 s),
startup, the first `kb_status` of every KB and RSS, and leaves `report.md` and `report.json` in `-out`. Its
numbers are the acceptance of a change's 300-KB criterion.

Phase A prints the numbers and states no threshold; it exits 0 whenever it measured. The thresholds belong
to the changes that adopt it.

## Flags

Shared by `gen`, `probe` and `phase-a`:

| Flag | Default | |
|---|---|---|
| `-kbs` | 10 (`phase-a`: `50,100,300`) | number of KBs (`phase-a`: a comma-separated list) |
| `-concepts-min`, `-concepts-max` | 200, 2000 | concepts per KB, drawn per KB from the seed |
| `-root` | a new temp dir, printed | root of `gen` and `probe` (`phase-a` uses `<out>/n-<N>`) |
| `-seed` | 1 | the same seed writes the same content |
| `-remote-share` | 0.3 | fraction of KBs with a local bare `origin` |
| `-instructions-share` | 0.1 | fraction of KBs with an `instructions.md` of 1-4 KiB |
| `-workers` | 8 | KBs built in parallel |

`probe` and `phase-a`: `-bin` (default `bin/cartographer`). `probe`: `-timeout`.
`phase-a` only: `-out` (default `load-report`), `-quick`, `-wait-early` (5 s), `-wait-late` (90 s, after the
one-minute startup repair delay has fired), `-keep` (keep each N's KBs; by default only `server.log` stays),
`-timeout` (wait for ready, 30 min).

## What phase A records, per N

startup (first `/health` answer, `/ready`); `/health` anonymous and with the token, the first call (cold) and
the median of ten more (warm), at `-wait-early` and `-wait-late` after ready; bytes of
`initialize.instructions` without and with `?provisioned=1`, and of `tools/list`; bytes of the managed block a
provisioned client writes (`connect claude` then `sync` under the throwaway home; `n/a` with the reason when
it cannot be read); the first `kb_status` of every KB (p50, p99) and a warm second pass (p50); RSS before and
after the first pass, peak RSS and CPU time. `report.json` also holds the binary's `version`, the host's CPU
count and memory and the settings. Paths never appear in the report.

## Example report (placeholder figures)

| KBs | startup first answer | startup ready | /health early | /health late | initialize B | initialize B provisioned | tools/list B | managed block B | first kb_status p50 | first kb_status p99 | warm kb_status p50 | RSS before / after kb_status MiB | peak RSS MiB | CPU s |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 50 | 120 ms | 4.0 s | 2 ms / 1 ms ; 3.0 s / 800 ms | 2 ms / 1 ms ; 40 ms / 30 ms | 9000 | 700 | 38000 | 5100 | 50 ms | 120 ms | 5 ms | 100 / 300 | 320 | 12.0 |

Health cells read `anonymous cold / warm ; token cold / warm`.
