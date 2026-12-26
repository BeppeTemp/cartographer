package mcpserver

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/BeppeTemp/cartographer/internal/auth"
	"github.com/BeppeTemp/cartographer/internal/kb"
)

func accessKB(t *testing.T) (*Server, *kb.KB) {
	t.Helper()
	s, k := graphToolKBWithKB(t, map[string]string{
		"notes/a.md":  "---\ntype: Note\ntitle: A\nstatus: active\n---\n# A\n",
		"secret/b.md": "---\ntype: Note\ntitle: B\n---\n# B\n",
	})
	k.AuthName = "docs"
	return s, k
}

func accessCtx(p auth.Principal) context.Context {
	return auth.ContextWithPrincipal(context.Background(), p)
}

func accessPrincipal(perms ...auth.Permission) auth.Principal {
	return auth.Principal{ID: "tok-zz9", Policy: auth.Policy{Permissions: perms}}
}

// proxiedPrincipal is a read-write person behind a proxy token that reads only.
func proxiedPrincipal() auth.Principal {
	person := auth.Policy{Permissions: []auth.Permission{{KB: "docs", Write: true}}}
	ceiling := auth.Policy{Permissions: []auth.Permission{{KB: "docs"}}}
	return auth.Principal{ID: "user:bob", Via: "sso", Policy: auth.Clamp(person, ceiling)}
}

// accessReaches reports whether the areas (or the boolean) of `access` cover a
// page, the way an agent reading the answer would.
func accessReaches(t *testing.T, v any, mapName, journal, typ, status string) bool {
	t.Helper()
	switch v := v.(type) {
	case bool:
		return v
	case []accessArea:
		has := func(list []string, x string) bool { return len(list) == 0 || slices.Contains(list, x) }
		for _, a := range v {
			if has(a.Maps, mapName) && has(a.Journals, journal) && has(a.Types, typ) && (!a.Drafts || status == "draft") {
				return true
			}
		}
		return false
	}
	t.Fatalf("unexpected access value %#v", v)
	return false
}

// AC-caller-access-1: each capability `access` reports is what the gate accepts.
func TestKBStatusAccessAgreesWithTheGate(t *testing.T) {
	t.Parallel()
	_, k := accessKB(t)
	if err := k.CreateMap("diary", "Diary", "journal", nil); err != nil {
		t.Fatal(err)
	}
	rw := auth.Permission{KB: "docs", Write: true}
	cases := map[string]auth.Principal{
		"whole rw":         accessPrincipal(rw),
		"read only":        accessPrincipal(auth.Permission{KB: "docs"}),
		"one map rw":       accessPrincipal(auth.Permission{KB: "docs", Write: true, Maps: []string{"notes"}}),
		"read one, rw two": accessPrincipal(auth.Permission{KB: "docs", Maps: []string{"notes"}}, auth.Permission{KB: "docs", Write: true, Maps: []string{"other"}}),
		"type":             accessPrincipal(auth.Permission{KB: "docs", Write: true, Types: []string{"Note"}}),
		"journal":          accessPrincipal(auth.Permission{KB: "docs", Write: true, Journals: []string{"diary"}}),
		"drafts whole":     accessPrincipal(auth.Permission{KB: "docs", Write: true, DraftsOnly: true}),
		"drafts map":       accessPrincipal(auth.Permission{KB: "docs", Write: true, DraftsOnly: true, Maps: []string{"notes"}}),
		"drafts and map": accessPrincipal(auth.Permission{KB: "docs", Write: true, DraftsOnly: true},
			auth.Permission{KB: "docs", Write: true, Maps: []string{"notes"}}),
		"secrets none": accessPrincipal(auth.Permission{KB: "docs", Write: true, NoSecrets: true}),
		"artifacts r":  accessPrincipal(auth.Permission{KB: "docs", Write: true, ReadOnlyArtifacts: true}),
		"admin":        {ID: "root", Policy: auth.Policy{Admin: true}},
		"local":        auth.LocalAdminPrincipal(),
		"proxied":      proxiedPrincipal(),
	}
	targets := []struct{ mapName, journal, id string }{
		{"notes", "", "notes/new"},
		{"other", "", "other/new"},
		{"secret", "", "secret/new"},
		{"", "diary", "diary/new"},
	}
	for name, p := range cases {
		a := accessFor(accessCtx(p), k)
		if a == nil {
			t.Errorf("%s: no access", name)
			continue
		}
		allows := func(tool, args string) bool {
			return authorizeTool(p.Policy, k, "docs", tool, json.RawMessage(args)) == nil
		}
		check := func(what string, said, gate bool) {
			if said != gate {
				t.Errorf("%s: %s: access says %v, the gate %v", name, what, said, gate)
			}
		}
		check("map_create", a.Write == true, allows("map_create", `{"name":"x"}`))
		check("secrets", a.Secrets, allows("secret_set", `{"path":"secrets/x.sops.yaml","pointer":"/a","value":"v"}`))
		check("artifacts", a.Artifacts, allows("artifact_write", `{"path":"templates/t.md","content":"x"}`))
		check("whole read", a.Read == true, allows("kb_review", `{}`))
		for _, target := range targets {
			for _, typ := range []string{"Note", "Runbook"} {
				for _, status := range []string{"draft", "active"} {
					args, _ := json.Marshal(map[string]any{"id": target.id, "frontmatter": map[string]any{"type": typ, "status": status}})
					check("write "+target.id+" "+typ+" "+status,
						accessReaches(t, a.Write, target.mapName, target.journal, typ, status),
						allows("concept_write", string(args)))
				}
			}
		}
		// Reads of existing pages, of type Note.
		for id, mapName := range map[string]string{"notes/a": "notes", "secret/b": "secret"} {
			check("read "+id, accessReaches(t, a.Read, mapName, "", "Note", ""), allows("concept_read", `{"id":"`+id+`"}`))
		}
	}
}

