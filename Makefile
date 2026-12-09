.PHONY: help build test race vet fmt fmt-check run run-http smoke smoke-http docker docker-smoke docker-surveyor docker-surveyor-smoke clean e2e e2e-nightly e2e-upgrade usage-test demo-image demo-smoke demo-worker-test demo-tf-check helm-check test-install test-linux worktree-add worktree-rm worktree-clean dev gate decisions-index changelog-areas decisions-new codemap runs-where settings-example openapi web web-test web-perf web-check e2e-web hero vulncheck lint-workflows signoff signoff-platform web-gate check check-run check-hosted guards guards-run ready ready-chain land land-status requeue status unlanded issues issue test-rerun
VERSION ?= $(shell git describe --tags --always 2>/dev/null || echo dev)

# gofmt takes paths, and `gofmt -l .` walks every hidden directory — including
# .worktrees/, where a sibling plan's subagent is working. That made `make gate`
# fail on someone else's unfinished code and `make fmt` rewrite it, which is
# exactly what the cartographer-implement-plan mandate forbids. Naming the two directories
# that hold this module's Go code scopes both targets correctly, and unlike
# `git ls-files` it still sees a file that has been written but not yet staged —
# a gate that passes locally and fails in CI is worse than no gate (D209).
GO_DIRS = cmd internal docsfs.go

# The tests `race` runs under the race detector, by name; `test-rerun` runs them again.
RACE_RUN = Race|Concurren
comma := ,

# The flaky Go tests out of the verdict while they are fixed (test/quarantine.tsv,
# scripts/quarantine.sh, D2294): `-skip '^(A|B)$'`, or nothing, on every
# `go test` of test, race, test-rerun and check-run. One -skip over every package is exact
# because a quarantined name is unique in the module (internal/repodocs/quarantine_test.go).
# $(shell) drops the script's exit code (make 3.81 has no .SHELLSTATUS), so QUARANTINE_NOTE,
# the first line of those four targets, runs it again and fails the target on a list that does
# not parse: a broken list must not silently skip nothing.
QUARANTINE_RE := $(shell scripts/quarantine.sh --skip 2>/dev/null)
QUARANTINE_SKIP = $(if $(QUARANTINE_RE),-skip '$(QUARANTINE_RE)')
QUARANTINE_NOTE = @n=$$(scripts/quarantine.sh --count) || exit 2; [ "$$n" = 0 ] || echo "quarantine: $$n test(s) skipped (test/quarantine.tsv)"

help: ## Show this message
	@grep -E '^[a-zA-Z_-]+:.*##' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*##"}; {printf "  %-12s %s\n", $$1, $$2}'

build: ## Build the binary into bin/cartographer
	go build -ldflags "-X main.version=$(VERSION)" -o bin/cartographer ./cmd/cartographer

test: ## Run all tests
	# 20m, not go test's default 10m: internal/mcpserver alone takes ~10m on the
	# Windows runner (git is slow there), and the timeout then kills the package.
	$(QUARANTINE_NOTE)
	go test -timeout 20m $(QUARANTINE_SKIP) ./...

race: ## Run the concurrency tests (name contains Race or Concurrent) under the race detector
	# A data race seldom fails an assertion: only -race reports it. The whole
	# suite under -race is several times slower, so only the tests written to
	# exercise concurrency run here; name a new one accordingly. Only the packages
	# that hold one are built under -race: building all of them cost more than running.
	$(QUARANTINE_NOTE)
	@pkgs=$$(grep -rlE --include='*_test.go' '^func (Test|Example|Fuzz)[A-Za-z0-9_]*(Race|Concurren)' cmd internal | \
	  xargs -n1 dirname | sort -u | sed 's|^|./|' | tr '\n' ' '); \
	if [ -n "$$pkgs" ]; then echo "go test -race -count=1 -run '$(RACE_RUN)' $(QUARANTINE_SKIP) $$pkgs"; \
	  go test -race -count=1 -run '$(RACE_RUN)' $(QUARANTINE_SKIP) $$pkgs; fi

