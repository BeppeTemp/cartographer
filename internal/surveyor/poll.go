package surveyor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/BeppeTemp/cartographer/internal/client"
	"github.com/BeppeTemp/cartographer/internal/surveyor/connector"
	"github.com/BeppeTemp/cartographer/internal/surveyor/feed"
	"github.com/BeppeTemp/cartographer/internal/surveyor/poll"
	"github.com/BeppeTemp/cartographer/internal/surveyor/recipe"
)

// The poll task kind (D1262): it turns what a feed brought into IngestUnits.
// Listing needs no model; the one model call, per NEW unit, returns data that
// this code validates and writes. Nothing is kept locally: the cursor and the
// lease live in the feed Source (package feed), the listing is per call, and
// the unit is the idempotency token.

const (
	pollKindName = "poll"
	// pollMaxOutput caps the answer of the one model call.
	pollMaxOutput = 2000
	// pollContentMax caps the text of an entry the shaping call sees: enough to
	// tell which pages a document concerns, about 1.5k tokens a new unit.
	pollContentMax = 6 << 10
	// pollListTimeout is the least a poll waits for a recipe (pollCap).
	pollListTimeout = 15 * time.Minute
	pollCapMargin   = time.Minute
	pollFeedMax     = 500
)

// pollFetchBudget bounds the content one poll fetches in total: the default
// max_output_bytes, which is what inline content in one listing can weigh. It is
// checked before each batch, so a poll holds at most the budget plus one batch
// (recipe.MaxFetchKeys entries of max_content_bytes). A var for the tests.
var pollFetchBudget = 8 << 20

// Codes of feed_error written by the poll (package feed adds bad_field).
const (
	codeRecipeUnknown = "recipe_unknown"
	codeRecipeShape   = "recipe_shape"
	codeNoPlan        = "no_ingest_plan"
	codeAmbiguousPlan = "ambiguous_ingest_plan"
	codeListFailed    = "list_failed"
	codeFetchFailed   = recipe.CodeFetchFailed
	codeProtocol      = "protocol_error"
	codeUnitRefused   = "unit_refused"
	codeGrant         = "grant_exhausted"
	codeModelFailed   = "model_failed"
)

// pollRetryBackoff is how long a feed whose model call failed waits before the
// poll tries it again, when its interval is longer: the failure may be a blip,
// and the interval is a day by default.
const pollRetryBackoff = 15 * time.Minute

// builtinConnector is the connector a document Source of a built-in recipe names.
var builtinConnector = map[string]string{"git-docs": "git"}

// PollKind is the registration of the poll task kind.
func PollKind() Kind {
	return Kind{
		Name:    pollKindName,
		Options: []KindOption{schemaOption("default_interval"), schemaOption("min_interval"), schemaOption("max_entries")},
		Validate: func(o map[string]any) error {
			def, _ := o["default_interval"].(time.Duration)
			min, _ := o["min_interval"].(time.Duration)
			if min <= 0 {
				return errors.New("min_interval must be above zero")
			}
			if def < min {
				return errors.New("default_interval must be at least min_interval")
			}
			if n, _ := o["max_entries"].(int); n < 1 {
				return errors.New("max_entries must be at least 1")
			}
			return nil
		},
		Build: func(o map[string]any) (Instance, error) {
			def, _ := o["default_interval"].(time.Duration)
			min, _ := o["min_interval"].(time.Duration)
			n, _ := o["max_entries"].(int)
			return &pollInstance{def: def, min: min, maxEntries: n, now: time.Now}, nil
		},
	}
}

type pollInstance struct {
	def, min   time.Duration
	maxEntries int
	now        func() time.Time

	reg    *recipe.Registry
	regErr error
	checks *CheckLog           // the last check of each recipe, for the settings report; nil records nothing
	hosts  map[string][]string // built-in recipe -> its allowed hosts
	secret map[string]string   // connector credential variables, for redaction
	clone  recipe.CloneFunc    // nil = https; tests inject a fixture
	// connector is the connector a document Source of each recipe names: git for
	// git-docs, the recipe's own for an exec recipe.
	connector map[string]string

	// checked is when a system poll last found nothing to write: feed_checked_at is
	// not moved for it (a commit per interval for nothing), so the schedule is
	// kept here, in memory like the ingest skip set; a restart polls once more.
	mu      sync.Mutex
	checked map[string]time.Time
	// unknownSeen is the recipe last logged for each "kb\x00id" skipped for a
	// recipe this Surveyor does not know: one line per change, and bounded by the
	// number of Sources, not by the names an author tries.
	unknownSeen map[string]string
}

// noteChecked records a poll of the feed that wrote nothing; the key is the KB
// too, since two KBs of a perimeter may hold a Source of the same id.
func (in *pollInstance) noteChecked(kb, id string, at time.Time) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.checked == nil {
		in.checked = map[string]time.Time{}
	}
	in.checked[kb+"\x00"+id] = at
}

// checkedAt is the later of the Source's feed_checked_at and the last quiet poll.
func (in *pollInstance) checkedAt(kb, id string, written time.Time) time.Time {
	in.mu.Lock()
	defer in.mu.Unlock()
	if t := in.checked[kb+"\x00"+id]; t.After(written) {
		return t
	}
	return written
}

// NewRecipeRegistry is the one builder of the recipe registry from a loaded
// config: the poll task and any dry run of a recipe use it, so they see the same
// recipes. clone nil = https.
func NewRecipeRegistry(cfg *Config, clone recipe.CloneFunc) (*recipe.Registry, error) {
	f := &fetcher{allowPrivate: cfg.FetchAllowPrivate}
	return recipe.NewRegistry(recipe.Options{
		GitHosts: cfg.GitAllowHosts, Instructions: cfg.RecipeInstructions, Clone: clone,
		FetchHosts: cfg.FetchAllowHosts, InsecureHTTP: cfg.FetchAllowInsecureHTTP, Get: f.page,
		Exec: cfg.ExecRecipes, Plugin: cfg.starlarkRecipes(),
	})
}

