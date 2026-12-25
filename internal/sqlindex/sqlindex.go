// Package sqlindex implements a persistent SQLite-backed keyword index.
//
// The schema:
//
//	concepts(id TEXT PRIMARY KEY, content_hash TEXT NOT NULL, body TEXT NOT NULL)
//	concepts_fts(id UNINDEXED, title, meta, body) — FTS5, trigram tokenizer
//	with diacritics removed, ranked by bm25 weights 5 / 2 / 1 (D246)
//	sections_fts(id UNINDEXED, heading UNINDEXED, title, body) — FTS5, same
//	tokenizer: one row per "##" section of a concept's body, bm25 weights 3 / 1
//	(D1207). It never ranks pages: it only answers which section of an already
//	ranked page matched best (BestSection).
//	fts_rows(id, kind, fts_rowid) — which rowids of the two FTS tables belong
//	to a concept, so an update or delete removes them by rowid: FTS5 cannot
//	index an UNINDEXED column and `WHERE id = ?` scans the table (#1507).
//
// The schema version lives in PRAGMA user_version (schemaVersion). Opening an
// older database recreates concepts_fts and sections_fts and empties concepts: the index is
// disposable, and the next reconciliation reindexes every concept.
//
// A database created before D135 may still carry an embeddings table: it is
// never read nor written, and opening such a file is not an error.
package sqlindex

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/BeppeTemp/cartographer/internal/okf"
	"github.com/BeppeTemp/cartographer/internal/search"

	_ "modernc.org/sqlite" // register "sqlite" driver (pure-Go, no CGo)
)

// Hit is a single search result.
type Hit struct {
	ID      string
	Score   float64
	Snippet string // excerpt around the match, from FTS5's native snippet()
	// Partial marks an OR-pass hit that matched only some terms (D343); it is
	// always listed after every full match.
	Partial bool
}

// Index is a persistent SQLite-backed search and embedding index.
type Index struct {
	db   *sql.DB
	path string
	ctx  context.Context // nil: queries run to completion; see WithContext
	lang string          // set on a WithLanguage view only
}

// WithContext returns a view of ix whose queries stop when ctx ends: a search
// of a client that disconnected must not keep a core busy (#2189). The view
// shares the database; closing it is closing ix.
func (ix *Index) WithContext(ctx context.Context) *Index {
	return &Index{db: ix.db, path: ix.path, ctx: ctx, lang: ix.lang}
}

// WithLanguage returns a view of ix whose OR pass also drops the stopwords of
// lang (search.OrTerms). It shares the database, like WithContext.
func (ix *Index) WithLanguage(lang string) *Index {
	return &Index{db: ix.db, path: ix.path, ctx: ix.ctx, lang: lang}
}

func (ix *Index) context() context.Context {
	if ix.ctx == nil {
		return context.Background()
	}
	return ix.ctx
}

// Open opens a SQLite index at dbPath. It creates the schema if it does not
// exist and enables WAL mode. If FTS5 support is missing, Open returns an
// error — the caller should fall back to the in-memory path.
func Open(dbPath string) (*Index, error) {
	// Ensure the parent directory exists: the SQLite driver cannot create the
	// database (or its WAL sidecar) inside a missing directory. The KB's
	// .cartographer/ dir is created lazily elsewhere, so do not rely on it here.
	if err := checkPaths(dbPath); err != nil {
		return nil, err
	}
	if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("sqlindex: mkdir %s: %w", dir, err)
		}
		if err := checkPaths(dbPath); err != nil {
			return nil, err
		}
	}

	db, err := sql.Open("sqlite", dsn(dbPath))
	if err != nil {
		return nil, fmt.Errorf("sqlindex: open %s: %w", dbPath, err)
	}

	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		db.Close()
		return nil, fmt.Errorf("sqlindex: wal: %w", err)
	}

	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := createSchema(db); err != nil {
		db.Close()
		return nil, err
	}

	return &Index{db: db, path: dbPath}, nil
}

// checkPaths refuses to open dbPath when its directory is a link or not a
// directory, or when the database or a sidecar SQLite derives from its name
// (-wal, -shm, -journal) exists as anything but a regular file: the index lives
// inside a KB that comes from a remote, git stores symlinks, and SQLite opens
// and creates those files by following them. A missing entry passes.
func checkPaths(dbPath string) error {
	dir := filepath.Dir(dbPath)
	if fi, err := os.Lstat(dir); err == nil && (fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir()) {
		return fmt.Errorf("sqlindex: %s is not a real directory, refusing to use it", dir)
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		p := dbPath + suffix
		if fi, err := os.Lstat(p); err == nil && !fi.Mode().IsRegular() {
			return fmt.Errorf("sqlindex: %s is not a regular file, refusing to use it", p)
		}
	}
	return nil
}

