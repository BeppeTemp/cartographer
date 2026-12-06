package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/clientconfig"
	"github.com/BeppeTemp/cartographer/internal/provisioning"
	"github.com/BeppeTemp/cartographer/internal/provisioning/contract"
)

// chainField is an `inheritance` answer: entries are {name, mode, parents[, artifacts]}.
func chainField(entries ...map[string]any) map[string]any {
	if entries == nil {
		entries = []map[string]any{}
	}
	return map[string]any{"ancestors": entries}
}

func chainEntry(name, mode string, parents ...string) map[string]any {
	if parents == nil {
		parents = []string{}
	}
	return map[string]any{"name": name, "mode": mode, "parents": parents}
}

// projectedSkill is a skill artifact of ancestor, as a projected entry carries it.
func projectedSkill(ancestor, name, body string) map[string]any {
	files := []contract.ArtifactFile{{Path: "SKILL.md", Content: []byte(body)}}
	return map[string]any{"kind": "skill", "name": name, "source": "kb:" + ancestor,
		"content_hash": provisioning.ContentHashFiles(files),
		"files":        []map[string]any{{"path": "SKILL.md", "content_b64": base64.StdEncoding.EncodeToString(files[0].Content)}}}
}

func (e *lineageEnv) skillFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(e.dir, ".claude", "skills", name, "SKILL.md"))
	if err != nil {
		return ""
	}
	return string(b)
}

// AC-kb-inheritance-11
func TestSyncChildOverridesParentSkill(t *testing.T) {
	srv := newLineageServer(t, "kb-b", "kb-a")
	srv.set(func(s *lineageServer) {
		s.skillName = "x"
		s.relations["kb-b"] = closureOf("kb-a")
		s.relations["kb-a"] = closureOf()
		s.inheritance["kb-b"] = chainField(chainEntry("kb-a", "full"))
		s.inheritance["kb-a"] = chainField()
	})
	e := newLineageEnv(t, srv, claudeBound("kb-b"))
	stderr, err := e.sync(t, syncOptions{})
	if err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	if got := e.skillFile(t, "x"); !strings.Contains(got, "from kb-b") {
		t.Fatalf("the child's skill must be installed, got %q", got)
	}

	// client bind and doctor: both bound by hand, no collision.
	both := &clientconfig.Config{ServerURL: srv.URL + "/mcp", KnownKBs: []string{"kb-a", "kb-b"}, Clients: claudeBound("kb-a", "kb-b")}
	cs, err := fetchCandidates(both, []string{"kb-a", "kb-b"})
	if err != nil {
		t.Fatal(err)
	}
	if f := kbCollisionFindings(e.dir, both, []string{"claude"}, cs); len(f) != 0 {
		t.Fatalf("doctor reports a collision along a lineage: %+v", f)
	}
	if c := collisionsForProvider(cs.forKBs([]string{"kb-a", "kb-b"}), []string{"kb-a", "kb-b"}, cs.precedence()); len(c) != 0 {
		t.Fatalf("client bind reports a collision along a lineage: %+v", c)
	}

	// An older server sends no chain: D171 as before.
	srv.set(func(s *lineageServer) { s.inheritance = map[string]map[string]any{} })
	old, err := fetchCandidates(both, []string{"kb-a", "kb-b"})
	if err != nil {
		t.Fatal(err)
	}
	if f := kbCollisionFindings(e.dir, both, []string{"claude"}, old); len(f) != 1 {
		t.Fatalf("an older server keeps the collision: %+v", f)
	}
	if _, err := e.sync(t, syncOptions{}); err == nil {
		t.Fatal("with an older server the projection is refused as before")
	}
}