// Bind builds the recipe registry from the config.
func (in *pollInstance) Bind(cfg *Config, _ Profile) {
	in.reg, in.regErr = NewRecipeRegistry(cfg, in.clone)
	in.checks = cfg.Checks
	in.hosts = builtinHosts(cfg)
	in.secret = map[string]string{}
	in.connector = map[string]string{}
	for k, v := range builtinConnector {
		in.connector[k] = v
	}
	for _, x := range cfg.runnable() {
		in.connector[x.Name] = x.Connector
		for k, v := range x.Env {
			in.secret["recipe-"+x.Name+"/"+k] = v
		}
	}
	for _, c := range cfg.Connectors {
		for _, m := range []map[string]string{c.Env, c.Headers} {
			for k, v := range m {
				in.secret[c.Name+"/"+k] = v
			}
		}
		if c.TokenEnv != "" {
			in.secret[c.Name+"/token"] = c.TokenEnv
		}
	}
}

// builtinHosts maps each built-in recipe to the host list its locator must match.
func builtinHosts(cfg *Config) map[string][]string {
	return map[string][]string{"git-docs": cfg.GitAllowHosts, "http-pages": cfg.FetchAllowHosts}
}

type pollItem struct {
	f      feed.Feed
	perr   error
	system bool // source_shape: system (D1372): listed after a check, diffed by the surveyor
}

type listOut struct {
	Results []struct {
		ID          string         `json:"id"`
		Fields      map[string]any `json:"fields"`
		ContentHash string         `json:"content_hash"`
	} `json:"results"`
	Truncated bool `json:"truncated"`
	Total     int  `json:"total"`
}

// conceptList asks concept_list and, when the answer says truncated, asks again
// with limit set to its total.
func conceptList(tools ToolCaller, args map[string]any) (listOut, error) {
	var l listOut
	for try := 0; try < 2; try++ {
		text, err := callOK(tools, "concept_list", args)
		if err != nil {
			return l, err
		}
		l = listOut{}
		if err := client.DecodeResult(text, &l); err != nil {
			NoteContract(tools, "concept_list")
			return l, fmt.Errorf("concept_list: %w", err)
		}
		if !l.Truncated || l.Total <= 0 {
			break
		}
		args["limit"] = l.Total
	}
	return l, nil
}

// fields turns the JSON lists of a concept_list answer into the []string the
// feed package reads.
func plainFields(f map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range f {
		if l, ok := v.([]any); ok {
			ss := make([]string, 0, len(l))
			for _, x := range l {
				s, _ := x.(string)
				ss = append(ss, s)
			}
			out[k] = ss
			continue
		}
		out[k] = v
	}
	return out
}