func statusAccess(t *testing.T, s *Server, p auth.Principal) (map[string]any, string) {
	t.Helper()
	text, isErr := callJSON(t, s, accessCtx(p), "kb_status", `{}`)
	if isErr {
		t.Fatalf("kb_status: %s", text)
	}
	out := decodeJSON(t, text)
	raw, err := json.Marshal(out["access"])
	if err != nil {
		t.Fatal(err)
	}
	return out, string(raw)
}

// AC-caller-access-2: a plain read-write caller gets four keys and no other.
func TestKBStatusAccessKeyShape(t *testing.T) {
	t.Parallel()
	s, _ := accessKB(t)
	_, raw := statusAccess(t, s, accessPrincipal(auth.Permission{KB: "docs", Write: true}))
	if want := `{"artifacts":true,"read":true,"secrets":true,"write":true}`; raw != want {
		t.Errorf("access = %s, want %s", raw, want)
	}
}

// AC-caller-access-3: only the caller's own rights are in the bytes.
func TestKBStatusAccessDisclosesOnlyTheCaller(t *testing.T) {
	t.Parallel()
	s, _ := accessKB(t)
	p := accessPrincipal(
		auth.Permission{KB: "docs", Write: true, Maps: []string{"notes", "planned"}},
		auth.Permission{KB: "kb-other", Write: true, Maps: []string{"elsewhere"}},
	)
	_, raw := statusAccess(t, s, p)
	for _, banned := range []string{"tok-zz9", "role", "kb-other", "elsewhere", "secret/", `"secret"`} {
		if strings.Contains(raw, banned) {
			t.Errorf("access holds %q: %s", banned, raw)
		}
	}
	// A Map the rule names is reported even when it does not exist yet.
	if !strings.Contains(raw, `"planned"`) {
		t.Errorf("access leaves out a granted Map: %s", raw)
	}
}

// AC-caller-access-4: a person named by a proxy token gets the clamped access.
func TestKBStatusAccessOfAProxiedPerson(t *testing.T) {
	t.Parallel()
	s, _ := accessKB(t)
	_, raw := statusAccess(t, s, proxiedPrincipal())
	if want := `{"artifacts":false,"read":true,"secrets":false,"write":false}`; raw != want {
		t.Errorf("access = %s, want %s", raw, want)
	}
}

