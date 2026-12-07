// Package updatecheck answers whether a newer release exists and how to upgrade
// (D254): the latest tag from the GitHub release
// list, cached for 24 hours and failing silent, and the install channel the
// running binary came from.
//
// It never prints. Every failure degrades to "no update known", because the
// main caller runs inside an agent's session-start hook, where an error line
// or a wait on the network would be worse than no answer.
package updatecheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultAPIURL is the repository's GitHub API base. The release list is
	// read from <base>/releases, not /releases/latest: the latter skips
	// pre-releases, and every 0.x release is one (D82, D211) — the same
	// endpoint install.sh uses.
	DefaultAPIURL = "https://api.github.com/repos/BeppeTemp/cartographer"
	// ReleasesURL is the human-facing release list, named when no upgrade
	// command can be given.
	ReleasesURL = "https://github.com/BeppeTemp/cartographer/releases"

	// TTL is how long a cached answer is trusted without asking GitHub.
	TTL = 24 * time.Hour
	// Timeout bounds the whole lookup: every page of the release list and,
	// when a newer release exists, the channel check (D1351), one request
	// for the cask, two for the container image. One deadline, not one per
	// request, so a session start never waits longer than Timeout.
	Timeout = 3 * time.Second
	// PendingTTL is how long a release found not installable yet is not
	// asked about again (D1351): the notice runs at every session start and
	// unauthenticated GitHub allows 60 requests an hour.
	PendingTTL = time.Hour
	// FailureTTL is how long a failed lookup (offline, rate-limited, a bad
	// answer) is not retried by the session-start check: without it every
	// start would pay Timeout again. `update check` always asks.
	FailureTTL = time.Hour

	// EnvDisable turns every check off when set to 1 (or true).
	EnvDisable = "CARTOGRAPHER_NO_UPDATE_CHECK"
	// EnvAPIURL overrides DefaultAPIURL. For tests only: it exists so an
	// end-to-end run can point a real binary at a local fake, and is not a
	// supported way to follow a fork.
	EnvAPIURL = "CARTOGRAPHER_UPDATE_API_URL"

	// CacheFileName is the client cache file inside CacheDir.
	CacheFileName = "update-check.json"
)

// Kinds of update, by the first semver component that differs.
const (
	KindPatch = "patch"
	KindMinor = "minor"
	KindMajor = "major"
)

// Result is the answer to "is there a newer release". Latest is the newest
// tag known, empty when none is; Available is true only when it is newer than
// Current.
type Result struct {
	Current   string `json:"current"`
	Latest    string `json:"latest,omitempty"`
	Available bool   `json:"available"`
	Kind      string `json:"kind,omitempty"`
	// Pending is the newest release when the channel cannot install it yet
	// (D1351); Available is false then.
	Pending   string    `json:"pending,omitempty"`
	CheckedAt time.Time `json:"checked_at,omitempty"`
}

// Options tunes one Check. The zero value is the default hook behaviour:
// answer from a fresh cache, refresh a stale one.
type Options struct {
	// CacheFile is the cache path. Empty means CacheDir()/CacheFileName; a
	// cache directory that cannot be resolved means no cache at all.
	CacheFile string
	// Force ignores the TTL (not the opt-out): `update check` refreshes.
	Force bool
	// CacheOnly never touches the network: `status`, `doctor` and the
	// bare screen must not add latency, and read whatever the cache holds.
	CacheOnly bool
	// Disabled is the client configuration's `update_check: false`.
	Disabled bool
	// ForceRefreshOnVersion treats a fresh cache as stale when its Latest
	// equals this version (D320): a cache refreshed just before a release
	// would otherwise hide it for the rest of the TTL. Callers pass the
	// running version, so only "nothing newer known yet" re-asks GitHub;
	// a cache that already names a newer release is still trusted.
	ForceRefreshOnVersion string
	// Channel is the install channel the answer is for (D1350). A newer
	// release is reported only when this channel can install it: the cask
	// names it (homebrew), the release carries this platform's binary and
	// sha256sums.txt (install.sh, install.ps1), the image tag exists
	// (container). Empty, go-install and unknown ask for nothing more.
	Channel Channel
	// GOOS and GOARCH name the platform whose asset the installers
	// download; empty means the running one.
	GOOS, GOARCH string
	// CaskURL and RegistryURL override DefaultCaskURL and
	// DefaultRegistryURL (EnvCaskURL, EnvRegistryURL).
	CaskURL, RegistryURL string

	// Injection points for tests; nil means the real thing.
	Now        func() time.Time
	HTTPClient *http.Client
	APIURL     string
	Getenv     func(string) string
}