func strList(v any) []string {
	switch l := v.(type) {
	case []any:
		var out []string
		for _, x := range l {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		return []string{l}
	}
	return nil
}

// Next offers the due feed checked longest ago. The runner's tried set is the
// "attempted in this run" set: a feed is due again only after feed_checked_at
// (which the lease and a failure both move) plus its interval, or, after a
// failure that may pass, at its feed_retry_after.
func (in *pollInstance) Next(_ context.Context, kb string, tools ToolCaller) (*WorkItem, error) {
	if in.regErr != nil {
		return nil, in.regErr
	}
	now := in.now()
	var best *pollItem
	for _, q := range []struct {
		where  []string
		system bool
	}{{[]string{"type=Source", "source_shape=feed"}, false},
		// ingest_status: skipped is the operator's off switch for a system.
		{[]string{"type=Source", "source_shape=system", "ingest_status!=skipped"}, true}} {
		l, err := conceptList(tools, map[string]any{"where": q.where, "fields": feed.QueryFieldsWithHash(), "limit": pollFeedMax})
		if err != nil {
			return nil, err
		}
		// feed_retry_after is a ninth key, past the cap of one concept_list: a
		// second list reads it. A failure of it only costs the shorter wait.
		retry := map[string]any{}
		if rl, rerr := conceptList(tools, map[string]any{"where": q.where, "fields": []string{feed.KeyRetryAfter}, "limit": pollFeedMax}); rerr == nil {
			for _, r := range rl.Results {
				retry[r.ID] = r.Fields[feed.KeyRetryAfter]
			}
		}
		for _, r := range l.Results {
			ent := feed.Entry{ID: r.ID, Fields: plainFields(r.Fields), ContentHash: r.ContentHash}
			if v, ok := retry[r.ID]; ok {
				ent.Fields[feed.KeyRetryAfter] = v
			}
			f, perr := feed.Parse(ent, in.def, in.min)
			f.CheckedAt = in.checkedAt(kb, r.ID, f.CheckedAt)
			// The raw field, not f.Recipe: feed.Parse returns a zero Feed on a bad
			// feed_interval, and a Source of another perimeter stays its owner's.
			rawRecipe, _ := ent.Fields["recipe"].(string)
			if !in.knowsRecipe(rawRecipe) {
				// Another perimeter's Source, or a typo: either way this Surveyor
				// writes nothing, a feed_error and a feed_checked_at stamped here
				// would delay the owner's poll and make its Source look broken.
				in.noteUnknownRecipe(kb, r.ID, rawRecipe)
				continue
			}
			due := perr == nil && f.Due(now)
			if perr != nil {
				// A feed that does not parse is recorded as bad_field, at most once
				// per default interval.
				f = feed.Feed{ID: r.ID, ContentHash: r.ContentHash}
				if s, ok := ent.Fields[feed.KeyCheckedAt].(string); ok {
					f.CheckedAt, _ = time.Parse(time.RFC3339, s)
				}
				f.CheckedAt = in.checkedAt(kb, r.ID, f.CheckedAt)
				f.Interval = in.def
				due = f.Due(now)
			}
			if due && (best == nil || f.CheckedAt.Before(best.f.CheckedAt) || (f.CheckedAt.Equal(best.f.CheckedAt) && f.ID < best.f.ID)) {
				best = &pollItem{f: f, perr: perr, system: q.system}
			}
		}
	}
	if best == nil {
		return nil, nil
	}
	return &WorkItem{Key: best.f.ID, Data: *best}, nil
}

func (in *pollInstance) knowsRecipe(name string) bool {
	_, ok := in.reg.Get(name)
	return ok
}

// noteUnknownRecipe is the operator's signal for a Source left alone: one log
// line per Source and recipe and process. `cartographer surveyor source test`
// still reports recipe_unknown for it.
func (in *pollInstance) noteUnknownRecipe(kb, id, recipe string) {
	key := kb + "\x00" + id
	in.mu.Lock()
	defer in.mu.Unlock()
	if last, ok := in.unknownSeen[key]; ok && last == recipe {
		return
	}
	if in.unknownSeen == nil {
		in.unknownSeen = map[string]string{}
	}
	in.unknownSeen[key] = recipe
	// %q: the name is the author's, an escape sequence in it must not reach a terminal.
	what := fmt.Sprintf("recipe %q is not known to this Surveyor (another perimeter's, or a misspelled name)", oneLineClip(recipe, 80))
	if recipe == "" {
		what = "it names no recipe (a feed kept by an agent, or a Source missing its recipe)"
	}
	log.Printf("surveyor: poll leaves %s/%s alone: %s", kb, id, what)
}

// pollRun is one feed's run and its counters.
type pollRun struct {
	in   *pollInstance
	rt   Runtime
	f    feed.Feed
	hash string // if_match of the next patch of the feed Source
	now  time.Time
	res  Result

	seen, sources, created, reused, skipped, removed int
	superseded                                       int
	code                                             string // feed_error written, when skipped
	summary                                          string // set by the system poll
}

// Run polls one feed.
func (in *pollInstance) Run(ctx context.Context, item *WorkItem, rt Runtime) (Result, error) {
	pi := item.Data.(pollItem)
	r := &pollRun{in: in, rt: rt, f: pi.f, hash: pi.f.ContentHash, now: in.now()}
	err := r.run(ctx, pi)
	if err != nil && ctx.Err() == nil {
		// A run that failed without recording anything would be offered again by
		// the next Next, ahead of every other feed: the schedule moves in memory.
		in.noteChecked(rt.KB, r.f.ID, r.now)
	}
	r.res.Units = r.created + r.reused
	r.res.Summary = fmt.Sprintf("poll %s: %d entries, %d sources registered, %d units created, %d reused, %d superseded, %d already handled, %d removals seen", r.f.ID, r.seen, r.sources, r.created, r.reused, r.superseded, r.skipped, r.removed)
	if r.summary != "" && r.code == "" {
		r.res.Summary = r.summary
	}
	if r.code != "" {
		r.res.Summary = fmt.Sprintf("poll %s: skipped, %s", r.f.ID, r.code)
	}
	return r.res, err
}

// lease writes the lease; lost is true when another replica holds the feed (the
// run is then over, with nothing written).
func (r *pollRun) lease() (lost bool, err error) {
	args, err := r.f.Lease(r.now)
	if err != nil {
		return false, err
	}
	if r.hash, err = r.patch(args, "poll "+r.f.ID); err != nil {
		if errors.Is(err, feed.ErrLeaseLost) {
			r.code = "lease_lost"
			return true, nil
		}
		return false, err
	}
	return false, nil
}

func (r *pollRun) patch(args map[string]any, reason string) (string, error) {
	args["reason"] = reason
	text, err := callOK(r.rt.Tools, "concept_patch", args)
	if err != nil {
		if isStale(err) {
			return "", feed.ErrLeaseLost
		}
		return "", err
	}
	r.res.Commits++
	return feed.WriteHash(text)
}

// fail records why the feed was not polled. The detail may come from a recipe
// or a connector, so the values of the connectors' credential variables are
// replaced before it reaches the Source (feed_error is KB text).
func (r *pollRun) fail(code, detail string) error { return r.failRetry(code, detail, false) }

// failRetry is fail for a failure that may pass by itself: with retry, the feed
// is also due again after pollRetryBackoff (feed_retry_after) when that is
// sooner than its interval. Only the first failure of a streak asks for it: a
// Source that already carries this code is retried at its interval, or a feed
// that stays down would be written to every few minutes.
func (r *pollRun) failRetry(code, detail string, retry bool) error {
	for _, k := range sortedKeys(r.in.secret) {
		detail = connector.RedactEnv(detail, map[string]string{k: r.in.secret[k]})
	}
	r.code = code
	cur, rerr := readConcept(r.rt.Tools, r.f.ID)
	if rerr == nil && str(cur.Frontmatter, feed.KeyError) == feed.ErrorLine(code, detail) {
		// The Source already says this: a repeated failure writes nothing, and
		// the schedule moves in memory so it is not retried in a tight loop.
		r.in.noteChecked(r.rt.KB, r.f.ID, r.now)
		return nil
	}
	var retryAfter time.Time
	if retry && rerr == nil && pollRetryBackoff < r.f.Interval && !strings.HasPrefix(str(cur.Frontmatter, feed.KeyError), code+": ") {
		retryAfter = r.now.Add(pollRetryBackoff)
	}
	args, err := r.f.FailRetry(r.hash, code, detail, r.now, retryAfter)
	if err != nil {
		return err
	}
	if _, err := r.patch(args, "poll "+r.f.ID); err != nil && !errors.Is(err, feed.ErrLeaseLost) {
		return err
	}
	return nil
}

func sortedKeys(m map[string]string) []string {
	k := make([]string, 0, len(m))
	for n := range m {
		k = append(k, n)
	}
	sort.Strings(k)
	return k
}

func (r *pollRun) run(ctx context.Context, pi pollItem) error {
	in, f, tools := r.in, r.f, r.rt.Tools
	reason := "poll " + f.ID
	// 1. Preconditions, before any lease (feedPreconditions: the dry run of a
	// recipe calls the same function).
	rec, pf := feedPreconditions(in.reg, in.hosts, f, pi.perr, pi.system)
	if pf != nil {
		return r.fail(pf.Code, pf.Detail)
	}
	// 2. Lease: the loser of the compare-and-swap skips the feed silently. A
	// system takes it later, once the observation says there is something to
	// write: a poll that finds nothing leaves the Source untouched.
	if !pi.system {
		if lost, err := r.lease(); lost || err != nil {
			return err
		}
	}
	// 3. Plan and unit map.
	plans, err := conceptList(tools, map[string]any{"where": []string{"type=IngestPlan", "sources=" + f.ID}, "fields": []string{"status", "maps"}})
	if err != nil {
		return err
	}
	switch len(plans.Results) {
	case 0:
		return r.fail(codeNoPlan, "no IngestPlan lists this feed in sources")
	case 1:
	default:
		return r.fail(codeAmbiguousPlan, fmt.Sprintf("%d IngestPlans list this feed in sources", len(plans.Results)))
	}
	planID, maps := plans.Results[0].ID, strList(plans.Results[0].Fields["maps"])
	units, err := conceptList(tools, map[string]any{"where": []string{"type=IngestUnit", "plan=" + planID},
		"fields": []string{"status", "content_asset", "source", "observed_group", "observed_revision", "observed_at"}})
	if err != nil {
		return err
	}
	// have maps an existing unit ID to whether it is a staged unit of ours that
	// still lacks its content (WP7): draft with a content_asset.
	have := map[string]bool{}
	docs := newDocUnits()
	var ids []string
	for _, u := range units.Results {
		have[u.ID] = str(u.Fields, "status") == "draft" && str(u.Fields, "content_asset") != ""
		ids = append(ids, u.ID)
		docs.add(u.ID, plainFields(u.Fields))
	}
	sort.Strings(ids)
	unitMap, _, _ := strings.Cut(planID, "/")
	if len(ids) > 0 {
		unitMap, _, _ = strings.Cut(ids[0], "/")
	}
	if !strings.Contains(planID, "/") && len(ids) == 0 {
		return r.fail(codeUnitRefused, "the plan is not inside a map, so there is no map for its units")
	}
	if pi.system {
		return r.runSystem(ctx, rec, planID, maps, unitMap)
	}
	// 4. List (no model; listFeed is shared with the dry run of a recipe).
	listing, pf, lerr := listFeed(ctx, rec, f, in.maxEntries)
	if lerr != nil {
		return lerr
	}
	if pf != nil {
		return r.fail(pf.Code, pf.Detail)
	}
	// 5. Entries, in listing order. The unit is the idempotency token: the order
	// per entry (unit exists -> skip; shape it; register the Source and reset it
	// to pending; create the unit) lets a crash anywhere re-list the same entries
	// and converge, never repeats a model call for an entry that has its unit,
	// and leaves no Source without a unit behind a failed model call.
	plan, perr := readConcept(tools, planID)
	if perr != nil {
		// Shaping units without the plan's body would write them wrong: end the
		// poll for a retry at the next due time (Run notes the schedule).
		return perr
	}
	// Content the recipe lists without (the fetch verb) is asked for the entries
	// that still need a unit, or a staged one that lacks its asset, before the
	// loop: the source's credential stays in the recipe, and a failure ends the
	// poll with the cursor untouched.
	pf, ferr := fetchContent(ctx, rec, f, listing.Entries, func(e recipe.Entry) bool {
		if e.Change == recipe.Removed || e.Content != "" {
			return false
		}
		staged, exists := have[docs.unitID(unitMap, f, e)]
		return !exists || staged
	})
	if ferr != nil {
		return ferr
	}
	if pf != nil {
		return r.fail(pf.Code, pf.Detail)
	}
	for _, e := range listing.Entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		r.seen++
		if e.Change == recipe.Removed {
			r.removed++ // never acted on: the surveyor deletes and archives nothing
			continue
		}
		locator := entryLocator(f, e)
		id := docs.unitID(unitMap, f, e)
		if staged, exists := have[id]; exists && !(staged && e.Content != "") {
			r.skipped++ // handled; a staged unit with no content to redo it from stays inert
			continue
		} else if exists {
			// Resume a unit a crash left staged: redo the idempotent steps.
			opened, err := r.stage(id, e.Content, "poll "+f.ID)
			if err != nil {
				return r.fail(codeUnitRefused, "entry "+oneLineClip(e.Key, 80)+": "+oneLineClip(err.Error(), 200))
			}
			if opened {
				r.created++
			} else {
				r.skipped++
			}
			continue
		}
		stop, err := r.entry(ctx, rec, e, locator, id, unitMap, planID, plan.Body, maps)
		if err != nil || stop {
			return err
		}
	}
	// 7. Advance, only after every entry is handled (the cursor is opaque).
	args, err := f.Advance(r.hash, listing.NextCursor, in.now())
	if err != nil {
		return err
	}
	if _, err := r.patch(args, reason); err != nil && !errors.Is(err, feed.ErrLeaseLost) {
		return err
	}
	return nil
}

