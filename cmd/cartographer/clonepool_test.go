package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BeppeTemp/cartographer/internal/config"
	"github.com/BeppeTemp/cartographer/internal/kbtest"
)

// poolTimeout is only the failure path of a test that would otherwise hang.
const poolTimeout = 30 * time.Second

func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(poolTimeout):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// AC-parallel-clones-1: three jobs are in flight at once under a cap of 3.
func TestRunCloneJobs_RunsInParallel(t *testing.T) {
	var joined sync.WaitGroup
	joined.Add(3)
	open := make(chan struct{})
	go func() {
		joined.Wait()
		close(open)
	}()
	out := runCloneJobs(3, false, []string{"a", "b", "c"}, func(int) cloneOutcome {
		joined.Done()
		select {
		case <-open:
			return cloneOutcome{}
		case <-time.After(poolTimeout):
			return cloneOutcome{err: errors.New("the barrier never opened")}
		}
	})
	for i, o := range out {
		if o.err != nil || !o.ran {
			t.Errorf("job %d = %+v", i, o)
		}
	}
}

// AC-parallel-clones-1: with a cap of 2 the maximum in flight is 2.
func TestRunCloneJobs_NeverAboveTheCap(t *testing.T) {
	var inFlight, highest atomic.Int32
	entered, release := make(chan struct{}, 5), make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		runCloneJobs(2, false, []string{"a", "b", "c", "d", "e"}, func(int) cloneOutcome {
			n := inFlight.Add(1)
			for old := highest.Load(); n > old && !highest.CompareAndSwap(old, n); old = highest.Load() {
			}
			entered <- struct{}{}
			<-release
			inFlight.Add(-1)
			return cloneOutcome{}
		})
	}()
	waitFor(t, entered, "the first job")
	waitFor(t, entered, "the second job")
	for range 3 {
		release <- struct{}{}
		waitFor(t, entered, "the next job")
	}
	close(release)
	waitFor(t, done, "the pool")
	if got := highest.Load(); got != 2 {
		t.Errorf("most jobs in flight = %d, want 2", got)
	}
}

// AC-parallel-clones-3: jobs with one key never overlap and keep their order.
func TestRunCloneJobs_SameKeyRunsInOrder(t *testing.T) {
	var firstReturned atomic.Bool
	otherRan := make(chan struct{})
	out := runCloneJobs(3, false, []string{"a", "a", "b"}, func(i int) cloneOutcome {
		switch i {
		case 0:
			// Holds its key until the other group has run beside it.
			select {
			case <-otherRan:
			case <-time.After(poolTimeout):
				return cloneOutcome{err: errors.New("the other key never ran")}
			}
			firstReturned.Store(true)
		case 1:
			if !firstReturned.Load() {
				return cloneOutcome{err: errors.New("started before the first returned")}
			}
		case 2:
			close(otherRan)
		}
		return cloneOutcome{}
	})
	for i, o := range out {
		if o.err != nil || !o.ran {
			t.Errorf("job %d = %+v", i, o)
		}
	}
}

// AC-parallel-clones-5: over stdio nothing starts after the first failed clone.
func TestRunCloneJobs_FailFastStops(t *testing.T) {
	var started []int
	out := runCloneJobs(maxParallelClones, true, []string{"a", "b", "a"}, func(i int) cloneOutcome {
		started = append(started, i)
		return cloneOutcome{err: errors.New("no")}
	})
	if !slices.Equal(started, []int{0}) || !out[0].ran || out[1].ran || out[2].ran {
		t.Errorf("started %v, outcomes %+v", started, out)
	}
}

// bareRemote is a bare repository holding a minimal KB.
func bareRemote(t *testing.T) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "remote.git")
	mustRunGit(t, "", "clone", "--bare", kbtest.New(t).Root, bare)
	return bare
}

func poolConfig(data string, specs ...config.KBSpec) *config.Config {
	cfg := config.Default()
	cfg.Data = data
	cfg.HTTP = "127.0.0.1:0"
	cfg.KBs = specs
	return cfg
}

// onLog closes its channel at the first log line that contains want.
type onLog struct {
	want string
	seen chan struct{}
	once sync.Once
}

func (l *onLog) Write(p []byte) (int, error) {
	if strings.Contains(string(p), l.want) {
		l.once.Do(func() { close(l.seen) })
	}
	return len(p), nil
}