// dsn is the SQLite URI of dbPath with the per-connection pragmas every
// connection of the pool needs: a cache (per pooled connection: the pool is small, one writer and a few readers) large enough for a cold rebuild
// (the default 2 MB re-reads pages while FTS5 merges segments) and a wait for
// the write lock, since a Batch holds it for up to batchSize concepts. The
// path is escaped for the URI form: "%", "?" and "#" would end or alter it.
func dsn(dbPath string) string {
	p := filepath.ToSlash(dbPath)
	if filepath.VolumeName(dbPath) != "" { // Windows drive: file:///C:/...
		p = "/" + p
	}
	p = strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(p)
	return "file:" + p + "?_pragma=cache_size(-65536)&_pragma=busy_timeout(10000)"
}

// schemaVersion is the concepts_fts layout this package writes. Version 2
// (D246) split the single body column into title/meta/body and folded
// diacritics; version 3 (D277) added the assets column; version 4 (D1207)
// added sections_fts; version 5 added fts_rows, the id -> FTS rowid map that
// lets an update or delete address its rows by rowid instead of scanning the
// UNINDEXED id column; version 1 is every database created before it
// (user_version 0).
const schemaVersion = 5

// migrate brings an older database to schemaVersion by dropping what cannot
// be converted in place. concepts is emptied with concepts_fts so the hashes
// no longer claim rows that are gone: the next reconciliation sees every
// concept as new and reindexes it.
func migrate(db *sql.DB) error {
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("sqlindex: read user_version: %w", err)
	}
	if version >= schemaVersion {
		return nil
	}
	// Trap: every FTS table must be dropped here AND created in createSchema,
	// or a database migrated from an older version keeps a stale layout (or
	// none) and concepts, emptied below, no longer matches it.
	for _, table := range []string{"concepts_fts", "sections_fts", "fts_rows"} {
		if _, err := db.Exec(`DROP TABLE IF EXISTS ` + table); err != nil {
			return fmt.Errorf("sqlindex: drop v%d %s: %w", version, table, err)
		}
	}
	var hasConcepts int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='concepts'`).Scan(&hasConcepts); err != nil {
		return fmt.Errorf("sqlindex: inspect schema: %w", err)
	}
	if hasConcepts > 0 {
		if _, err := db.Exec(`DELETE FROM concepts`); err != nil {
			return fmt.Errorf("sqlindex: clear v%d concepts: %w", version, err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion)); err != nil {
		return fmt.Errorf("sqlindex: set user_version: %w", err)
	}
	return nil
}

func createSchema(db *sql.DB) error {
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS concepts (
			id TEXT PRIMARY KEY,
			content_hash TEXT NOT NULL,
			body TEXT NOT NULL
		)
	`)
	if err != nil {
		return fmt.Errorf("sqlindex: create concepts: %w", err)
	}

	_, err = db.Exec(`
		CREATE VIRTUAL TABLE IF NOT EXISTS concepts_fts USING fts5(
			id UNINDEXED,
			title,
			meta,
			body,
			assets,
			tokenize='trigram remove_diacritics 1'
		)
	`)
	if err != nil {
		return fmt.Errorf("sqlindex: fts5 not available (fallback to in-memory): %w", err)
	}

	// Trap: a new FTS table is also dropped in migrate and cleared in Upsert
	// and Delete (through fts_rows).
	_, err = db.Exec(`
		CREATE VIRTUAL TABLE IF NOT EXISTS sections_fts USING fts5(
			id UNINDEXED,
			heading UNINDEXED,
			title,
			body,
			tokenize='trigram remove_diacritics 1'
		)
	`)
	if err != nil {
		return fmt.Errorf("sqlindex: create sections_fts: %w", err)
	}

	// fts_rows maps a concept id to the rowids of its rows in concepts_fts
	// (kind ftsKindConcept) and sections_fts (ftsKindSection). Trap: FTS5
	// has no index on an UNINDEXED column, so `DELETE ... WHERE id = ?`
	// scans the whole table; deleting by rowid does not. Every insert into
	// an FTS table records its rowid here, every delete goes through
	// deleteFTSRows.
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS fts_rows (
			id TEXT NOT NULL,
			kind INTEGER NOT NULL,
			fts_rowid INTEGER NOT NULL
		)
	`)
	if err != nil {
		return fmt.Errorf("sqlindex: create fts_rows: %w", err)
	}
	if _, err = db.Exec(`CREATE INDEX IF NOT EXISTS fts_rows_id ON fts_rows(id)`); err != nil {
		return fmt.Errorf("sqlindex: index fts_rows: %w", err)
	}

	return nil
}

const (
	ftsKindConcept = 0
	ftsKindSection = 1
)

// deleteFTSRows removes every concepts_fts and sections_fts row of id by
// rowid, then forgets the rowids.
func deleteFTSRows(tx *sql.Tx, id string) error {
	rows, err := tx.Query(`SELECT kind, fts_rowid FROM fts_rows WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("sqlindex: lookup fts rows: %w", err)
	}
	type ref struct{ kind, rowid int64 }
	var refs []ref
	for rows.Next() {
		var r ref
		if err := rows.Scan(&r.kind, &r.rowid); err != nil {
			rows.Close()
			return fmt.Errorf("sqlindex: scan fts row: %w", err)
		}
		refs = append(refs, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("sqlindex: fts rows iteration: %w", err)
	}
	rows.Close()
	if len(refs) == 0 {
		return nil
	}
	for _, r := range refs {
		if _, err := tx.Exec(ftsDeleteByRowid(r.kind), r.rowid); err != nil {
			return fmt.Errorf("sqlindex: delete fts: %w", err)
		}
	}
	if _, err := tx.Exec(`DELETE FROM fts_rows WHERE id = ?`, id); err != nil {
		return fmt.Errorf("sqlindex: forget fts rows: %w", err)
	}
	return nil
}