// docKey is one document: its Source and the entry's key (observed_group).
type docKey struct{ source, group string }

type docUnit struct{ id, revision, at string }

// docUnits indexes the plan's units by document. A unit without observed_group is
// left out of newest and count: a planner may split one Source into several units
// that are all current, so none of them says which revision the KB holds.
type docUnits struct {
	source map[string]string // unit ID -> Source
	newest map[docKey]docUnit
	count  map[docKey]int
}

func newDocUnits() docUnits {
	return docUnits{source: map[string]string{}, newest: map[docKey]docUnit{}, count: map[docKey]int{}}
}

func (d docUnits) add(id string, fm map[string]any) {
	d.source[id] = str(fm, "source")
	k := docKey{str(fm, "source"), str(fm, "observed_group")}
	if k.group == "" {
		return
	}
	d.count[k]++
	u := docUnit{id, str(fm, "observed_revision"), str(fm, "observed_at")}
	if n, ok := d.newest[k]; !ok || u.at > n.at || (u.at == n.at && u.id > n.id) {
		d.newest[k] = u
	}
}

// unitID is the ID of the unit of an entry: the one of its revision, unless the
// document has a newer unit. That one when it has this revision; else the
// document went back to an earlier text, and the ID is a free revisit one.
func (d docUnits) unitID(unitMap string, f feed.Feed, e recipe.Entry) string {
	locator := entryLocator(f, e)
	id := poll.UnitID(unitMap, f.ID, locator, e.Revision, e.Key)
	source, exists := d.source[id]
	if !exists {
		return id
	}
	k := docKey{source, e.Key}
	n, ok := d.newest[k]
	if !ok {
		return id
	}
	if n.revision == e.Revision {
		return n.id
	}
	for seq := d.count[k]; ; seq++ {
		next := poll.RevisitID(unitMap, f.ID, locator, e.Revision, e.Key, seq)
		if _, taken := d.source[next]; !taken {
			return next
		}
	}
}