# The targeted retry of `make signoff` (scripts/signoff.sh step 4c): the packages of the Go
# tests a red run named (RERUN_PKGS, comma-separated), whole, once more and uncached;
# RERUN_RACE=1 runs their concurrency tests under the race detector, as `race` does.
test-rerun:
	$(QUARANTINE_NOTE)
	go test -count=1 -timeout 20m $(if $(RERUN_RACE),-race -run '$(RACE_RUN)') $(QUARANTINE_SKIP) $(subst $(comma), ,$(RERUN_PKGS))

vet: ## Run go vet (also for Windows, macOS and 32-bit ARM, the targets of .goreleaser.yaml: the platform jobs skip PRs outside platform-specific code, so a PR catches its compile errors here)
	@# The four platforms are independent, so they vet in parallel (a serial run was minutes of the
	@# Linux leg); the recipe fails if any of them fails. internal/repodocs/vet_targets_test.go reads these lines.
	@rc=0; d=$$(mktemp -d); \
	go vet ./... >$$d/linux 2>&1 & p1=$$!; \
	GOOS=windows go vet ./... >$$d/windows 2>&1 & p2=$$!; \
	GOOS=darwin go vet ./... >$$d/darwin 2>&1 & p3=$$!; \
	GOOS=linux GOARCH=arm GOARM=7 go vet ./... >$$d/linux-arm 2>&1 & p4=$$!; \
	i=0; for p in $$p1 $$p2 $$p3 $$p4; do i=$$((i+1)); n=$$(echo linux windows darwin linux-arm | cut -d' ' -f$$i); \
	  wait $$p || { rc=1; echo "vet $$n failed:"; sed "s/^/vet $$n: /" $$d/$$n; }; done; \
	rm -rf $$d; exit $$rc

fmt: ## Format the code with gofmt
	@gofmt -w $(GO_DIRS)

fmt-check: ## Fail if anything is not gofmt-clean (part of the gate)
	@out=$$(gofmt -l $(GO_DIRS)); \
	if [ -n "$$out" ]; then \
		echo "gofmt: these files are not formatted — run 'make fmt':"; \
		echo "$$out"; \
		exit 1; \
	fi
	@echo "gofmt: clean"

run: build demo-kb ## Start the stdio server with a demo KB
	./bin/cartographer serve --kb ./demo-kb

run-http: build demo-kb ## Start the HTTP server on 127.0.0.1:39273 with a demo KB
	./bin/cartographer serve --kb ./demo-kb --http 127.0.0.1:39273

demo-kb: ## Create the demo KB `run`, `run-http` and `smoke` serve (serve never creates one, D906)
	@test -d demo-kb || ./bin/cartographer kb create demo-kb --no-remote --local --data . >/dev/null

smoke-http: build ## HTTP flow smoke test: creates KB, archives, dossiers via MCP
	@./test/smoke/http.sh

smoke: build demo-kb ## Build + quick stdio test
	@# stdin is held open past the request: in MCP stdio the client owns the
	@# pipe's lifetime, and the server tears the session down on EOF. Closing
	@# it immediately (a bare `echo |`) races the response out of existence.
	@{ echo '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"smoke","version":"0"}}}'; sleep 1; } | \
		./bin/cartographer serve --kb ./demo-kb 2>/dev/null | \
		grep -q '"protocolVersion"' && echo "smoke: OK" || (echo "smoke: FAIL" && exit 1)

# Every Node target reinstalls web/node_modules from the lockfile (`npm ci` wipes
# it first). A CI leg that runs several targets installs once, explicitly, and
# passes `NPM_CI=` (empty) to the targets so none repeats it.
NPM_CI ?= npm ci --silent &&

# The bundle's source hash counts git-tracked files only: a file under web/ that is not added yet
# would build a bundle whose provenance names other sources than the ones that land.
web: ## Build the embedded Atlas UI bundle into internal/webui/dist (needs Node, see web/.nvmrc)
	@u=$$(git ls-files --others --exclude-standard -- web/ 2>/dev/null); [ -z "$$u" ] || { \
		echo "web: untracked files under web/ (git add them first, the bundle hashes tracked files only):"; \
		echo "$$u"; exit 1; }
	@cd web && $(NPM_CI) npm run build
	@go run ./internal/webui/gen ./web ./internal/webui/dist