// AC-parallel-clones-2: whatever order the clones finish in, the results are
// applied in the order of kbs[].
func TestBootstrapKBs_ClonesAreAppliedInConfigOrder(t *testing.T) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not in PATH")
	}
	buf := captureLog(t)
	t.Setenv("NO_PROXY", "127.0.0.1")
	t.Setenv("no_proxy", "127.0.0.1")

	// The server holds kb-c and kb-z-broken until kb-a, the last entry, is
	// cloned. With a cap of 3 the third worker runs kb-b-broken and then kb-a,
	// so both later entries finish before both earlier ones.
	last := &onLog{want: `KB "kb-a": clone finished`, seen: make(chan struct{})}
	log.SetOutput(io.MultiWriter(buf, last))
	oldCap := maxParallelClones
	maxParallelClones = 3
	t.Cleanup(func() { maxParallelClones = oldCap })

	backend := &cgi.Handler{
		Path: gitPath,
		Args: []string{"http-backend"},
		Env:  []string{"GIT_PROJECT_ROOT=" + filepath.Dir(bareRemote(t)), "GIT_HTTP_EXPORT_ALL=1"},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if id == "kb-c" || id == "kb-z-broken" {
			select {
			case <-last.seen:
			case <-time.After(poolTimeout):
				t.Errorf("%s: kb-a was never cloned while this clone was held", id)
			}
		}
		if strings.HasSuffix(id, "-broken") {
			http.NotFound(w, r)
			return
		}
		r.URL.Path = "/" + rest
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	remote := func(name string) config.KBSpec {
		return config.KBSpec{Name: name, Remote: server.URL + "/" + name + "/remote.git"}
	}
	cfg := poolConfig(filepath.Join(t.TempDir(), "data"), // absent: the clones create it
		remote("kb-c"),
		config.KBSpec{Name: "kb-path", Path: kbtest.New(t).Root},
		remote("kb-z-broken"),
		remote("kb-b-broken"),
		remote("kb-a"),
	)
	bs := bootstrapForTest(t, cfg)
	// The remotes and the path come out as listed, not sorted by name.
	if want := []string{"kb-c", "kb-path", "kb-a"}; !slices.Equal(bs.names, want) {
		t.Fatalf("mounted %v, want %v", bs.names, want)
	}
	var retried []string
	for _, r := range bs.retries {
		retried = append(retried, r.name)
	}
	if want := []string{"kb-z-broken", "kb-b-broken"}; !slices.Equal(retried, want) {
		t.Errorf("retries %v, want %v", retried, want)
	}
	for _, name := range retried {
		if row, ok := bs.skipped.Lookup(name); !ok || !row.Retrying {
			t.Errorf("%s = %+v, %v; want skipped and retrying", name, row, ok)
		}
	}
}

// AC-parallel-clones-5: bootstrapKBs asks for fail-fast over stdio. The failed
// clone is fatal, so the bootstrap runs in a child process.
func TestBootstrapKBs_StdioStartsNoCloneAfterAFailedOne(t *testing.T) {
	if data := os.Getenv("TEST_STDIO_CLONE_DATA"); data != "" {
		cfg := poolConfig(data,
			config.KBSpec{Name: "kb-broken", Remote: os.Getenv("TEST_STDIO_CLONE_BROKEN")},
			config.KBSpec{Name: "kb-a", Remote: os.Getenv("TEST_STDIO_CLONE_GOOD")},
		)
		cfg.HTTP = ""
		bootstrapKBs(cfg, func(string) {})
		return
	}
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	data := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(),
		"TEST_STDIO_CLONE_DATA="+data,
		"TEST_STDIO_CLONE_BROKEN="+fileURL(filepath.Join(t.TempDir(), "nowhere.git")),
		"TEST_STDIO_CLONE_GOOD="+fileURL(bareRemote(t)),
	)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "KB remote") {
		t.Fatalf("want the fatal of the failed clone, err=%v:\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(data, "kb-a")); !os.IsNotExist(err) {
		t.Errorf("kb-a was cloned after the failure (err=%v):\n%s", err, out)
	}
}

// AC-parallel-clones-3: entries with one name clone once, and the later ones
// take the first's clone.
func TestBootstrapKBs_TwoEntriesWithOneNameCloneOnce(t *testing.T) {
	if !hasGit() {
		t.Skip("git not in PATH")
	}
	buf := captureLog(t)
	remote := fileURL(bareRemote(t))
	cfg := poolConfig(t.TempDir(),
		config.KBSpec{Name: "kb-a", Remote: remote},
		config.KBSpec{Name: "kb-a", Remote: remote},
		config.KBSpec{Name: "kb-a", Remote: fileURL(filepath.Join(t.TempDir(), "nowhere.git"))},
	)
	bs := bootstrapForTest(t, cfg)
	if !slices.Equal(bs.names, []string{"kb-a"}) || len(bs.retries) != 0 {
		t.Errorf("mounted %v, retries %+v", bs.names, bs.retries)
	}
	if n := strings.Count(buf.String(), `cloning KB "kb-a"`); n != 1 {
		t.Errorf("%d clones, want 1:\n%s", n, buf.String())
	}
	if strings.Contains(buf.String(), "is skipped") {
		t.Errorf("an entry was skipped:\n%s", buf.String())
	}
}