// AC-kb-inheritance-12
func TestProjectedSkillInstalled(t *testing.T) {
	srv := newLineageServer(t, "kb-b")
	srv.set(func(s *lineageServer) {
		s.relations["kb-b"] = closureOf()
		ent := chainEntry("kb-a", "projected")
		ent["artifacts"] = []map[string]any{projectedSkill("kb-a", "inh", "# inh from kb-a")}
		s.inheritance["kb-b"] = chainField(ent)
	})
	e := newLineageEnv(t, srv, claudeBound("kb-b"))
	if stderr, err := e.sync(t, syncOptions{}); err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	if got := e.skillFile(t, "inh"); !strings.Contains(got, "from kb-a") {
		t.Fatalf("a projected marked skill must install, got %q", got)
	}
	lock, err := os.ReadFile(lockFilePath(e.dir))
	if err != nil || !strings.Contains(string(lock), `"kb:kb-a"`) {
		t.Fatalf("the lock must carry source kb:kb-a: %v %s", err, lock)
	}

	// A projected artifact outside a chain entry (or in the wrong source) fails the pull.
	for name, mutate := range map[string]func(map[string]any){
		"another source": func(ent map[string]any) {
			ent["artifacts"] = []map[string]any{projectedSkill("kb-z", "inh", "# inh")}
		},
		"an agent": func(ent map[string]any) {
			a := projectedSkill("kb-a", "inh", "# inh")
			a["kind"] = "agent"
			ent["artifacts"] = []map[string]any{a}
		},
		"a full entry": func(ent map[string]any) { ent["mode"] = "full" },
	} {
		ent := chainEntry("kb-a", "projected")
		ent["artifacts"] = []map[string]any{projectedSkill("kb-a", "inh", "# inh from kb-a")}
		mutate(ent)
		srv.set(func(s *lineageServer) { s.inheritance["kb-b"] = chainField(ent) })
		if _, err := e.sync(t, syncOptions{}); err == nil {
			t.Errorf("%s: the pull must fail", name)
		}
	}
}