web-test: ## Run the frontend unit/component tests (needs Node)
	@cd web && $(NPM_CI) npm test

# The wall-clock budget of the 2,000-node fixture, alone: one worker, nothing else
# running (#1744). `make signoff` runs it after the Windows leg has finished.
web-perf: ## Run the frontend wall-clock budget test alone, in one worker (needs Node)
	@cd web && $(NPM_CI) npm run test:perf

# A clean locked build from the committed lockfile, plus one check on the
# provenance manifest. It deliberately does NOT diff the rest of the bundle:
# Vite output is not byte-stable across Node patch releases, so comparing it
# would fail for reasons unrelated to the change. The manifest is a hash of the
# sources and is byte-stable, so this catches a manifest edited by hand, while
# internal/webui's Go test catches sources changed without a rebuild. The
# budget script fails the job when the compressed bundle outgrows 700 KiB.
web-check: web ## Clean locked frontend build + provenance and size-budget checks (CI only; needs Node)
	@git diff --quiet -- internal/webui/dist/provenance.json || { \
		echo "web-check: provenance.json does not match the sources it claims."; \
		git --no-pager diff -- internal/webui/dist/provenance.json; \
		exit 1; \
	}
	@cd web && npm run --silent budget
	@echo "web-check: OK"

# Not part of gate: it needs Node and Playwright's Chromium, and gate stays
# Go-only (D227). The harness builds the binary itself and tests it serving
# its embedded bundle, never Vite's dev server (D228).
e2e-web: ## Browser-level Atlas UI suite against the built binary (needs Node + `npx playwright install chromium`; E2E_WEB_ARGS passes Playwright flags)
	@cd web && $(NPM_CI) true
	@web/e2e/run.sh $(E2E_WEB_ARGS)

# Records the README animation (D330) into ./hero.webp, a gitignored preview:
# headless and without a GPU, on a virtual clock (D790). The README's copy is
# recorded by the `hero` workflow on each release that changes web/ and lives on
# the readme-assets branch; hero.spec.ts itself runs in e2e-web.
# SPEC=surveyor records the second animation, a real Surveyor at work, to ./surveyor.webp.
hero: ## Record the README's Atlas animation to ./hero.webp, or SPEC=surveyor ./surveyor.webp (needs Node, Chromium, ffmpeg, img2webp; no GPU)
	@cd web && $(NPM_CI) true
ifeq ($(SPEC),surveyor)
	@HERO_SPEC=surveyor.spec.ts HERO_OUT=$(CURDIR)/surveyor.webp HERO_PREPARE=$(CURDIR)/web/scripts/demo-surveyor.mjs web/scripts/record-hero.sh
else ifeq ($(SPEC),)
	@web/scripts/record-hero.sh
else
	$(error SPEC must be empty or surveyor)
endif

docker: ## Build the Docker image
	docker build -t cartographer .

docker-smoke: docker ## Build the image, then check its tools, user and a served write (test/smoke/image.sh, D995)
	test/smoke/image.sh cartographer

docker-surveyor: ## Build the Surveyor image (the `surveyor` stage, D1440)
	docker build --target surveyor -t cartographer-surveyor .

docker-surveyor-smoke: docker-surveyor ## Build the Surveyor image, then check its tools, user and entrypoint (test/smoke/surveyor-image.sh)
	test/smoke/surveyor-image.sh cartographer-surveyor

DEMO_IMAGE ?= cartographer-demo
# Override with DEMO_BASE=cartographer (after `make docker`) to test the working tree.
DEMO_BASE ?= ghcr.io/beppetemp/cartographer:latest

demo-image: ## Build the live-demo image (D751) on the released server image
	docker build -f deploy/demo/Dockerfile --build-arg BASE=$(DEMO_BASE) -t $(DEMO_IMAGE) .

demo-smoke: demo-image ## Run the demo image: read ok, write refused on both KBs, docs search answers, no token 401
	deploy/demo/smoke.sh $(DEMO_IMAGE)