// tagPattern is the one shape of release tag Cartographer accepts from the
// network: MAJOR.MINOR.PATCH, an optional leading v, an optional pre-release
// of letters, digits, dots and hyphens. No build metadata and no other
// character, because the tag is interpolated into an upgrade command the user
// copies and runs (Channel.UpgradeCommand): a tag such as v9.9.9-$(id) must
// produce neither an "available" nor a command.
var tagPattern = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

// ValidTag reports whether tag, as GitHub reports it, is a release tag this
// package passes on: to Check's callers as Latest, and to the release history
// as a version. The release list is data from the network, and this is the one
// place that decides what of it may reach a command line.
func ValidTag(tag string) bool { return tagPattern.MatchString(tag) }

// HasPrereleaseSuffix reports whether tag carries a semver pre-release suffix
// (anything after the `-` that follows X.Y.Z: v0.28.0-rc.20261111,
// v1.0.0-beta.2). Such a tag is a release candidate (D1192): the check and the
// release history skip it, so it never offers itself as an update. The
// criterion is the tag, never GitHub's `prerelease` flag, which every stable
// 0.x release carries (D82, D211).
func HasPrereleaseSuffix(tag string) bool {
	m := tagPattern.FindStringSubmatch(tag)
	return m != nil && m[1] != ""
}

// stableTag is a tag the channel offers: valid, and not a release candidate.
func stableTag(tag string) bool { return ValidTag(tag) && !HasPrereleaseSuffix(tag) }

// cacheEntry is the on-disk cache.
type cacheEntry struct {
	CheckedAt time.Time `json:"checked_at"`
	Latest    string    `json:"latest"`
	ETag      string    `json:"etag,omitempty"`
}

// ErrRecentFailure is returned when the last lookup failed less than
// FailureTTL ago and the network was not asked again.
var ErrRecentFailure = errors.New("the last release lookup failed recently")

// failureEntry is the marker `<cache>.failed`, like `.pending`.
type failureEntry struct {
	At    time.Time `json:"at"`
	Error string    `json:"error,omitempty"`
}

func readFailure(path string) (failureEntry, bool) {
	if path == "" {
		return failureEntry{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return failureEntry{}, false
	}
	var f failureEntry
	if json.Unmarshal(data, &f) != nil || f.At.IsZero() {
		return failureEntry{}, false
	}
	return f, true
}

func writeFailure(path string, f failureEntry) {
	if path == "" {
		return
	}
	data, err := json.Marshal(f)
	if err != nil || os.MkdirAll(filepath.Dir(path), 0o755) != nil {
		return
	}
	f2, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return
	}
	tmp := f2.Name()
	_, werr := f2.Write(data)
	if cerr := f2.Close(); werr != nil || cerr != nil {
		os.Remove(tmp)
		return
	}
	os.Chmod(tmp, 0o644)
	if os.Rename(tmp, path) != nil {
		os.Remove(tmp)
	}
}

// ErrDisabled is returned when the check is turned off, so a caller that
// prints (`update check`) can say why nothing was checked.
var ErrDisabled = errors.New("update check disabled")

// CacheDir is <os.UserCacheDir()>/cartographer.
func CacheDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "cartographer"), nil
}