// pollFailure is a reason the poll does not handle a feed: the feed_error it
// writes.
type pollFailure struct{ Code, Detail string }

// feedPreconditions is step 1 of the poll, before any lease: the Source parsed,
// its recipe known and of the shape the Source declares (feed or system; the
// recipe's shape decides, a mismatch either way is recipe_shape), a built-in's
// locator on its host list. The dry run of a recipe (SourceTest) calls this same
// function, never a copy: a copy would pass scripts that the surveyor then refuses.
func feedPreconditions(reg *recipe.Registry, hosts map[string][]string, f feed.Feed, perr error, system bool) (recipe.Recipe, *pollFailure) {
	if perr != nil {
		var fe *feed.Error
		code, detail := feed.CodeBadField, perr.Error()
		if errors.As(perr, &fe) {
			code, detail = fe.Code, fe.Detail
		}
		return nil, &pollFailure{code, detail}
	}
	rec, ok := reg.Get(f.Recipe)
	switch {
	case !ok:
		return nil, &pollFailure{codeRecipeUnknown, fmt.Sprintf("recipe %q is not known to this Surveyor", f.Recipe)}
	case system && rec.Shape() != recipe.ShapeSystem:
		// The recipe's shape, not the Source's label, decides whether the check
		// applies: a mismatch either way is refused, so a KB writer cannot dodge it.
		return nil, &pollFailure{codeRecipeShape, fmt.Sprintf("recipe %q does not list a system", f.Recipe)}
	case !system && rec.Shape() != recipe.ShapeFeed:
		return nil, &pollFailure{codeRecipeShape, fmt.Sprintf("recipe %q does not list a feed", f.Recipe)}
	}
	if hs, builtin := hosts[f.Recipe]; builtin {
		if u, err := url.Parse(f.Locator); err != nil || !recipe.HostAllowed(u.Hostname(), hs) {
			return nil, &pollFailure{recipe.CodeHostNotAllowed, "the locator's host is not on the allowed list of this recipe"}
		}
	}
	return rec, nil
}

// feedRequest is the Request the poll (and the dry run) send to a feed recipe.
func feedRequest(f feed.Feed, maxEntries int) recipe.Request {
	return recipe.Request{ID: f.ID, Locator: f.Locator, SourceKind: f.SourceKind, Include: f.Include, Cursor: f.Cursor, MaxEntries: maxEntries}
}

// entryLocator is what the unit executor fetches for an entry: its own locator,
// else the Source's with the key as a fragment.
func entryLocator(f feed.Feed, e recipe.Entry) string {
	if e.Locator != "" {
		return e.Locator
	}
	return f.Locator + "#" + url.PathEscape(e.Key)
}

// pollCap bounds one context of the poll in which the recipe is called `calls`
// times: never under pollListTimeout, and over what the recipe's own timeout
// allows those calls, by a margin that lets the recipe's timeout end first and
// say so. A built-in recipe has no timeout of its own.
func pollCap(rec recipe.Recipe, calls int) time.Duration {
	if t, ok := rec.(interface{ Timeout() time.Duration }); ok {
		return max(pollListTimeout, time.Duration(calls)*t.Timeout()+pollCapMargin)
	}
	return pollListTimeout
}

// fetchContent asks the recipe for the content of the entries `need` selects, in
// batches of recipe.MaxFetchKeys, and sets it on them. The poll and the dry run
// of a recipe both call it. A recipe without fetch (ErrUnsupported) leaves the
// entries as listed; a non-nil error is the context ending, a *pollFailure what
// the poll writes to feed_error (fetch_failed, protocol_error).
func fetchContent(ctx context.Context, rec recipe.Recipe, f feed.Feed, entries []recipe.Entry, need func(recipe.Entry) bool) (*pollFailure, error) {
	fr, ok := rec.(recipe.Fetcher)
	if !ok {
		return nil, nil
	}
	var idx []int
	for i, e := range entries {
		if need(e) {
			idx = append(idx, i)
		}
	}
	fetched := 0
	for len(idx) > 0 && fetched < pollFetchBudget {
		n := min(len(idx), recipe.MaxFetchKeys)
		keys := make([]string, n)
		for j, i := range idx[:n] {
			keys[j] = entries[i].Key
		}
		fctx, cancel := context.WithTimeout(ctx, pollCap(rec, 1))
		got, err := fr.Fetch(fctx, feedRequest(f, 0), keys)
		cancel()
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.Is(err, recipe.ErrUnsupported):
			return nil, nil
		case err != nil:
			code, detail := codeFetchFailed, err.Error()
			var re *recipe.Error
			if errors.As(err, &re) {
				code, detail = re.Code, re.Detail
			}
			return &pollFailure{code, detail}, nil
		}
		for _, i := range idx[:n] {
			entries[i].Content = got[entries[i].Key]
			fetched += len(entries[i].Content)
		}
		idx = idx[n:]
	}
	return nil, nil
}