func ftsDeleteByRowid(kind int64) string {
	if kind == ftsKindSection {
		return `DELETE FROM sections_fts WHERE rowid = ?`
	}
	return `DELETE FROM concepts_fts WHERE rowid = ?`
}

// recordFTSRow records the rowid of the FTS insert whose result is res.
func recordFTSRow(tx *sql.Tx, id string, kind int, res sql.Result) error {
	rowid, err := res.LastInsertId()
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO fts_rows(id, kind, fts_rowid) VALUES(?, ?, ?)`, id, kind, rowid)
	return err
}

// Close closes the underlying database connection.
func (ix *Index) Close() error {
	return ix.db.Close()
}

// Upsert inserts or updates a concept's content in both the concepts table and
// the FTS5 index. body is the raw file content; it is split into the title,
// meta and body columns here, the same way the in-memory index weights it.
// assetsText is the searchable text of the concept's assets (D277), empty for
// a concept that has none; contentHash should cover it (see the reconciler).
// Many concepts in a row go through a Batch, which is several times faster.
func (ix *Index) Upsert(id, contentHash, body, assetsText string) error {
	return ix.applyOne(op{id: id, contentHash: contentHash, body: body, assetsTxt: assetsText})
}

// Delete removes a concept's content from both the concepts table and the
// FTS5 index (used by concept_delete).
func (ix *Index) Delete(id string) error {
	return ix.applyOne(op{del: true, id: id})
}

// batchSize is how many concepts a Batch writes per transaction. FTS5 builds
// its segment when a transaction commits, so one transaction per concept
// rebuilt and merged segments hundreds of times on a cold start (#1329); a
// bounded group keeps the write lock and the in-memory hash short.
const batchSize = 100

// op is one write of a Batch, kept until its group commits so a failed group
// can be replayed one by one.
type op struct {
	del                              bool
	id, contentHash, body, assetsTxt string
}

func (ix *Index) applyOne(o op) error {
	tx, err := ix.db.Begin()
	if err != nil {
		return fmt.Errorf("sqlindex: begin: %w", err)
	}
	if o.del {
		err = deleteTx(tx, o.id)
	} else {
		err = upsertTx(tx, o.id, o.contentHash, o.body, o.assetsTxt)
	}
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlindex: commit: %w", err)
	}
	return nil
}

// Batch groups the writes of a reconciliation into transactions of batchSize
// concepts. It is not safe for concurrent use, and while one is open another
// writer waits (busy_timeout): callers are already serialised by the
// reconciler. Always end it with Commit or Rollback. A group that fails is
// replayed concept by concept outside the batch, so only the concept that
// fails is lost, never the ones written before it in the same group.
type Batch struct {
	ix      *Index
	tx      *sql.Tx
	pending []op // writes of the open transaction
	written int  // upserts that reached the database
}

// Batch starts a Batch; the first transaction opens on the first write.
func (ix *Index) Batch() *Batch { return &Batch{ix: ix} }

// Written is the number of upserts that were committed, replays included.
func (b *Batch) Written() int { return b.written }

func (b *Batch) add(o op) error {
	if len(b.pending) >= batchSize {
		if err := b.Commit(); err != nil {
			return err
		}
	}
	if b.tx == nil {
		tx, err := b.ix.db.Begin()
		if err != nil {
			return fmt.Errorf("sqlindex: begin: %w", err)
		}
		b.tx = tx
	}
	var err error
	if o.del {
		err = deleteTx(b.tx, o.id)
	} else {
		err = upsertTx(b.tx, o.id, o.contentHash, o.body, o.assetsTxt)
	}
	if err != nil {
		// The group is unusable: keep the writes before this one by
		// replaying them alone, and report only this one as failed.
		prior := b.pending
		b.Rollback()
		b.replay(prior)
		return err
	}
	b.pending = append(b.pending, o)
	return nil
}

// replay applies ops one transaction each and returns how many were lost (an
// upsert or a delete that fails again is logged and counted).
func (b *Batch) replay(ops []op) (lost int) {
	for _, o := range ops {
		if err := b.ix.applyOne(o); err != nil {
			fmt.Fprintf(os.Stderr, "cartographer: search index: SQLite write %s: %v\n", o.id, err)
			lost++
		} else if !o.del {
			b.written++
		}
	}
	return lost
}

// Commit commits the open transaction, if any. The Batch stays usable. When
// the commit fails its group is replayed concept by concept and the error is
// returned only if that lost something.
func (b *Batch) Commit() error {
	if b.tx == nil {
		return nil
	}
	tx, ops := b.tx, b.pending
	b.tx, b.pending = nil, nil
	if err := tx.Commit(); err != nil {
		if lost := b.replay(ops); lost > 0 {
			return fmt.Errorf("sqlindex: commit: %d of %d writes lost: %w", lost, len(ops), err)
		}
		return nil
	}
	for _, o := range ops {
		if !o.del {
			b.written++
		}
	}
	return nil
}

// Rollback discards the open transaction, if any (the concepts of earlier
// commits stay).
func (b *Batch) Rollback() {
	if b.tx != nil {
		_ = b.tx.Rollback()
		b.tx, b.pending = nil, nil
	}
}

// Upsert is Index.Upsert inside the batch's transaction.
func (b *Batch) Upsert(id, contentHash, body, assetsText string) error {
	return b.add(op{id: id, contentHash: contentHash, body: body, assetsTxt: assetsText})
}

// Delete is Index.Delete inside the batch's transaction.
func (b *Batch) Delete(id string) error {
	return b.add(op{del: true, id: id})
}

func upsertTx(tx *sql.Tx, id, contentHash, body, assetsText string) error {
	// Trap: an FTS5 DELETE opens a statement savepoint, and FTS5 flushes its
	// in-memory hash at every savepoint, so a DELETE that matches nothing
	// still cost a segment per concept on a cold rebuild (#1329). Only a
	// concept already indexed has rows to delete.
	var known int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM concepts WHERE id = ?`, id).Scan(&known); err != nil {
		return fmt.Errorf("sqlindex: lookup concept: %w", err)
	}
	if _, err := tx.Exec(
		`INSERT INTO concepts(id, content_hash, body) VALUES(?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET content_hash=excluded.content_hash, body=excluded.body`,
		id, contentHash, body,
	); err != nil {
		return fmt.Errorf("sqlindex: upsert concepts: %w", err)
	}

	if known > 0 {
		if err := deleteFTSRows(tx, id); err != nil {
			return err
		}
	}
	f := search.SplitFields(body)
	res, err := tx.Exec(`INSERT INTO concepts_fts(id, title, meta, body, assets) VALUES(?, ?, ?, ?, ?)`, id, f.Title, f.Meta, f.Body, assetsText)
	if err == nil {
		err = recordFTSRow(tx, id, ftsKindConcept, res)
	}
	if err != nil {
		return fmt.Errorf("sqlindex: insert fts: %w", err)
	}
	secs := okf.Level2Sections(f.Body)
	if len(secs) == 0 {
		return nil
	}
	stmt, err := tx.Prepare(`INSERT INTO sections_fts(id, heading, title, body) VALUES(?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("sqlindex: prepare section: %w", err)
	}
	defer stmt.Close()
	for _, sec := range secs {
		res, err := stmt.Exec(id, sec.Heading, sec.Title, sec.Text)
		if err == nil {
			err = recordFTSRow(tx, id, ftsKindSection, res)
		}
		if err != nil {
			return fmt.Errorf("sqlindex: insert section: %w", err)
		}
	}
	return nil
}

func deleteTx(tx *sql.Tx, id string) error {
	if err := deleteFTSRows(tx, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM concepts WHERE id = ?`, id); err != nil {
		return fmt.Errorf("sqlindex: delete concepts: %w", err)
	}
	return nil
}