// AC-parallel-clones-4: a cancelled bootstrap ends the three clones in flight
// and leaves no temporary directory. The server answers the question asked
// before each clone and holds the clone itself, so .cloning exists at the cancel.
func TestBootstrapKBs_ACancelledBootstrapStopsEveryCloneAndLeavesNoTemporaryDirectory(t *testing.T) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not in PATH")
	}
	captureLog(t)
	t.Setenv("NO_PROXY", "127.0.0.1")
	t.Setenv("no_proxy", "127.0.0.1")

	root := filepath.Dir(bareRemote(t))
	backend := &cgi.Handler{
		Path: gitPath,
		Args: []string{"http-backend"},
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
	}
	var mu sync.Mutex
	asked := map[string]int{}
	held, release := make(chan struct{}, 3), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Three URL paths, one repository: the first segment tells them apart.
		id, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if r.Method == http.MethodGet {
			mu.Lock()
			asked[id]++
			clone := asked[id] > 1
			mu.Unlock()
			if clone {
				held <- struct{}{}
				select {
				case <-r.Context().Done():
				case <-release:
				}
				return
			}
		}
		r.URL.Path = "/" + rest
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		close(release)
		server.Close()
	})

	ctx, cancel := context.WithCancel(context.Background())
	old := bootstrapContext
	bootstrapContext = ctx
	t.Cleanup(func() { bootstrapContext = old })
	t.Cleanup(cancel)

	data := t.TempDir()
	var specs []config.KBSpec
	for _, name := range []string{"kb-a", "kb-b", "kb-c"} {
		specs = append(specs, config.KBSpec{Name: name, Remote: server.URL + "/" + name + "/remote.git"})
	}
	cfg := poolConfig(data, specs...)
	t.Setenv("K_SERVICE", "")
	done := make(chan kbBootstrap, 1)
	go func() { done <- bootstrapKBs(cfg, func(string) {}) }()
	for range specs {
		waitFor(t, held, "three clones in flight")
	}
	temporary := func() []string {
		found, err := filepath.Glob(filepath.Join(data, ".*.cloning"))
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	if got := temporary(); len(got) != 3 {
		t.Fatalf("temporary directories in flight = %v, want 3", got)
	}
	cancel()
	select {
	case bs := <-done:
		if len(bs.retries) != 3 {
			t.Errorf("retries = %+v, want the three KBs", bs.retries)
		}
	case <-time.After(poolTimeout):
		t.Fatal("the bootstrap is still cloning after the cancel")
	}
	if got := temporary(); len(got) != 0 {
		t.Errorf("left behind: %v", got)
	}
	if _, err := os.Stat(filepath.Join(data, "kb-a")); !os.IsNotExist(err) {
		t.Errorf("kb-a was cloned (err=%v)", err)
	}
}

// AC-parallel-clones-7: the phases still reach /health as before, and the log
// says how long each took.
func TestTimedPhases_LogsEachPhaseAndTheTotal(t *testing.T) {
	buf := captureLog(t)
	clock := time.Unix(0, 0)
	var reported []string
	phase, done := timedPhases(func(p string) { reported = append(reported, p) }, func() time.Time { return clock })
	for i, name := range []string{"cloning", "mounting", "indexing"} {
		phase(name)
		clock = clock.Add(time.Duration(i+1) * time.Second)
	}
	done(2)
	if want := []string{"cloning", "mounting", "indexing"}; !slices.Equal(reported, want) {
		t.Errorf("reported %v, want %v", reported, want)
	}
	for _, want := range []string{
		`bootstrap: phase "cloning" took 1s`,
		`bootstrap: phase "mounting" took 2s`,
		`bootstrap: phase "indexing" took 3s`,
		`bootstrap: 2 KB(s) ready in 6s`,
	} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("log lacks %q:\n%s", want, buf.String())
		}
	}
}

// AC-parallel-clones-7: bootstrapKBs reports the three phases in order.
func TestBootstrapKBs_PhasesStillReportedInOrder(t *testing.T) {
	buf := captureLog(t)
	t.Setenv("K_SERVICE", "")
	cfg := poolConfig("",
		config.KBSpec{Name: "kb-a", Path: kbtest.New(t).Root},
		config.KBSpec{Name: "kb-b", Path: kbtest.New(t).Root},
	)
	var reported []string
	bs := bootstrapKBs(cfg, func(p string) { reported = append(reported, p) })
	t.Cleanup(func() {
		for _, ix := range bs.sqlIdxs {
			ix.Close()
		}
	})
	if want := []string{"cloning", "mounting", "indexing"}; !slices.Equal(reported, want) {
		t.Errorf("reported %v, want %v", reported, want)
	}
	if n := strings.Count(buf.String(), "bootstrap: phase "); n != 3 {
		t.Errorf("%d phase lines, want 3:\n%s", n, buf.String())
	}
}