// AC-kb-inheritance-25
func TestSyncPullChainUnavailable(t *testing.T) {
	srv := newLineageServer(t, "kb-b")
	srv.set(func(s *lineageServer) {
		s.relations["kb-b"] = closureOf()
		ent := chainEntry("kb-a", "projected")
		ent["artifacts"] = []map[string]any{projectedSkill("kb-a", "inh", "# inh from kb-a")}
		s.inheritance["kb-b"] = chainField(ent)
	})
	e := newLineageEnv(t, srv, claudeBound("kb-b"))
	if _, err := e.sync(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if e.skillFile(t, "inh") == "" {
		t.Fatal("the projected skill was not installed")
	}
	before := e.state(t)
	srv.set(func(s *lineageServer) { s.inhUnavail["kb-b"] = true; s.inheritance["kb-b"] = nil })
	_, err := e.sync(t, syncOptions{})
	if err == nil || !strings.Contains(err.Error(), "kb-b") {
		t.Fatalf("err = %v, want the KB named", err)
	}
	if after := e.state(t); len(before) != len(after) {
		t.Fatalf("state shape changed")
	} else {
		for k := range before {
			if before[k] != after[k] {
				t.Errorf("%s changed after a pull whose chain was unavailable", k)
			}
		}
	}
	if e.skillFile(t, "inh") == "" {
		t.Error("the projections did not keep their state")
	}
}

// AC-kb-inheritance-26
func TestSyncNamesShadowed(t *testing.T) {
	srv := newLineageServer(t, "kb-b", "kb-a")
	srv.set(func(s *lineageServer) {
		s.skillName = "x"
		s.relations["kb-b"] = closureOf("kb-a")
		s.relations["kb-a"] = closureOf()
		s.inheritance["kb-b"] = chainField(chainEntry("kb-a", "full"))
		s.inheritance["kb-a"] = chainField()
	})
	e := newLineageEnv(t, srv, claudeBound("kb-b"))
	stderr, err := e.sync(t, syncOptions{})
	if err != nil {
		t.Fatalf("sync: %v\n%s", err, stderr)
	}
	want := "skill x of KB kb-a is shadowed by KB kb-b"
	if !strings.Contains(stderr, want) {
		t.Errorf("sync does not name the shadowed artifact (want %q):\n%s", want, stderr)
	}
	snap, text, js := statusOf(t, e)
	_ = snap
	for name, out := range map[string]string{"text": text, "json": js} {
		if !strings.Contains(out, want) {
			t.Errorf("status %s does not name the shadowed artifact:\n%s", name, out)
		}
	}
}

// execProjectedSkill is projectedSkill with an executable file: it needs approval.
func execProjectedSkill(ancestor, name string) map[string]any {
	files := []contract.ArtifactFile{
		{Path: "SKILL.md", Content: []byte("# " + name + " from " + ancestor)},
		{Path: "run.sh", Content: []byte("#!/bin/sh\n"), Executable: true},
	}
	var fs []map[string]any
	for _, f := range files {
		fs = append(fs, map[string]any{"path": f.Path, "content_b64": base64.StdEncoding.EncodeToString(f.Content), "executable": f.Executable})
	}
	return map[string]any{"kind": "skill", "name": name, "source": "kb:" + ancestor,
		"content_hash": provisioning.ContentHashFiles(files), "files": fs}
}

func projectedEnv(t *testing.T, art map[string]any, carriers ...string) *lineageEnv {
	t.Helper()
	srv := newLineageServer(t, carriers...)
	srv.set(func(s *lineageServer) {
		for _, c := range carriers {
			s.relations[c] = closureOf()
			ent := chainEntry("kb-a", "projected")
			ent["artifacts"] = []map[string]any{art}
			s.inheritance[c] = chainField(ent)
		}
	})
	return newLineageEnv(t, srv, claudeBound(carriers...))
}

// AC-kb-inheritance-12: an executable projected skill waits for approval, and
// `approve --kb <ancestor>` reaches it although the ancestor is in no binding.
func TestProjectedExecutableSkillApproved(t *testing.T) {
	e := projectedEnv(t, execProjectedSkill("kb-a", "runner"), "kb-b")
	setHome(t, e.dir)
	if _, err := e.sync(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if e.skillFile(t, "runner") != "" {
		t.Fatal("an executable projected skill must wait for approval")
	}
	oldI := approveInteractive
	approveInteractive = func() bool { return false }
	t.Cleanup(func() { approveInteractive = oldI })
	var code int
	withStdout(t, func() { code = cmdApprove([]string{"skill", "runner", "--kb", "kb-a", "--yes"}) })
	if code != 0 {
		t.Fatalf("approve --kb kb-a: exit %d", code)
	}
	if _, err := e.sync(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.skillFile(t, "runner"), "from kb-a") {
		t.Fatal("the approved projected skill must install")
	}
}

// A signed projected skill is verified against the ancestor's pin, which an
// unreadable KB's operator never gave this client: it fails closed, with the hint.
func TestProjectedSkillUnpinnedSignatureRefused(t *testing.T) {
	art := projectedSkill("kb-a", "inh", "# inh from kb-a")
	art["signature"] = map[string]any{"algorithm": "ed25519", "key_id": "0123456789abcdef", "envelope_version": 1, "value": "AAAA"}
	e := projectedEnv(t, art, "kb-b")
	stderr, err := e.sync(t, syncOptions{})
	if err == nil || !strings.Contains(err.Error()+stderr, "--pin-key kb-a=") {
		t.Fatalf("an unpinned signed ancestor must refuse with the pin hint: %v\n%s", err, stderr)
	}
	if e.skillFile(t, "inh") != "" {
		t.Fatal("nothing installs from an unverified ancestor")
	}
}

// The same ancestor skill reached through two carriers must agree on content too.
func TestProjectedDedupComparesContent(t *testing.T) {
	srv := newLineageServer(t, "kb-b", "kb-c")
	srv.set(func(s *lineageServer) {
		for kb, body := range map[string]string{"kb-b": "# one", "kb-c": "# two"} {
			s.relations[kb] = closureOf()
			ent := chainEntry("kb-a", "projected")
			ent["artifacts"] = []map[string]any{projectedSkill("kb-a", "inh", body)}
			s.inheritance[kb] = chainField(ent)
		}
	})
	e := newLineageEnv(t, srv, claudeBound("kb-b", "kb-c"))
	if _, err := e.sync(t, syncOptions{}); err == nil {
		t.Fatal("two different contents under one ancestor skill must fail the pull")
	}
}

// A carrier with artifacts: false installs none of what it carries.
func TestProjectedFollowsCarrierOptOut(t *testing.T) {
	e := projectedEnv(t, projectedSkill("kb-a", "inh", "# inh from kb-a"), "kb-b")
	off := false
	e.cfg.KBOptions = map[string]clientconfig.KBOption{"kb-b": {Artifacts: &off}}
	if err := clientconfig.Save(e.dir, e.cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := e.sync(t, syncOptions{}); err != nil {
		t.Fatal(err)
	}
	if e.skillFile(t, "inh") != "" {
		t.Fatal("an opted-out carrier must not install what it carries")
	}
}