// listFeed is step 4 of the poll: one recipe listing and the checks on it. A
// non-nil error is the context ending; a *pollFailure is what the poll writes to
// feed_error.
func listFeed(ctx context.Context, rec recipe.Recipe, f feed.Feed, maxEntries int) (recipe.Listing, *pollFailure, error) {
	lctx, cancel := context.WithTimeout(ctx, pollCap(rec, 1))
	listing, lerr := rec.List(lctx, feedRequest(f, maxEntries))
	cancel()
	if lerr != nil {
		if ctx.Err() != nil {
			return listing, nil, ctx.Err()
		}
		code, detail := codeListFailed, lerr.Error()
		var re *recipe.Error
		if errors.As(lerr, &re) {
			detail = re.Detail
			if re.Code == recipe.CodeCursorInvalid || re.Code == recipe.CodeHostNotAllowed {
				code = re.Code
			}
		}
		return listing, &pollFailure{code, detail}, nil
	}
	if len(listing.NextCursor) > feed.MaxCursorBytes {
		return listing, &pollFailure{codeProtocol, "the listing's cursor is too long"}, nil
	}
	for _, e := range listing.Entries {
		if e.Key == "" || !slices.Contains([]string{recipe.Added, recipe.Modified, recipe.Removed}, e.Change) {
			return listing, &pollFailure{codeProtocol, "the listing has an entry with no key or an unknown change"}, nil
		}
	}
	return listing, nil, nil
}

func oneLineClip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = truncateBytes(s, n)
	}
	return s
}

// entry handles one added or modified entry. stop means the run ends here with
// the cursor untouched (a failure written, or the grant spent).
func (r *pollRun) entry(ctx context.Context, rec recipe.Recipe, e recipe.Entry, locator, id, unitMap, planID, planBody string, maps []string) (stop bool, err error) {
	tools := r.rt.Tools
	reason := "poll " + r.f.ID
	title := oneLineClip(e.Title, 120)
	if title == "" {
		title = oneLineClip(e.Key, 120)
	}
	// b. The document's Source, if it is registered already: its latest unit is
	// reused (a changed document keeps its targets). Nothing is registered yet: a
	// model call that fails must leave no Source without its unit behind, because
	// a later poll could not tell it from a new document (#2379).
	existing, err := r.findSource(locator)
	if err != nil {
		return true, err
	}
	var prev *prevUnit
	var supersede []map[string]any
	if existing != "" {
		if prev, supersede, err = r.previous(unitMap, existing, e.Key, id); err != nil {
			return true, r.lookupFailed(e, err)
		}
	}
	fm := map[string]any{"type": "IngestUnit", "shape": "ingest-unit", "title": title, "plan": planID,
		"status": "open", "timestamp": r.in.now().UTC().Format(time.RFC3339),
		"observed_group": e.Key, "observed_revision": e.Revision, "observed_at": r.now.UTC().Format(time.RFC3339)}
	if e.Content != "" {
		// Inline content (WP7): staged as draft, which work_list never offers,
		// until the asset exists.
		fm["status"], fm["content_asset"] = "draft", poll.ContentAsset
	}
	registered := false
	var problem string
	for attempt := 0; attempt < 2; attempt++ {
		var body string
		if prev != nil {
			for k, v := range prev.fm {
				fm[k] = v
			}
			body = "Revision " + oneLineClip(e.Revision, 80) + " of this document changed since the previous unit of this Source; the brief below is that unit's.\n\n" + prev.body
		} else {
			// c. Shape the unit: one model call.
			ans, cut, bad, err := r.model(ctx, rec, e, planBody, maps, problem)
			if err != nil {
				return true, r.modelFailed(ctx, e, err)
			}
			if cut {
				// Recorded, so the operator sees why the feed stalled; the cursor is
				// untouched and the next poll skips the finished entries.
				return true, r.fail(codeGrant, "the grant cannot cover another model call; entries already handled are kept")
			}
			if bad != "" {
				problem = bad // one retry with the problem, then unit_refused
				continue
			}
			fm["targets"], fm["extract"], fm["verify"], fm["executor"] = ans.Targets, strings.TrimSpace(ans.Extract), strings.TrimSpace(ans.Verify), ans.Executor
			body = ans.Body
		}
		// Register the document Source, once, just before the unit that names it:
		// no sha256, which would make dedup by hash split a modified document into
		// a second Source.
		if !registered {
			sid, stop, err := r.register(e, title, locator, reason)
			if stop || err != nil {
				return true, err
			}
			fm["source"], registered = sid, true
		}
		body = withPlanLink(body, planID)
		// d. Create the unit, create-only (no if_match): a lost race is "exists".
		create := func() (client.ToolOutput, error) {
			ops := append([]map[string]any{unitWriteOp(id, fm, body)}, supersede...)
			return tools.CallTool("concept_batch", map[string]any{"reason": reason, "operations": ops})
		}
		out, err := create()
		if err == nil && out.IsError && len(supersede) > 0 && strings.Contains(out.Text, "stale_write") {
			// An older unit changed under the poll: look it up again, once.
			if _, supersede, err = r.previous(unitMap, existing, e.Key, id); err != nil {
				return true, r.lookupFailed(e, err)
			}
			out, err = create()
		}
		if err != nil {
			return true, err
		}
		if !out.IsError {
			r.res.Commits++
			r.superseded += len(supersede)
			if prev != nil {
				r.reused++
			} else {
				r.created++
			}
			return false, r.finishStage(id, e.Content, reason, e)
		}
		if _, rerr := readConcept(tools, id); rerr == nil {
			r.skipped++ // exists: another replica made it first
			return false, nil
		}
		problem = oneLineClip(out.Text, 400)
		if prev != nil {
			break
		}
	}
	return true, r.fail(codeUnitRefused, "entry "+oneLineClip(e.Key, 80)+": "+problem)
}