// AC-caller-access-5, AC-caller-access-7: a scoped caller gets kb and access
// only; no grant is refused as before and other whole-KB tools stay closed.
func TestKBStatusScopedCallerGetsOnlyAccess(t *testing.T) {
	t.Parallel()
	s, k := accessKB(t)
	installPolicy(s, k)
	for name, c := range map[string]struct {
		perm auth.Permission
		want string
	}{
		"map":     {auth.Permission{KB: "docs", Maps: []string{"notes"}}, `[{"maps":["notes"]}]`},
		"type":    {auth.Permission{KB: "docs", Types: []string{"Note"}}, `[{"types":["Note"]}]`},
		"journal": {auth.Permission{KB: "docs", Journals: []string{"diary"}}, `[{"journals":["diary"]}]`},
		"writer":  {auth.Permission{KB: "docs", Write: true, Maps: []string{"notes"}}, `[{"maps":["notes"]}]`},
	} {
		p := accessPrincipal(c.perm)
		out, raw := statusAccess(t, s, p)
		if keys := slices.Sorted(maps.Keys(out)); !slices.Equal(keys, []string{"access", "kb"}) {
			t.Errorf("%s: keys %v", name, keys)
		}
		write := "false"
		if c.perm.Write {
			write = c.want
		}
		if want := `{"artifacts":false,"read":` + c.want + `,"secrets":false,"write":` + write + `}`; raw != want {
			t.Errorf("%s: access = %s, want %s", name, raw, want)
		}
		if text, _ := callJSON(t, s, accessCtx(p), "kb_review", `{}`); !strings.Contains(text, denyNeedsWholeKB) {
			t.Errorf("%s: kb_review: %s", name, text)
		}
	}
	text, isErr := callJSON(t, s, accessCtx(accessPrincipal(auth.Permission{KB: "kb-other"})), "kb_status", `{}`)
	if !isErr || !strings.Contains(text, denyNoKBAccess) {
		t.Errorf("no grant: %s", text)
	}
}

// sessionAccess is the `access` of KB kb-a as the connection at path reads it.
func sessionAccess(t *testing.T, f *viewFixture, token, path string) map[string]any {
	t.Helper()
	res := f.call(t, token, path, "kb_status", map[string]any{"kb": "kb-a"})
	if res.IsError {
		t.Fatalf("%s: kb_status: %+v", path, res)
	}
	access, ok := decodeJSON(t, res.Content[0].Text)["access"].(map[string]any)
	if !ok {
		t.Fatalf("%s: no access: %s", path, res.Content[0].Text)
	}
	return access
}

// AC-caller-access-8, AC-caller-access-9: `limited` carries the code a real
// write is refused with, and is absent where the write passes the session.
func TestRoutedKBStatusAccessFollowsTheSession(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-a", "kb-b")
	for _, c := range []struct{ query, limited string }{
		{"?access=read", denyUnboundFolder},
		{"?access=read-min", denyReadOnlyProfile},
		{"?readonly=kb-a", denyReadOnlyKB},
		{"?readonly=kb-a,kb-b", denyReadOnlyKB},
		{"?readonly=kb-b", ""},
		{"", ""},
	} {
		path := RoutedMountPath + c.query
		got := sessionAccess(t, f, tokAdmin, path)
		want := map[string]any{"read": true, "write": true, "secrets": true, "artifacts": true}
		if c.limited != "" {
			want = map[string]any{"read": true, "write": false, "secrets": false, "artifacts": false, "limited": c.limited}
		}
		if !maps.Equal(got, want) {
			t.Errorf("%q: access = %v, want %v", c.query, got, want)
		}
		args := writeArgs("kb-a")
		args["frontmatter"] = map[string]any{"type": "Runbook", "title": "x"}
		args["body"] = "See [marker](marker.md)."
		res := f.call(t, tokAdmin, path, "concept_write", args)
		if c.limited == "" && res.IsError {
			t.Errorf("%q: write refused: %+v", c.query, res)
		}
		if c.limited != "" && (!res.IsError || !strings.Contains(res.Content[0].Text, "forbidden: "+c.limited)) {
			t.Errorf("%q: write = %+v, want %s", c.query, res, c.limited)
		}
	}
}

// AC-caller-access-10: the overlay is per call; no request leaves a mark on
// the cached view. A strict ?readonly= shares the view of a normal connection.
func TestRoutedKBStatusAccessLeavesTheViewAlone(t *testing.T) {
	t.Parallel()
	f := newViewFixture(t, nil, "kb-a", "kb-b")
	queries := []string{"", "?readonly=kb-a", "?access=read", "?access=read-min"}
	want := []any{nil, denyReadOnlyKB, denyUnboundFolder, denyReadOnlyProfile}
	for _, i := range []int{0, 1, 2, 3, 3, 2, 1, 0, 1, 0} {
		if got := sessionAccess(t, f, tokAdmin, RoutedMountPath+queries[i])["limited"]; got != want[i] {
			t.Errorf("%q: limited = %v, want %v", queries[i], got, want[i])
		}
	}
}