demo-worker-test: ## Test the demo Worker's routing and cache logic, Node only
	node --test deploy/demo/worker.test.mjs

demo-tf-check: ## terraform fmt + validate of deploy/demo (no credentials)
	cd deploy/demo && terraform fmt -check && n=0; until terraform init -backend=false -input=false >/dev/null; do n=$$((n+1)); [ $$n -ge 3 ] && exit 1; echo "terraform init failed ($$n/3), retrying" >&2; sleep 10; done; terraform validate

helm-check: ## helm lint + template of deploy/helm/cartographer and the assertions of test/helm/run.sh (not part of gate, D1441)
	@command -v helm >/dev/null || { echo "helm is not on PATH: scripts/install-helm.sh <dir> installs the pinned release" >&2; exit 1; }
	@test/helm/run.sh

# The security tooling of .github/workflows/security.yml (D1020). Not part of
# gate: gate stays offline and deterministic on a fixed commit, while these need
# the network and answer from a database that changes under an unchanged tree.
# The versions are pinned: Dependabot does not read them, bump them by hand. zizmor's
# is in .github/pip/zizmor.txt, with the hash of every file (regenerate: .github/pip/README).
GOVULNCHECK_VERSION ?= v1.9.0
ACTIONLINT_VERSION ?= v1.7.12
ZIZMOR_VENV ?= bin/zizmor-venv

vulncheck: ## Known-vulnerability scan of the Go module graph (govulncheck; needs network)
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

# zizmor is installed from .github/pip/zizmor.txt, which carries a hash per file, into
# a virtualenv; it reads .github/zizmor.yml, where every suppression carries its reason. actionlint runs
# without its shellcheck integration: the result must not depend on whether the
# host has shellcheck, and the scripts' info-level notes predate this target.
lint-workflows: ## Lint .github/workflows with actionlint and zizmor (needs network and python3)
	go run github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION) -shellcheck=
	python3 -m venv $(ZIZMOR_VENV)
	$(ZIZMOR_VENV)/bin/pip install -q --require-hashes --only-binary=:all: -r .github/pip/zizmor.txt
	$(ZIZMOR_VENV)/bin/zizmor --min-severity low .github/workflows

clean: ## Remove bin/ and demo-kb/
	rm -rf bin/ demo-kb/

e2e: ## Run deterministic HTTP/CLI end-to-end scenarios
	@./test/e2e/run.sh

e2e-nightly: ## The e2e scenarios plus the optional ones (not the upgrade, make e2e-upgrade): the acceptance battery's uncovered rows, run every night
	@./test/e2e/run.sh --optional

e2e-upgrade: ## Upgrade a client from the previous stable release to this build and sync (E2E_UPGRADE_FROM=<ref>, E2E_UPGRADE_ONLINE=1)
	@./test/e2e/run.sh --only 26_upgrade_from_previous

usage-test: ## Run a headless agent through seven tasks on a binary, the verdict from assertions (BIN=<binary> TASKS=<names> MODEL=<id> KEEP=1); a maintainer's session, never CI
	@BIN="$(BIN)" TASKS="$(TASKS)" MODEL="$(MODEL)" KEEP="$(KEEP)" ./test/usage/run.sh

test-install: ## Run the network-free install.sh/Cask upgrade-repair suite and the .goreleaser.yaml guard
	@./test/install/run.sh
	@./test/install/goreleaser_guard.sh

test-linux: ## Run setup and the service verbs in containers with no systemd (needs Docker)
	@./test/linux/run.sh


# Isolated worktree for one plan branch. Every agent client shares the
# filesystem with its own subagents, so isolation is not free anywhere: these
# two targets are the single client-neutral way to get it, and they are why the
# cartographer-implement-plan skill no longer carries four copies of the same git commands.
# BRANCH_PREFIX is feat by default; EXP=1 makes it exp, the long lane's branch (D1454, CONTRIBUTING.md §Experiment branches).
BRANCH_PREFIX = $(if $(EXP),exp,feat)