// DisabledByEnv reports whether EnvDisable turns the check off.
func DisabledByEnv(getenv func(string) string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	switch strings.ToLower(strings.TrimSpace(getenv(EnvDisable))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// Check answers whether a release newer than current exists. The returned
// Result is always usable; the error only explains a degraded answer (a
// failed refresh answered from a stale cache, or no answer at all) and is
// never something a hook should print.
func Check(ctx context.Context, current string, opts Options) (Result, error) {
	res := Result{Current: current}
	// A dev build never checks: it is not on any release line.
	if current == "" || current == "dev" {
		return res, nil
	}
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if opts.Disabled || DisabledByEnv(getenv) {
		return res, ErrDisabled
	}
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}

	cachePath := opts.CacheFile
	if cachePath == "" {
		if dir, err := CacheDir(); err == nil {
			cachePath = filepath.Join(dir, CacheFileName)
		}
	}
	cached, haveCache := readCache(cachePath)

	fresh := haveCache && !cached.CheckedAt.After(now()) && now().Sub(cached.CheckedAt) < TTL
	forced := opts.Force
	if fresh && opts.ForceRefreshOnVersion != "" && cached.Latest == opts.ForceRefreshOnVersion {
		fresh = false
		// The post-upgrade refresh must really ask, like Force: a marker
		// left by an earlier failure would otherwise answer for it.
		forced = true
	}
	if opts.CacheOnly || (fresh && !opts.Force) {
		if !haveCache {
			return res, nil
		}
		return fill(res, cached), nil
	}

	// D1351: a release found not installable yet is not asked about again
	// for PendingTTL. Force (`update check`) still goes out.
	pendPath := ""
	if cachePath != "" {
		pendPath = cachePath + ".pending"
	}
	if !forced {
		if p, ok := readPending(pendPath, opts.Channel); ok && now().Sub(p.At) >= 0 && now().Sub(p.At) < PendingTTL {
			out := res
			if haveCache {
				out = fill(res, cached)
			}
			out.Pending = p.Tag
			return out, fmt.Errorf("%w: %s", ErrNotInstallable, p.Tag)
		}
	}

	failPath := ""
	if cachePath != "" {
		failPath = cachePath + ".failed"
	}
	if !forced {
		if f, ok := readFailure(failPath); ok && now().Sub(f.At) >= 0 && now().Sub(f.At) < FailureTTL {
			out := res
			if haveCache {
				out = fill(res, cached)
			}
			return out, fmt.Errorf("%w: %s", ErrRecentFailure, f.Error)
		}
	}

	entry, err := fetch(ctx, current, cached, haveCache, opts, getenv, now)
	if err != nil {
		var ni *notInstallableError
		if errors.As(err, &ni) {
			writePending(pendPath, pendingEntry{Tag: ni.Tag, Channel: opts.Channel, At: now().UTC()})
			res.Pending = ni.Tag
			// The lookup itself worked: a stale failure marker goes.
			if failPath != "" {
				os.Remove(failPath)
			}
		} else if ctx.Err() == nil {
			// A cancelled caller is not a failed lookup: no marker.
			writeFailure(failPath, failureEntry{At: now().UTC(), Error: err.Error()})
		}
		if haveCache {
			out := fill(res, cached)
			out.Pending = res.Pending
			return out, err
		}
		return res, err
	}
	if pendPath != "" {
		os.Remove(pendPath)
	}
	if failPath != "" {
		os.Remove(failPath)
	}
	writeCache(cachePath, entry)
	return fill(res, entry), nil
}

func fill(res Result, e cacheEntry) Result {
	res.Latest = e.Latest
	res.CheckedAt = e.CheckedAt
	res.Available, res.Kind = Compare(res.Current, e.Latest)
	return res
}

// fetchPage reads one page of the release list. A 304 (only the first page
// carries If-None-Match) stands for the whole list.
func fetchPage(ctx context.Context, hc *http.Client, base string, page int, current string, etag string, getenv func(string) string) (releases []checkRelease, newETag string, notModified bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/releases?per_page=%d&page=%d", base, ReleasesPerPage, page), nil)
	if err != nil {
		return nil, "", false, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "cartographer/"+current)
	if page == 1 && etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if tok := getenv("GITHUB_TOKEN"); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, "", false, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotModified && etag != "":
		return nil, "", true, nil
	case resp.StatusCode != http.StatusOK:
		return nil, "", false, fmt.Errorf("release list: HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, MaxResponseBytes)).Decode(&releases); err != nil {
		return nil, "", false, fmt.Errorf("release list: %w", err)
	}
	return releases, resp.Header.Get("ETag"), false, nil
}

// checkRelease is the part of a release the check reads.
type checkRelease struct {
	TagName string         `json:"tag_name"`
	Draft   bool           `json:"draft"`
	Assets  []releaseAsset `json:"assets"`
}

// fetch reads the release list the way Releases does (per_page=100, pages
// while one is full, up to ReleasesMaxPages) and stops at the first public
// release with a stable version tag. A 304 on the first page keeps the cached
// tag and refreshes only its timestamp.
func fetch(ctx context.Context, current string, cached cacheEntry, haveCache bool, opts Options, getenv func(string) string, now func() time.Time) (cacheEntry, error) {
	base := opts.APIURL
	if base == "" {
		base = getenv(EnvAPIURL)
	}
	if base == "" {
		base = DefaultAPIURL
	}
	base = strings.TrimRight(base, "/")
	// One deadline for every page and the channel check.
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: Timeout}
	}
	etag := ""
	if haveCache && cached.ETag != "" && cached.Latest != "" {
		etag = cached.ETag
	}
	firstETag := ""
	for page := 1; page <= ReleasesMaxPages; page++ {
		releases, pageETag, notModified, err := fetchPage(ctx, hc, base, page, current, etag, getenv)
		if err != nil {
			return cacheEntry{}, err
		}
		if notModified {
			cached.CheckedAt = now().UTC()
			return cached, nil
		}
		if page == 1 {
			firstETag = pageETag
		}
		// The newest release that is public and carries a stable version tag,
		// the rule Releases applies to the history: a draft, a stray tag or a
		// release candidate at the head of the list must not blind the check.
		for _, r := range releases {
			tag := strings.TrimSpace(r.TagName)
			if r.Draft || !stableTag(tag) {
				continue
			}
			// D1350: a release the channel cannot install yet is not
			// announced and nothing is cached, so the next run asks
			// again. Only a newer release costs the extra check.
			if newer, _ := Compare(current, tag); newer && opts.Channel != "" {
				if opts.GOOS == "" {
					opts.GOOS = runtime.GOOS
				}
				if opts.GOARCH == "" {
					opts.GOARCH = runtime.GOARCH
				}
				ok, err := installable(ctx, tag, r.Assets, opts, getenv, hc, "cartographer/"+current)
				if err != nil {
					return cacheEntry{}, &notInstallableError{Tag: tag, Cause: err}
				}
				if !ok {
					return cacheEntry{}, &notInstallableError{Tag: tag}
				}
			}
			return cacheEntry{CheckedAt: now().UTC(), Latest: tag, ETag: firstETag}, nil
		}
		if len(releases) < ReleasesPerPage {
			break
		}
	}
	return cacheEntry{}, errors.New("release list: no release with a version tag")
}