// findSource is the ID of the Source already registered for locator, "" when
// there is none. It asks the same question source_register answers with
// duplicate: true (an exact locator), without writing.
func (r *pollRun) findSource(locator string) (string, error) {
	l, err := conceptList(r.rt.Tools, map[string]any{"where": []string{"type=Source", "locator=" + locator}, "fields": []string{"locator"}})
	if err != nil {
		return "", err
	}
	if len(l.Results) == 0 {
		return "", nil
	}
	return l.Results[0].ID, nil
}

// register records the document Source of an entry and returns its ID. A
// refusal of the server ends the run with protocol_error (stop, nil error).
func (r *pollRun) register(e recipe.Entry, title, locator, reason string) (id string, stop bool, err error) {
	f, tools := r.f, r.rt.Tools
	kind := f.SourceKind
	if kind == "" {
		kind = "document"
	}
	text, err := callOK(tools, "source_register", map[string]any{
		"title": title, "source_kind": kind, "locator": locator, "source_shape": "document",
		"connector": r.in.connector[f.Recipe], "recipe": f.Recipe, "ingest_status": "pending",
		"map": strings.SplitN(f.ID, "/", 2)[0], "reason": reason,
	})
	if err != nil {
		var te *toolError
		if errors.As(err, &te) {
			return "", true, r.fail(codeProtocol, "entry "+oneLineClip(e.Key, 80)+": "+oneLineClip(te.text, 200))
		}
		return "", true, err
	}
	var reg struct {
		ID           string `json:"id"`
		Duplicate    bool   `json:"duplicate"`
		IngestStatus string `json:"ingest_status"`
	}
	// First object only: a pending git sync appends a second block (#2104).
	if client.DecodeResult(text, &reg) != nil || reg.ID == "" {
		return "", true, r.fail(codeProtocol, "source_register answered nothing usable")
	}
	r.res.Commits++
	if !reg.Duplicate {
		r.sources++
	} else if reg.IngestStatus == "ingested" {
		r.reset(reg.ID, reason)
	}
	return reg.ID, false, nil
}

// modelFailed records a failed model call on the feed: model_failed, with the
// error clipped to one line, and a retry after pollRetryBackoff. The error is
// returned too, so the runner still counts it and a 401 or 403 (ErrModelAuth)
// still turns the profile off for the run; that one asks for no early retry,
// since another poll would meet the same rejection. A cancelled run writes
// nothing.
func (r *pollRun) modelFailed(ctx context.Context, e recipe.Entry, err error) error {
	if ctx.Err() != nil {
		return err
	}
	detail := "entry " + oneLineClip(e.Key, 80) + ": " + oneLineClip(err.Error(), 200)
	if ferr := r.failRetry(codeModelFailed, detail, !errors.Is(err, ErrModelAuth)); ferr != nil {
		return ferr
	}
	return err
}

// reset returns an ingested Source to pending so a changed document is ingested
// again; a stale hash re-reads once, then leaves it (the unit is created anyway).
func (r *pollRun) reset(id, reason string) {
	for try := 0; try < 2; try++ {
		s, err := readConcept(r.rt.Tools, id)
		if err != nil || str(s.Frontmatter, "ingest_status") != "ingested" {
			return
		}
		_, err = callOK(r.rt.Tools, "concept_patch", map[string]any{"id": id, "if_match": s.ContentHash, "reason": reason,
			"frontmatter": map[string]any{"ingest_status": "pending"}, "unset": []string{"ingested_at"}})
		if !isStale(err) {
			if err == nil {
				r.res.Commits++
			}
			return
		}
	}
}

type prevUnit struct {
	fm   map[string]any
	body string
}

// previous is the latest unit of the Source (by timestamp, ties and absent by
// ID): a changed document keeps its targets, extract, verify and executor, in
// whatever status that unit ended. It also returns the patches that skip the
// document's open units, which the unit id supersedes. An error means the units
// are unknown, never that there are none.
func (r *pollRun) previous(unitMap, source, group, id string) (*prevUnit, []map[string]any, error) {
	l, err := conceptList(r.rt.Tools, map[string]any{"scope": unitMap, "where": []string{"type=IngestUnit", "source=" + source},
		"fields": []string{"targets", "extract", "verify", "executor", "timestamp", "status", "observed_group", "content_hash"}})
	if err != nil || len(l.Results) == 0 {
		return nil, nil, err
	}
	best := 0
	var supersede []map[string]any
	for i, u := range l.Results {
		bt, _ := l.Results[best].Fields["timestamp"].(string)
		ut, _ := u.Fields["timestamp"].(string)
		if ut > bt || (ut == bt && u.ID > l.Results[best].ID) {
			best = i
		}
		fl := plainFields(u.Fields)
		if u.ID != id && str(fl, "status") == "open" && str(fl, "observed_group") == group && len(supersede) < systemMaxSupersede {
			supersede = append(supersede, map[string]any{"op": "patch", "id": u.ID, "if_match": u.ContentHash,
				"frontmatter": map[string]any{"status": "skipped", "superseded_by": id}})
		}
	}
	u := l.Results[best]
	targets := strList(u.Fields["targets"])
	ex, vf, exec := str(u.Fields, "extract"), str(u.Fields, "verify"), str(u.Fields, "executor")
	if len(targets) == 0 || ex == "" || vf == "" || exec == "" {
		return nil, supersede, nil
	}
	c, err := readConcept(r.rt.Tools, u.ID)
	if err != nil {
		return nil, nil, err
	}
	return &prevUnit{fm: map[string]any{"targets": targets, "extract": ex, "verify": vf, "executor": exec}, body: truncateBytes(reusedBrief(c.Body), poll.MaxBodyByte)}, supersede, nil
}