worktree-add: ## Isolated worktree for a plan branch (from upstream/main when that remote exists, else origin/main): make worktree-add SLUG=my-change [EXP=1 for exp/<slug>]
	@test -n "$(SLUG)" || (echo "worktree-add: SLUG is required" && exit 1)
	@./scripts/upstream-repo.sh --require-remote >/dev/null
	@base=origin; git remote get-url upstream >/dev/null 2>&1 && base=upstream; \
	git fetch --no-tags $$base main && git worktree add -b "$(BRANCH_PREFIX)/$(SLUG)" ".worktrees/$(SLUG)" $$base/main
	@echo "worktree: $(CURDIR)/.worktrees/$(SLUG) on $(BRANCH_PREFIX)/$(SLUG)"

worktree-rm: ## Remove a plan worktree and its stale local branch: make worktree-rm SLUG=my-change (the branch is read from the worktree: feat/ or exp/)
	@test -n "$(SLUG)" || (echo "worktree-rm: SLUG is required" && exit 1)
	@test -d ".worktrees/$(SLUG)" || (echo "worktree-rm: no worktree at .worktrees/$(SLUG)" && exit 1)
	@./scripts/lander-guard.sh ".worktrees/$(SLUG)"
	@br=$$(git -C ".worktrees/$(SLUG)" branch --show-current); \
	git worktree remove --force ".worktrees/$(SLUG)"; \
	test -z "$$br" || git branch -D "$$br" 2>/dev/null || true
	@echo "worktree removed: .worktrees/$(SLUG)"

worktree-clean: ## Remove the worktrees, local and fork branches of merged PRs, each checked against its PR: make worktree-clean [DRY=1]
	@./scripts/worktree-clean.sh $(if $(DRY),--dry-run)

# The live session's instance (the cartographer-develop-live skill): Go rebuilt and restarted on
# change, the UI hot-reloaded by Vite. DATA is copied, never served in place.
dev: ## Live instance from this worktree: make dev [DATA=<data dir>] [TESTKBS=0] [API_PORT=39280] [UI_PORT=5173]
	@DATA="$(DATA)" TESTKBS="$(TESTKBS)" API_PORT="$(API_PORT)" UI_PORT="$(UI_PORT)" ./scripts/dev.sh

# Deliberately Go-only: a contributor changing Go code must not need a Node
# toolchain. The committed UI bundle is kept honest by a pure-Go staleness test
# in internal/webui, which runs here; building and testing the frontend is the
# `web` CI job's business (D227).
gate: fmt-check vet test race ## Everything that must be green before a PR is opened
	@echo "gate: OK"

# The fast tier an implementer runs on every iteration (safe in parallel): fmt, vet
# and the tests of the packages this checkout affects, from scripts/affected-pkgs.sh
# (the changed packages and their reverse test dependencies). `make gate` still runs
# everything. CHECK_MAKE runs check-run elsewhere, like SIGNOFF_MAKE (the package list
# travels as a make variable); an exit 75 from it means "host unavailable" and the
# check runs here instead, unless CHECK_LOCAL_FALLBACK=0 keeps this machine free of
# Go builds: the check then exits 75 itself.
CHECK_MAKE ?= $(MAKE)
CHECK_LOCAL_FALLBACK ?= 1
check: ## Fast tier: fmt-check, vet and the tests of the packages this branch affects (CHECK_MAKE runs them elsewhere; E2E=1, optional, adds the e2e scenarios the train gate runs)
	@changed=$$(scripts/affected-pkgs.sh --changed) || { echo "check: cannot compute the changed paths (see above): not running a check that would test nothing" >&2; exit 1; }; \
	pkgs=$$(printf '%s\n' "$$changed" | scripts/affected-pkgs.sh) || { echo "check: cannot compute the affected packages" >&2; exit 1; }; \
	pkgs=$$(printf '%s' "$$pkgs" | tr '\n' ' '); \
	echo "check: $${pkgs:-no Go package affected}"; \
	rc=0; $(CHECK_MAKE) check-run CHECK_PKGS="$$pkgs" $(if $(E2E),CHECK_E2E=1) $(if $(CHECK_TIMEOUT),CHECK_TIMEOUT="$$CHECK_TIMEOUT") || rc=$$?; \
	if [ "$$rc" = 75 ] && [ "$(CHECK_LOCAL_FALLBACK)" = 0 ]; then echo "check: the build host is unavailable and CHECK_LOCAL_FALLBACK=0: not running here" >&2; exit 75; \
	elif [ "$$rc" = 75 ]; then echo "check: the build host is unavailable, running here"; $(MAKE) check-run CHECK_PKGS="$$pkgs" $(if $(E2E),CHECK_E2E=1); \
	else exit $$rc; fi

