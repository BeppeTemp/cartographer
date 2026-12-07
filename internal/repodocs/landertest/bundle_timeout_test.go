package landertest

import (
	"strings"
	"testing"
)

// A bundle build that hangs (the git of `make web` slept 27 minutes under the lander) is cut by
// LAND_BUNDLE_TIMEOUT, and the lander dies for a reason that is not a test, the queue untouched,
// whichever of the three places builds the bundle.
func TestLanderDiesWhenTheBundleBuildTimesOut(t *testing.T) {
	dec := "docs/" + "decisions/"
	hang := []string{"LAND_BUNDLE_BUILD=sleep 600", "LAND_BUNDLE_TIMEOUT=2"}
	check := func(t *testing.T, e *landEnv, slug string) {
		t.Helper()
		out, rc := e.landArgs([]string{"--gate", "host"}, hang...)
		if rc == 0 || !strings.Contains(out, "the Atlas bundle build timed out (see ") ||
			!strings.Contains(out, "bundle-"+slug+".log): the queue is untouched") {
			t.Fatalf("the lander must die on the timeout (rc=%d)\n%s", rc, out)
		}
		if e.refs("failed/") != "" {
			t.Errorf("a timeout rejects nothing, failed=%q", e.refs("failed/"))
		}
		if got := strings.Fields(e.refs("ready/")); len(got) == 0 || got[0] != slug {
			t.Errorf("the change stays queued, ready=%v", got)
		}
		if strings.Contains(strings.Join(e.mainSubjects(), "|"), "feat(atlas)") {
			t.Errorf("nothing lands, main holds %v", e.mainSubjects())
		}
	}
	t.Run("conflicting bundle", func(t *testing.T) {
		e := newLandEnv(t)
		e.queue("ui", "fix(atlas): ui\n", "2026-01-01T10:00:00Z", map[string]string{"internal/webui/dist/index.js": "mine\n", "web/src/a.ts": "a\n"})
		e.git("checkout", "-q", "-B", "move", "origin/main")
		e.write(e.work+"/internal/webui/dist/index.js", "theirs\n")
		e.git("add", "-A")
		e.git("commit", "-q", "-m", "fix: move the bundle")
		e.git("push", "-q", "origin", "move:main")
		e.git("checkout", "-q", "main")
		check(t, e, "ui")
	})
	t.Run("citation under web", func(t *testing.T) {
		e := newLandEnv(t)
		e.queue("a", "feat(atlas): a\n", "2026-01-01T10:00:00Z", map[string]string{
			dec + "D-new-foo.md": "---\ntopic: x\n---\n\n# D-new-foo — Foo\n",
			"web/src/a.ts":       "// D-new-foo\n", "internal/webui/dist/provenance.json": "stale\n"})
		check(t, e, "a")
	})
	t.Run("touches web", func(t *testing.T) {
		e := newLandEnv(t)
		e.queue("a", "feat(atlas): a\n", "2026-01-01T10:00:00Z", map[string]string{
			"web/src/a.ts": "// plain\n", "internal/webui/dist/provenance.json": "stale\n"})
		check(t, e, "a")
	})
}