// readCache treats a missing, unreadable or corrupt cache as absent.
func readCache(path string) (cacheEntry, bool) {
	if path == "" {
		return cacheEntry{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cacheEntry{}, false
	}
	var e cacheEntry
	if err := json.Unmarshal(data, &e); err != nil || !stableTag(e.Latest) || e.CheckedAt.IsZero() {
		return cacheEntry{}, false
	}
	return e, true
}

// writeCache replaces the cache atomically (temp + rename). Best effort: a
// cache that cannot be written only means the next check asks again.
func writeCache(path string, e cacheEntry) {
	if path == "" {
		return
	}
	data, err := json.Marshal(e)
	if err != nil {
		return
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		os.Remove(name)
		return
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
	}
}

// Compare reports whether latest is newer than current and, if so, which
// semver component differs. Either side unparseable, or latest not newer,
// means not available: a local build ahead of the last release is never
// "behind". A difference in the pre-release suffix alone (v1.0.0-rc.1 →
// v1.0.0) counts as minor, so an automatic patch never takes it.
func Compare(current, latest string) (bool, string) {
	c, ok1 := parse(current)
	l, ok2 := parse(latest)
	if !ok1 || !ok2 || compare(l, c) <= 0 {
		return false, ""
	}
	switch {
	case l.core[0] != c.core[0]:
		return true, KindMajor
	case l.core[1] != c.core[1]:
		return true, KindMinor
	case l.core[2] != c.core[2]:
		return true, KindPatch
	}
	return true, KindMinor
}

// Cmp orders two versions by semver precedence (-1, 0, 1), the repository's
// single authority for version order. ok is false when either side does not
// parse, and the order is then meaningless.
func Cmp(a, b string) (int, bool) {
	pa, ok1 := parse(a)
	pb, ok2 := parse(b)
	if !ok1 || !ok2 {
		return 0, false
	}
	return compare(pa, pb), true
}

type semver struct {
	core  [3]int
	pre   []string
	after int // commits after the tag of a `git describe` version (-N-g<sha>)
}

// describeSuffix matches the tail `git describe --tags` appends to a build
// made after a tag: -<commits>-g<sha>, optionally -dirty.
var describeSuffix = regexp.MustCompile(`-(\d+)-g[0-9a-f]+(-dirty)?$`)

func parse(v string) (semver, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexByte(v, '+'); i >= 0 {
		v = v[:i]
	}
	var s semver
	if m := describeSuffix.FindStringSubmatchIndex(v); m != nil {
		s.after, _ = strconv.Atoi(v[m[2]:m[3]])
		v = v[:m[0]]
	}
	core := v
	if i := strings.IndexByte(v, '-'); i >= 0 {
		core = v[:i]
		s.pre = strings.Split(v[i+1:], ".")
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return semver{}, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return semver{}, false
		}
		s.core[i] = n
	}
	return s, true
}