# The cheap deterministic repo guards (scripts/guards.tsv, scripts/guards.sh), run before a change is
# reported: go vet and the listed guard tests of the affected packages, the bundle provenance when web/
# changed, and commit-lint of MSG=<message file>. Routed as `make check` is (CHECK_MAKE, exit 75).
guards: ## Cheap repo guards for the packages this branch affects (MSG=<message file> also lints the commit message; CHECK_MAKE runs them elsewhere)
	@[ -z "$(MSG)" ] || scripts/commit-lint.sh "$(MSG)" || exit 1; \
	changed=$$(scripts/affected-pkgs.sh --changed) || { echo "guards: cannot compute the changed paths (see above)" >&2; exit 1; }; \
	pkgs=$$(printf '%s\n' "$$changed" | scripts/affected-pkgs.sh) || { echo "guards: cannot compute the affected packages" >&2; exit 1; }; \
	pkgs=$$(printf '%s' "$$pkgs" | tr '\n' ' '); \
	web=; printf '%s\n' "$$changed" | grep -q '^web/' && web=1; \
	echo "guards: $${pkgs:-no Go package affected}$${web:+, web/ changed}"; \
	[ -n "$$pkgs$$web" ] || { echo "guards: OK"; exit 0; }; \
	rc=0; $(CHECK_MAKE) guards-run GUARD_PKGS="$$pkgs" GUARD_WEB="$$web" || rc=$$?; \
	if [ "$$rc" = 75 ] && [ "$(CHECK_LOCAL_FALLBACK)" = 0 ]; then echo "guards: the build host is unavailable and CHECK_LOCAL_FALLBACK=0: not running here" >&2; exit 75; \
	elif [ "$$rc" = 75 ]; then echo "guards: the build host is unavailable, running here"; $(MAKE) guards-run GUARD_PKGS="$$pkgs" GUARD_WEB="$$web"; \
	else exit $$rc; fi

guards-run:
	@GUARD_WEB="$(GUARD_WEB)" ./scripts/guards.sh $(if $(strip $(GUARD_PKGS)),$(GUARD_PKGS),--no-packages)

# CHECK_SPLIT=1 leaves the plain `go test` pass out: hosted-check.yml runs it as sharded jobs beside this one (#2626).
check-run: fmt-check vet
	$(QUARANTINE_NOTE)
	@[ -z "$(strip $(CHECK_PKGS))" ] || [ -n "$(CHECK_SPLIT)" ] || go test -timeout 20m $(QUARANTINE_SKIP) $(CHECK_PKGS)
	@[ -z "$(strip $(CHECK_PKGS))" ] || go test -race -count=1 -run 'Race|Concurren' $(QUARANTINE_SKIP) $(CHECK_PKGS)
	@# E2E=1, optional: adds the e2e scenarios the train gate runs (D1750, D2040), so a broken
	@# scenario can be found before the queue. Their server listens on a fixed
	@# port, so the port comes from this tree's path: two worktrees checking here do not collide.
	@[ -z "$(CHECK_E2E)" ] || [ -z "$(strip $(CHECK_PKGS))" ] || \
	  E2E_HTTP_PORT=$${E2E_HTTP_PORT:-$$((40000 + $$(printf %s "$(CURDIR)" | cksum | cut -d' ' -f1) % 10000))} ./test/e2e/run.sh
	@echo "check: OK"