// AllHashes returns the persisted content hash for every indexed concept.
// Callers use it to reconcile the derived index with the KB files on disk.
func (ix *Index) AllHashes() (map[string]string, error) {
	rows, err := ix.db.QueryContext(ix.context(), `SELECT id, content_hash FROM concepts`)
	if err != nil {
		return nil, fmt.Errorf("sqlindex: all hashes: %w", err)
	}
	defer rows.Close()

	hashes := make(map[string]string)
	for rows.Next() {
		var id, hash string
		if err := rows.Scan(&id, &hash); err != nil {
			return nil, fmt.Errorf("sqlindex: scan hash: %w", err)
		}
		hashes[id] = hash
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlindex: iterate hashes: %w", err)
	}
	return hashes, nil
}

// IDsContaining returns the ids of the indexed concepts whose stored content
// holds at least one of subs as a plain, case-sensitive substring: the
// candidates of a mentions scan, found inside SQLite instead of by reading
// every file. The set is exact for the content the index was last reconciled
// with, so callers reconcile first.
func (ix *Index) IDsContaining(subs []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, sub := range subs {
		if sub == "" {
			continue
		}
		rows, err := ix.db.QueryContext(ix.context(), `SELECT id FROM concepts WHERE instr(body, ?) > 0`, sub)
		if err != nil {
			return nil, fmt.Errorf("sqlindex: ids containing: %w", err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, fmt.Errorf("sqlindex: ids containing: %w", err)
			}
			out[id] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, fmt.Errorf("sqlindex: ids containing: %w", err)
		}
	}
	return out, nil
}