// lookupFailed ends the run on an entry whose earlier units could not be looked
// up, cursor untouched, so the next poll tries it again. A refusal of the server
// is written on the feed; any other error is returned.
func (r *pollRun) lookupFailed(e recipe.Entry, err error) error {
	var te *toolError
	if errors.As(err, &te) {
		return r.fail(codeProtocol, "entry "+oneLineClip(e.Key, 80)+": "+oneLineClip(te.text, 200))
	}
	return fmt.Errorf("earlier units of entry %s: %w", oneLineClip(e.Key, 80), err)
}

// reusedBrief is a unit's body without what belongs to that unit's runs: the
// Surveyor's notes, which would count against the new unit and tell its model the
// page is current, and the earlier "Revision ... changed" lines.
func reusedBrief(body string) string {
	lines := slices.DeleteFunc(strings.Split(body, "\n"), func(l string) bool {
		return strings.HasPrefix(l, "> Surveyor note (") ||
			(strings.HasPrefix(l, "Revision ") && strings.Contains(l, " of this document changed since the previous unit"))
	})
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// model is the poll's one model call for a new unit: no tools, the plan, the feed
// and the entry as delimited data, an answer validated by the code (bad is the
// problem text, sent back once). cut means the grant cannot cover another call:
// the run stops, cursor untouched.
func (r *pollRun) model(ctx context.Context, rec recipe.Recipe, e recipe.Entry, planBody string, maps []string, problem string) (ans poll.Answer, cut bool, bad string, err error) {
	feedData, _ := json.Marshal(map[string]string{"id": r.f.ID, "locator": oneLineClip(r.f.Locator, 300), "source_kind": r.f.SourceKind, "recipe": r.f.Recipe})
	entry, _ := json.Marshal(map[string]string{"key": oneLineClip(e.Key, 300), "title": oneLineClip(e.Title, 300), "revision": oneLineClip(e.Revision, 100), "change": e.Change, "locator": oneLineClip(e.Locator, 300)})
	tok := dataToken() // per-run delimiter token: data cannot close its own block
	user := fmt.Sprintf("Shape the IngestUnit for this entry. The plan's maps: %s.\n\n%s\n\n%s\n\n%s",
		strings.Join(maps, ", "), dataBlock("plan", tok, clip(planBody)), dataBlock("feed", tok, string(feedData)), dataBlock("entry", tok, string(entry)))
	if e.Content != "" {
		// The text the unit is about, inline or fetched: user message only, as
		// data like the rest, and cut, since the executor reads all of it.
		user += "\n\n" + dataBlock("content", tok, truncateBytes(e.Content, pollContentMax))
	}
	if problem != "" {
		user += "\n\nYour previous answer was refused: " + problem + "\nAnswer again with the corrected JSON object."
	}
	system := poll.Instructions + "\n\nKind of source:\n" + rec.Instructions()
	need := (len(system)+len(user))/4 + pollMaxOutput
	if r.rt.Grant-r.res.Tokens < need || r.rt.DailyLeft-r.res.Tokens < need {
		return poll.Answer{}, true, "", nil
	}
	resp, err := r.rt.Model.Complete(ctx, Request{System: system, Messages: []Message{{Role: RoleUser, Text: user}}, MaxOutputTokens: pollMaxOutput})
	r.res.Tokens += resp.Usage.Total()
	if err != nil {
		return poll.Answer{}, false, "", err
	}
	r.res.Answered = true // the runner clears the profile's backoff on it
	ans, perr := poll.ParseAnswer(resp.Text, maps)
	if perr != nil {
		return poll.Answer{}, false, perr.Error(), nil
	}
	return ans, false, "", nil
}

// finishStage completes a unit written as draft; a failure ends the run like a
// refused unit (the staged unit is resumed by the next poll).
func (r *pollRun) finishStage(id, content, reason string, e recipe.Entry) error {
	if content == "" {
		return nil
	}
	if _, err := r.stage(id, content, reason); err != nil {
		return r.fail(codeUnitRefused, "entry "+oneLineClip(e.Key, 80)+": "+oneLineClip(err.Error(), 200))
	}
	return nil
}

// stage makes a draft unit complete (WP7): expand it, write the asset, then
// open it. Every step is idempotent, so a crash after any of them is resumed by
// redoing all: already_expanded and an existing asset are success. The asset
// already staged is kept even when it differs from content: the revision is the
// identity of the entry, and failing here would stall the feed on every poll.
// opened reports that this call patched the unit to open; r.res.Commits counts
// only the writes that happened.
func (r *pollRun) stage(id, content, reason string) (opened bool, err error) {
	tools := r.rt.Tools
	if _, err := callOK(tools, "concept_expand", map[string]any{"id": id}); err != nil {
		if !strings.Contains(err.Error(), "already_expanded") {
			return false, err
		}
	} else {
		r.res.Commits++
	}
	if _, err := callOK(tools, "asset_write", map[string]any{"concept_id": id, "path": poll.ContentAsset, "content": content, "encoding": "text"}); err != nil {
		if !strings.Contains(err.Error(), "already_exists") {
			return false, err
		}
	} else {
		r.res.Commits++
	}
	u, err := readConcept(tools, id)
	if err != nil {
		return false, err
	}
	if str(u.Frontmatter, "status") != "draft" {
		return false, nil
	}
	if _, err = callOK(tools, "concept_patch", map[string]any{"id": id, "if_match": u.ContentHash, "reason": reason,
		"frontmatter": map[string]any{"status": "open"}}); err != nil {
		return false, err
	}
	r.res.Commits++
	return true, nil
}