# The same fast tier on a GitHub-hosted runner (scripts/hosted-check.sh), one runner per
# check, with a Windows leg. Not a gate.
check-hosted: ## Fast tier on a GitHub-hosted runner, Linux and Windows: make check-hosted [E2E=1] [TIMEOUT=<min>]; USAGE=<script> runs only that e2e-style script (scripts/hosted-check.sh)
	@# USAGE and TIMEOUT reach the shell through the environment (make exports command-line variables), never spliced into the command.
	@if [ -n "$$USAGE" ]; then ./scripts/hosted-check.sh check-run CHECK_USAGE="$$USAGE" CHECK_TIMEOUT="$$TIMEOUT"; \
	else $(MAKE) check CHECK_MAKE=./scripts/hosted-check.sh CHECK_TIMEOUT="$$TIMEOUT"; fi

# A maintainer's replacement for `make gate` + `git push`: the gate (hosted by default:
# ci.yml dispatched on the branch; SIGNOFF_GATE=host runs the targets, and the web legs when
# the diff needs them, on the build host), the push, and the `signoff` status that CI's
# `gate` job looks for. scripts/signoff.sh has the rules.
signoff: ## Maintainer only: gate (hosted by default, SIGNOFF_GATE=host on the build host), push the branch and attest its sha for CI (a contributor just pushes)
	@./scripts/signoff.sh

# The machine running make, so the status can name where the targets ran when
# SIGNOFF_MAKE runs them elsewhere.
signoff-platform:
	@echo "$$(go env GOOS)/$$(go env GOARCH)"

# A maintainer's path to main (D1706): queue the finished change as one commit,
# the lander lands it in a train with one gate. scripts/ready.sh and scripts/land.sh
# have the rules.
ready: ## Maintainer only: queue this branch (MSG=<message file> [AFTER=<slug>] [HOLD=1] [NOW=1] REVIEW="<tier>, <n> rounds" [USAGE="pass, <n> entries"|"waived: <reason>"] [PROFILE=live]) and start the lander
	@MSG="$(MSG)" AFTER="$(AFTER)" HOLD="$(HOLD)" NOW="$(NOW)" REVIEW="$(REVIEW)" USAGE="$(USAGE)" PROFILE="$(PROFILE)" ./scripts/ready.sh

ready-chain: ## Maintainer only: rebase the stacked worktrees FIRST..LAST (slugs) onto main and queue each, in order, after its predecessor (REVIEW="<tier>, <n> rounds" [USAGE=...]); each message is <worktree>/../<slug>.msg
	@FIRST="$(FIRST)" LAST="$(LAST)" REVIEW="$(REVIEW)" USAGE="$(USAGE)" HOLD="$(HOLD)" NOW="$(NOW)" PROFILE="$(PROFILE)" ./scripts/ready-chain.sh

# GATE counts only on the make command line: make imports the environment, and an exported
# GATE=host would put the lander on the build host without anyone choosing it that day.
land: ## Maintainer only: land the queue in the foreground until nothing is landable (DRY=1: print the next train; GATE=host on the command line: gate on the build host, hosted otherwise)
	@./scripts/land.sh $(if $(DRY),--dry-run) $(if $(filter command line,$(origin GATE)),$(if $(GATE),--gate $(GATE)))

land-status: ## The lander's queue, its open train PR, the rejected changes and the running lander's gate
	@./scripts/land.sh --status

# What waits for the maintainer in one read-only command (scripts/status.sh has the sections).
status: ## What waits for the maintainer: rejected changes, the queue with verdicts, worktrees to read, main's CI, untriaged issues, ideas to export, the 24 h trend ([STATUS_PLANS=<command>] adds your plans; JSON=1 prints the state as JSON)
	@STATUS_PLANS="$(STATUS_PLANS)" ./scripts/status.sh $(if $(JSON),--json)

unlanded: ## Finished work no queue shows: local branches never queued, worktrees with uncommitted changes, wip/* branches on origin (exit 1 when any)
	@./scripts/unlanded.sh

# The open issues as a work queue (scripts/issue-queue.sh, read-only), and a maintainer's accepted bug.
issues: ## The open issues as a work queue: class, state, next action, age (late past its class threshold), the fixable ones first
	@./scripts/issue-queue.sh