// sanitizeFTSQuery wraps the query string for safe FTS5 trigram MATCH.
// The trigram tokenizer with a quoted string performs a substring search.
// Any double quotes in the input are stripped to avoid syntax errors.
func sanitizeFTSQuery(q string) string {
	clean := strings.ReplaceAll(q, "\"", "")
	tokens := ftsTokens(clean)
	if len(tokens) == 0 {
		return `"` + clean + `"`
	}
	return `"` + strings.Join(tokens, `" AND "`) + `"`
}

// likePrefixPattern builds the LIKE pattern matching exactly the IDs that
// start with scope. SQL LIKE treats "%" and "_" as wildcards, and concept IDs
// are file paths, where "_" is ordinary and common ("maps/cert_rotation"): an
// unescaped scope of "maps_a/" also matches "mapsXa/", so the SQL backend
// disagreed with the in-memory index, which uses strings.HasPrefix. The
// mismatch does not leak data — the search tool re-filters by prefix — but the
// stray rows are counted against the caller's LIMIT before that filter runs,
// silently shortening the result page. The pattern is paired with an explicit
// ESCAPE clause at every call site.
func likePrefixPattern(scope string) string {
	r := strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`)
	return r.Replace(scope) + "%"
}

// ftsTokens returns query terms accepted by FTS5's trigram tokenizer. A term
// loses the runes that are no letter, digit or combining mark at its edges
// ("certs?" → "certs"), as the in-memory tokenizer drops them. Only the edges:
// inner punctuation stays ("foo-bar" is one term here, two in-memory).
func ftsTokens(q string) []string {
	var tokens []string
	for _, token := range strings.Fields(q) {
		token = strings.TrimFunc(token, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
		})
		if utf8.RuneCountInString(token) >= 3 {
			tokens = append(tokens, token)
		}
	}
	return tokens
}

// ftsSnippetTokens bounds the width of the excerpt returned by FTS5's
// snippet() (3rd arg): with the trigram tokenizer each "token" advances by
// roughly one character, so this approximates the ~200 char budget shared
// with the in-memory snippet extraction (D70).
const ftsSnippetTokens = 200

// ftsSearchBatch is deliberately bounded: SearchFTSFiltered reads additional
// ranked pages only when hidden candidates leave the requested result page
// short.
const ftsSearchBatch = 64

// SearchFTS performs a keyword search via FTS5 trigram tokenizer.
// If scope is non-empty, only concepts whose id starts with scope are returned.
// Results are sorted by BM25 relevance (higher score = better match). Each hit
// carries a Snippet excerpt produced by FTS5's native snippet() function.
func (ix *Index) SearchFTS(query, scope string, limit int) ([]Hit, error) {
	return ix.SearchFTSFiltered(query, scope, limit, nil)
}

// SearchFTSFiltered scans ranked FTS rows in bounded pages until it collects
// limit allowed hits or reaches EOF. The predicate is applied before a hit is
// returned, preventing IDs, snippets, and result counts of hidden concepts
// from escaping into caller-visible pagination.
func (ix *Index) SearchFTSFiltered(query, scope string, limit int, allow func(id string) bool) ([]Hit, error) {
	return ix.searchFTS(query, scope, limit, allow, true)
}

// SearchFTSIDs is SearchFTSFiltered for a caller that needs only which
// concepts match and in what order: the hits carry no Snippet. snippet() is
// quadratic in the number of matches inside one body under the trigram
// tokenizer, so a 76 KB body took 8 s to excerpt (#1276); the write-time
// repeated_fact lookup (D351) never reads an excerpt and must not pay it.
func (ix *Index) SearchFTSIDs(query, scope string, limit int, allow func(id string) bool) ([]Hit, error) {
	return ix.searchFTS(query, scope, limit, allow, false)
}

// SearchFTSReadable returns the concepts allow accepts that the query matches,
// in id order, at most limit of them, without ranking them: the caller scores
// them itself. A ranked page re-sorts every match at each OFFSET, so reading
// all of them that way costs the square of their number; here each pass is one
// query, with no ORDER BY on the rank and no OFFSET. The OR pass runs when
// fewer than search.OrFallbackFloor readable full matches exist, as in
// SearchFTSIDs, and marks its hits Partial. Past limit the hits kept are the
// first readable ones by id, a choice made on readable concepts alone.
func (ix *Index) SearchFTSReadable(query, scope string, limit int, allow func(id string) bool) ([]Hit, error) {
	q := strings.TrimSpace(query)
	if q == "" || limit <= 0 {
		return nil, nil
	}
	terms := ftsTokens(strings.ReplaceAll(q, "\"", ""))
	hits, err := ix.readableIDs(sanitizeFTSQuery(q), scope, limit, allow, nil)
	if err != nil {
		return nil, err
	}
	if len(hits) < search.OrFallbackFloor && len(terms) >= 2 {
		seen := make(map[string]bool, len(hits))
		for _, h := range hits {
			seen[h.ID] = true
		}
		more, err := ix.readableIDs(`"`+strings.Join(search.OrTerms(terms, ix.lang), `" OR "`)+`"`, scope, limit-len(hits), allow, seen)
		if err != nil {
			return nil, err
		}
		for _, h := range more {
			h.Partial = true
			hits = append(hits, h)
		}
	}
	return hits, nil
}

// readableIDs reads the ids matching one MATCH expression in a single query,
// closes the cursor, then keeps the first limit that allow accepts and skip
// does not hold (allow never runs while the cursor is open).
func (ix *Index) readableIDs(match, scope string, limit int, allow func(id string) bool, skip map[string]bool) ([]Hit, error) {
	if limit <= 0 {
		return nil, nil
	}
	var rows *sql.Rows
	var err error
	if scope != "" {
		rows, err = ix.db.QueryContext(ix.context(),
			`SELECT id FROM concepts_fts WHERE concepts_fts MATCH ? AND id LIKE ? ESCAPE '\' ORDER BY id`,
			match, likePrefixPattern(scope))
	} else {
		rows, err = ix.db.QueryContext(ix.context(),
			`SELECT c.id FROM concepts_fts JOIN concepts c ON c.id = concepts_fts.id
			 WHERE concepts_fts MATCH ? ORDER BY c.id`, match)
	}
	if err != nil {
		return nil, fmt.Errorf("sqlindex: search fts: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("sqlindex: scan hit: %w", err)
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, fmt.Errorf("sqlindex: rows iteration: %w", err)
	}
	var hits []Hit
	for _, id := range ids {
		if skip[id] || (allow != nil && !allow(id)) {
			continue
		}
		hits = append(hits, Hit{ID: id})
		if len(hits) == limit {
			break
		}
	}
	return hits, nil
}