// compare orders two versions by semver precedence: a pre-release sorts below
// its release, identifiers compare numerically when both are numbers.
func compare(a, b semver) int {
	for i := 0; i < 3; i++ {
		if a.core[i] != b.core[i] {
			if a.core[i] < b.core[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(a.pre) == 0 && len(b.pre) == 0:
		return compareAfter(a, b)
	case len(a.pre) == 0:
		return 1
	case len(b.pre) == 0:
		return -1
	}
	for i := 0; i < len(a.pre) && i < len(b.pre); i++ {
		if c := compareIdent(a.pre[i], b.pre[i]); c != 0 {
			return c
		}
	}
	switch {
	case len(a.pre) < len(b.pre):
		return -1
	case len(a.pre) > len(b.pre):
		return 1
	}
	return compareAfter(a, b)
}

// compareAfter orders two versions of the same tag: a describe build with
// commits after it is newer than the tag and older than the next release.
func compareAfter(a, b semver) int {
	switch {
	case a.after < b.after:
		return -1
	case a.after > b.after:
		return 1
	}
	return 0
}

func compareIdent(a, b string) int {
	an, aerr := strconv.Atoi(a)
	bn, berr := strconv.Atoi(b)
	switch {
	case aerr == nil && berr == nil:
		switch {
		case an < bn:
			return -1
		case an > bn:
			return 1
		}
		return 0
	case aerr == nil:
		return -1 // numeric identifiers sort below alphanumeric ones
	case berr == nil:
		return 1
	}
	return strings.Compare(a, b)
}