issue: ## Maintainer only: open an accepted bug (TITLE="<title>" BODY=<file> FOUND_BY=<value> [INTRODUCED_BY=<ref>])
	@TITLE="$(TITLE)" BODY="$(BODY)" FOUND_BY="$(FOUND_BY)" INTRODUCED_BY="$(INTRODUCED_BY)" ./scripts/issue-new.sh

# A queued or rejected change rebuilt on the current main, with the changes that follow it
# (scripts/requeue.sh has the rules).
requeue: ## Maintainer only: rebuild a queued or rejected change and its followers on main, same queue place (SLUG=<slug> [FIRST=1: first in the queue, no window])
	@SLUG="$(SLUG)" FIRST="$(FIRST)" ./scripts/requeue.sh

# The two `web-leg` matrix legs of ci.yml as one local command: install once
# (NPM_CI= tells the targets not to repeat it), then the video leg's steps and the
# whole browser suite (the two --grep legs partition it). ci_gate_test.go pins
# that every make target of the CI legs appears here.
web-gate: ## Frontend checks and the browser suite as CI's web legs run them (needs Node; installs Playwright's Chromium)
	cd web && npm ci --silent && npx playwright install chromium
	$(MAKE) web-check NPM_CI=
	$(MAKE) web-test NPM_CI=
	$(if $(SIGNOFF_DEFER_PERF),@echo "web-gate: web-perf deferred to the caller (after the Windows leg)",$(MAKE) web-perf NPM_CI=)
	$(MAKE) e2e-web NPM_CI=

# One decision is one file under docs/decisions/, and the index in
# docs/decisions.md is generated from them. The generator IS the test that
# verifies it (internal/repodocs, run with -update), so the writer and the
# checker cannot drift apart.
decisions-index: ## Regenerate the decision index in docs/decisions.md
	@go test ./internal/repodocs -run TestDecisionIndexIsUpToDate -count=1 -args -update

# The release PR job runs this after release-please has rewritten CHANGELOG.md
# (D865); it is idempotent, so running it by hand on a grouped file changes nothing.
changelog-areas: ## Group the newest CHANGELOG.md section by area (the release PR job runs it, D865)
	@go run ./internal/changelog/gen -file CHANGELOG.md

codemap: ## Regenerate the code map in AGENTS.md from the package doc comments
	@go test ./internal/repodocs -run TestCodeMapIsUpToDate -count=1 -args -update

runs-where: ## Regenerate the what-runs-where table in docs/testing.md from ci.yml and signoff.sh
	@go test ./internal/repodocs -run TestRunsWhereTableIsUpToDate -count=1 -args -update

openapi: ## Regenerate docs/openapi.json from the API route table (internal/mcpserver/apiroutes.go)
	@go run ./internal/openapi/gen docs/openapi.json

settings-example: ## Regenerate config.example.yaml from the settings schema (internal/config/schema.go)
	@SETTINGS_EXAMPLE_UPDATE=1 go test ./internal/config -run TestExampleIsUpToDate -count=1

decisions-new: ## New decision from the template: make decisions-new SLUG=my-choice TOPIC=control-plane (D-new-<slug>, numbered by the lander; N=<n> for a contributor PR's number)
	@test -n "$(SLUG)" -a -n "$(TOPIC)" || \
		(echo "decisions-new: SLUG and TOPIC are required" && exit 1)
	@grep -q '{"$(TOPIC)",' internal/repodocs/repodocs.go || \
		(echo "decisions-new: unknown TOPIC $(TOPIC); valid: $$(grep -oE '^	\{"[a-z-]+"' internal/repodocs/repodocs.go | tr -d '{"	' | tr '\n' ' ')" && exit 1)
	@id=$(if $(N),D$(N)-$(SLUG),D-new-$(SLUG)); head=$(if $(N),D$(N),D-new-$(SLUG)); \
	test ! -e "docs/decisions/$$id.md" || { echo "decisions-new: docs/decisions/$$id.md already exists"; exit 1; }; \
	sed -e 's/^topic: .*/topic: $(TOPIC)/' -e "s/^# D<n> — .*/# $$head — <title>/" \
		docs/decisions/TEMPLATE.md > "docs/decisions/$$id.md"; \
	echo "docs/decisions/$$id.md — write it; cite it as $$head"