func (ix *Index) searchFTS(query, scope string, limit int, allow func(id string) bool, snippets bool) ([]Hit, error) {
	if limit <= 0 {
		limit = 20
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}

	// The AND pass is asked for at least the floor so that a small limit
	// cannot make full matches beyond the page look like OR-only ones.
	terms := ftsTokens(strings.ReplaceAll(q, "\"", ""))
	hits, _, err := ix.searchFTSFiltered(sanitizeFTSQuery(q), terms, scope, max(limit, search.OrFallbackFloor), allow, snippets)
	if err != nil {
		return nil, err
	}

	if len(hits) < search.OrFallbackFloor && len(terms) >= 2 {
		tokens := search.OrTerms(terms, ix.lang)
		seen := make(map[string]bool, len(hits))
		for _, h := range hits {
			seen[h.ID] = true
		}
		// The OR query also returns the full matches: ask for enough extra
		// rows that `limit` OR-only hits survive the de-duplication.
		fallback, _, err := ix.searchFTSFiltered(`"`+strings.Join(tokens, `" OR "`)+`"`, tokens, scope, limit+len(hits), allow, snippets)
		if err != nil {
			return nil, err
		}
		for _, h := range fallback {
			if !seen[h.ID] {
				h.Partial = true
				hits = append(hits, h)
			}
		}
	}
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

func (ix *Index) searchFTSFiltered(query string, terms []string, scope string, limit int, allow func(id string) bool, snippets bool) ([]Hit, bool, error) {
	hits, found, err := ix.pageFTS(query, scope, limit, allow)
	if err != nil || !snippets || len(hits) == 0 {
		return hits, found, err
	}
	return hits, found, ix.fillSnippets(query, terms, hits)
}

// pageFTS pages ranked (id, score) rows until it has limit allowed hits.
// Trap: snippet() must not be in these queries. It is evaluated for every row
// a page returns, hidden ones included, and an OFFSET page re-evaluates the
// rows it skips: the cost grew with the square of the hidden hits. The
// excerpts are computed afterwards, for the final hits only (fillSnippets).
func (ix *Index) pageFTS(query, scope string, limit int, allow func(id string) bool) ([]Hit, bool, error) {
	var hits []Hit
	found := false
	for offset := 0; ; offset += ftsSearchBatch {
		batch, err := ix.searchFTSPage(query, scope, ftsSearchBatch, offset)
		if err != nil {
			return nil, false, err
		}
		if len(batch) == 0 {
			return hits, found, nil
		}
		found = true
		for _, hit := range batch {
			if allow != nil && !allow(hit.ID) {
				continue
			}
			hits = append(hits, hit)
			if len(hits) == limit {
				return hits, found, nil
			}
		}
		if len(batch) < ftsSearchBatch {
			return hits, found, nil
		}
	}
}

// ftsRankedPages counts the ranked OFFSET pages read; a test reads it to prove
// SearchFTSReadable pages through none.
var ftsRankedPages atomic.Int64

// snippetRowsEvaluated counts the rows for which fillSnippets asked FTS5 for
// an excerpt; a test reads it to prove the cost follows the final hits, not
// the matches.
var snippetRowsEvaluated atomic.Int64

// ftsSnippetChunk bounds the ids of one snippet query.
const ftsSnippetChunk = 200

// fillSnippets sets Snippet on every hit with one query per chunk of ids,
// against the same MATCH expression that ranked them. The excerpt is cut in Go
// from the first search.ExcerptScanBytes of the body, not by FTS5's snippet():
// that one is quadratic in the matches of a body and never returned for a
// megabyte of one repeated character (#2189). A hit whose body has no match
// in that prefix but whose assets have one takes the assets excerpt.
func (ix *Index) fillSnippets(query string, terms []string, hits []Hit) error {
	at := make(map[string]int, len(hits))
	for i, h := range hits {
		at[h.ID] = i
	}
	for start := 0; start < len(hits); start += ftsSnippetChunk {
		chunk := hits[start:min(start+ftsSnippetChunk, len(hits))]
		args := []any{search.ExcerptScanBytes, search.ExcerptScanBytes, query}
		for _, h := range chunk {
			args = append(args, h.ID)
		}
		rows, err := ix.db.QueryContext(ix.context(),
			`SELECT id, substr(body, 1, ?), substr(assets, 1, ?)
			 FROM concepts_fts
			 WHERE concepts_fts MATCH ? AND id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")+`)`,
			args...,
		)
		if err != nil {
			return fmt.Errorf("sqlindex: snippets: %w", err)
		}
		for rows.Next() {
			var id, body, assets string
			if err := rows.Scan(&id, &body, &assets); err != nil {
				rows.Close()
				return fmt.Errorf("sqlindex: scan snippet: %w", err)
			}
			snippetRowsEvaluated.Add(1)
			hits[at[id]].Snippet = excerptOf(body, assets, terms)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return fmt.Errorf("sqlindex: snippets iteration: %w", err)
		}
	}
	return nil
}

// ftsRank is the ranking of every search query. bm25's weights are positional
// over ALL columns, the unindexed id included: the leading 0 is id's, then
// title 5, meta 2, body 1, assets 1 (D277). Dropping the 0 silently shifts
// every weight one column to the left.
const ftsRank = `-1.0 * bm25(concepts_fts, 0.0, 5.0, 2.0, 1.0, 1.0)`

// excerptOf is the excerpt of a concept: the body's around the first match
// (the start of the body when only the title or meta match, and "" for an empty
// body, for which the caller uses its own excerpt), or the assets' when only
// they hold a match.
func excerptOf(body, assets string, terms []string) string {
	snip, found := search.Excerpt(body, terms, ftsSnippetTokens)
	if !found && assets != "" {
		if a, ok := search.Excerpt(assets, terms, ftsSnippetTokens); ok {
			return a
		}
	}
	return snip
}

func (ix *Index) searchFTSPage(query, scope string, limit, offset int) ([]Hit, error) {
	ftsRankedPages.Add(1)
	var rows *sql.Rows
	var err error
	if scope != "" {
		rows, err = ix.db.QueryContext(ix.context(),
			`SELECT c.id, `+ftsRank+` AS score
			 FROM concepts_fts
			 JOIN concepts c ON c.id = concepts_fts.id
			 WHERE concepts_fts MATCH ? AND c.id LIKE ? ESCAPE '\'
			 ORDER BY score DESC, c.id
			 LIMIT ? OFFSET ?`,
			query, likePrefixPattern(scope), limit, offset,
		)
	} else {
		rows, err = ix.db.QueryContext(ix.context(),
			`SELECT c.id, `+ftsRank+` AS score
			 FROM concepts_fts
			 JOIN concepts c ON c.id = concepts_fts.id
			 WHERE concepts_fts MATCH ?
			 ORDER BY score DESC, c.id
			 LIMIT ? OFFSET ?`,
			query, limit, offset,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("sqlindex: search fts: %w", err)
	}
	defer rows.Close()

	var hits []Hit
	for rows.Next() {
		var h Hit
		if err := rows.Scan(&h.ID, &h.Score); err != nil {
			return nil, fmt.Errorf("sqlindex: scan hit: %w", err)
		}
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlindex: rows iteration: %w", err)
	}
	return hits, nil
}

// Count returns the number of indexed concepts.
func (ix *Index) Count() (int, error) {
	var n int
	err := ix.db.QueryRowContext(ix.context(), `SELECT COUNT(*) FROM concepts`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("sqlindex: count: %w", err)
	}
	return n, nil
}

// sectionRank is the ranking of BestSection: bm25's weights are positional
// over all columns of sections_fts, the two unindexed ones (id, heading)
// included, then the heading text 3 and the section body 1 (D1207).
const sectionRank = `-1.0 * bm25(sections_fts, 0.0, 0.0, 3.0, 1.0)`

func (ix *Index) BestSection(id, query string) (heading, snippet string, ok bool, err error) {
	tokens := ftsTokens(strings.ReplaceAll(query, "\"", ""))
	if len(tokens) == 0 {
		return "", "", false, nil
	}
	match := `"` + strings.Join(tokens, `" OR "`) + `"`
	var text string
	err = ix.db.QueryRowContext(ix.context(),
		`SELECT heading, substr(body, 1, ?)
		 FROM sections_fts
		 WHERE sections_fts MATCH ? AND id = ?
		 ORDER BY `+sectionRank+` DESC, rowid
		 LIMIT 1`,
		search.ExcerptScanBytes, match, id,
	).Scan(&heading, &text)
	if err == sql.ErrNoRows {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("sqlindex: best section: %w", err)
	}
	snip, _ := search.Excerpt(text, tokens, ftsSnippetTokens)
	return heading, snip, true, nil
}
