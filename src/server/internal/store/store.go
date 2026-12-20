// Package store is Wonky's SQLite persistence layer.
//
// Phase 1 keeps a single flat table: identity is derived from the URL and
// everything descriptive lives in a JSON metadata document, so new fields need
// no migration.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver, so CGO_ENABLED=0 still works
)

// ErrNotFound is returned when no bookmark has the requested id.
var ErrNotFound = errors.New("bookmark not found")

// Bookmark mirrors one row of the bookmarks table, with its tags.
//
// Metadata holds what was fetched on the person's behalf (title, description,
// screenshot path). What they typed — notes and tags — is stored properly, so
// it can be queried and indexed.
type Bookmark struct {
	ID        string
	URL       string
	Notes     string
	Tags      []string
	Metadata  json.RawMessage
	CreatedAt time.Time

	// Snippet is an excerpt of whichever field a search matched, split into
	// runs of plain text that are either part of the match or not. It carries
	// no markup: how a match is shown is the caller's business. Set only by a
	// search, and never stored.
	Snippet []SnippetRun
}

// SnippetRun is one stretch of a search excerpt. Text is plain text exactly as
// it appeared on the page, with no escaping applied and no markup added.
type SnippetRun struct {
	Text  string
	Match bool
}

// ListOptions narrows and pages a listing. The zero value lists everything
// from the start.
//
// A struct rather than positional arguments because Tag and Query are both
// strings: adjacent, same-typed parameters are transposable in a way the
// compiler cannot catch.
type ListOptions struct {
	// Tag filters to bookmarks carrying it, already normalized.
	Tag string
	// Query is free text as a person typed it, not an FTS5 expression. Empty
	// means no search, which keeps the listing in newest-first order.
	Query string
	Limit int
	// Offset is the row to start at; combined with Query it pages results in
	// relevance order.
	Offset int
}

// Patch describes a change to an existing bookmark. A nil field is left alone.
type Patch struct {
	Metadata json.RawMessage
	Notes    *string
	// Tags replaces the whole set, but only when SetTags is true: an empty
	// slice with SetTags clears them.
	Tags    []string
	SetTags bool
}

// Store owns the database handle.
type Store struct {
	db *sql.DB
}

// Open connects to the SQLite database at path, creating it if needed, and
// applies the schema.
func Open(ctx context.Context, path string) (*Store, error) {
	dsn := path
	if !strings.HasPrefix(path, "file:") {
		dsn = "file:" + filepath.Clean(path)
	}
	// WAL keeps readers from blocking the writer; busy_timeout covers the rest.
	dsn += "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(on)"

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", path, err)
	}
	// SQLite takes one writer at a time; a small pool avoids lock churn.
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	db.SetConnMaxIdleTime(time.Hour)

	s := &Store{db: db}
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("connecting to %s: %w", path, err)
	}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close releases the database handle.
func (s *Store) Close() error { return s.db.Close() }

// Ping checks that the database is reachable.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// migrations are applied in order, tracked by SQLite's user_version. Never
// edit one that has shipped; add another.
var migrations = []string{
	// 1: the Phase 1 table. Fetched metadata lives in a JSON document so new
	// descriptive fields need no migration.
	`
CREATE TABLE IF NOT EXISTS bookmarks (
    id         TEXT PRIMARY KEY,           -- First 12 chars of SHA-256(url)
    url        TEXT NOT NULL UNIQUE,       -- Prevents duplicate entries
    metadata   TEXT NOT NULL DEFAULT '{}', -- JSON: title, description, screenshot_path
    created_at TEXT NOT NULL               -- ISO-8601 UTC timestamp
);
CREATE INDEX IF NOT EXISTS bookmarks_created_at ON bookmarks (created_at DESC);
`,

	// 2: notes become a column of their own, and tags get a join table.
	// Anything a person types is now first-class; the JSON keeps only what was
	// fetched on their behalf.
	`
ALTER TABLE bookmarks ADD COLUMN notes TEXT NOT NULL DEFAULT '';

UPDATE bookmarks
   SET notes = COALESCE(json_extract(metadata, '$.notes'), ''),
       metadata = json_remove(metadata, '$.notes')
 WHERE json_extract(metadata, '$.notes') IS NOT NULL;

CREATE TABLE IF NOT EXISTS bookmark_tags (
    bookmark_id TEXT NOT NULL REFERENCES bookmarks (id) ON DELETE CASCADE,
    tag         TEXT NOT NULL,
    PRIMARY KEY (bookmark_id, tag)
);
CREATE INDEX IF NOT EXISTS bookmark_tags_tag ON bookmark_tags (tag);
`,

	// 3: extracted article text gets a table of its own.
	//
	// It does not belong in the metadata JSON: that document is read back out
	// whole on every list query, and an article body is two orders of
	// magnitude larger than the fields beside it. Kept here, a listing never
	// pays for it and Phase 2 can index it without moving anything.
	`
CREATE TABLE IF NOT EXISTS bookmark_content (
    bookmark_id TEXT PRIMARY KEY REFERENCES bookmarks (id) ON DELETE CASCADE,
    text        TEXT NOT NULL,              -- Extracted article body, plain text
    fetched_at  TEXT NOT NULL               -- ISO-8601 UTC timestamp
);
`,

	// 4: the full-text index.
	//
	// A standalone FTS5 table rather than an external-content one: the text it
	// indexes is assembled from three tables, and `content=` can only follow
	// one. That duplicates the article bodies on disk, which buys the ability
	// to call snippet() — an external-content table cannot produce one without
	// the source row, and a contentless table cannot at all. Showing a person
	// why a result matched is worth the bytes.
	//
	// Kept in step from Go rather than by trigger: assembling a row means
	// reaching across bookmarks, bookmark_tags and bookmark_content, and six
	// triggers doing that are harder to follow than one reindex call on each
	// write path.
	`
CREATE VIRTUAL TABLE IF NOT EXISTS bookmark_search USING fts5 (
    bookmark_id UNINDEXED,
    url,
    title,
    description,
    author,
    notes,
    tags,
    content,
    tokenize = 'unicode61 remove_diacritics 2'
);

INSERT INTO bookmark_search (bookmark_id, url, title, description, author, notes, tags, content)
SELECT b.id,
       b.url,
       COALESCE(json_extract(b.metadata, '$.title'), ''),
       COALESCE(json_extract(b.metadata, '$.description'), ''),
       COALESCE(json_extract(b.metadata, '$.author'), ''),
       b.notes,
       COALESCE((SELECT group_concat(t.tag, ' ') FROM bookmark_tags t
                  WHERE t.bookmark_id = b.id), ''),
       COALESCE((SELECT c.text FROM bookmark_content c
                  WHERE c.bookmark_id = b.id), '')
  FROM bookmarks b;
`,

	// 5: federation.
	//
	// ap_keys holds exactly one row, enforced by the primary key check: the
	// instance has one actor, so it has one signing key. The private half
	// never leaves the database, which is also why it is not an environment
	// variable like the session key — it is generated here on first boot and
	// its public half is published at /ap/actor, so losing it means every
	// remote server's cached copy becomes wrong.
	//
	// ap_followers is keyed on the remote actor id rather than its inbox:
	// several actors on one server share an inbox, and it is the actor that
	// follows. shared_inbox is nullable because not every server has one;
	// delivery prefers it where it exists so one POST serves a whole instance.
	`
CREATE TABLE IF NOT EXISTS ap_keys (
    id          INTEGER PRIMARY KEY CHECK (id = 1),
    private_pem TEXT NOT NULL,             -- RSA-2048, generated on first boot
    public_pem  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS ap_followers (
    actor_id     TEXT PRIMARY KEY,         -- e.g. https://mastodon.social/users/friend
    inbox_url    TEXT NOT NULL,
    shared_inbox TEXT,
    created_at   TEXT NOT NULL             -- ISO-8601 UTC timestamp
);
`,
}

// migrate brings the database up to the current schema version, running only
// the steps it has not seen.
func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("reading schema version: %w", err)
	}
	if version > len(migrations) {
		return fmt.Errorf("the database is at schema version %d, newer than this build understands (%d)",
			version, len(migrations))
	}

	for i := version; i < len(migrations); i++ {
		if err := s.applyMigration(ctx, i+1, migrations[i]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) applyMigration(ctx context.Context, version int, statements string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("starting migration %d: %w", version, err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	if _, err := tx.ExecContext(ctx, statements); err != nil {
		return fmt.Errorf("applying migration %d: %w", version, err)
	}
	// PRAGMA does not take a bound parameter, and version is an int from this
	// package rather than anything a request supplies.
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
		return fmt.Errorf("recording migration %d: %w", version, err)
	}
	return tx.Commit()
}

// Upsert inserts a bookmark, or updates the existing row for the same URL. It
// reports whether a new bookmark was created.
//
// Posting a URL twice is an update rather than a duplicate: the id is derived
// from the URL, so the two are the same bookmark by construction. Notes are
// overwritten only when non-empty and tags are added rather than replaced, so
// re-saving a link never quietly discards what was already there.
func (s *Store) Upsert(ctx context.Context, b Bookmark, merge func(existing json.RawMessage) (json.RawMessage, error)) (Bookmark, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Bookmark{}, false, fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	var (
		existingMeta  string
		existingNotes string
	)
	err = tx.QueryRowContext(ctx,
		`SELECT metadata, notes FROM bookmarks WHERE id = ?`, b.ID).
		Scan(&existingMeta, &existingNotes)

	created := errors.Is(err, sql.ErrNoRows)
	switch {
	case created:
		meta := b.Metadata
		if len(meta) == 0 {
			meta = json.RawMessage("{}")
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO bookmarks (id, url, metadata, notes, created_at) VALUES (?, ?, ?, ?, ?)`,
			b.ID, b.URL, string(meta), b.Notes, formatTime(b.CreatedAt),
		); err != nil {
			return Bookmark{}, false, fmt.Errorf("inserting bookmark: %w", err)
		}

	case err != nil:
		return Bookmark{}, false, fmt.Errorf("reading bookmark: %w", err)

	default:
		merged, err := merge(json.RawMessage(existingMeta))
		if err != nil {
			return Bookmark{}, false, err
		}
		notes := existingNotes
		if b.Notes != "" {
			notes = b.Notes
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE bookmarks SET metadata = ?, notes = ? WHERE id = ?`,
			string(merged), notes, b.ID); err != nil {
			return Bookmark{}, false, fmt.Errorf("updating bookmark: %w", err)
		}
	}

	if err := addTags(ctx, tx, b.ID, b.Tags); err != nil {
		return Bookmark{}, false, err
	}
	if err := reindex(ctx, tx, b.ID); err != nil {
		return Bookmark{}, false, err
	}

	stored, err := get(ctx, tx, b.ID)
	if err != nil {
		return Bookmark{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Bookmark{}, false, fmt.Errorf("committing bookmark: %w", err)
	}
	return stored, created, nil
}

// Get returns one bookmark by id.
func (s *Store) Get(ctx context.Context, id string) (Bookmark, error) {
	return get(ctx, s.db, id)
}

func get(ctx context.Context, q queryer, id string) (Bookmark, error) {
	row := q.QueryRowContext(ctx,
		`SELECT id, url, metadata, notes, created_at FROM bookmarks WHERE id = ?`, id)
	b, err := scan(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Bookmark{}, ErrNotFound
	}
	if err != nil {
		return Bookmark{}, err
	}
	tags, err := tagsFor(ctx, q, id)
	if err != nil {
		return Bookmark{}, err
	}
	b.Tags = tags
	return b, nil
}

// List returns a page of bookmarks, newest first, with the total number of
// rows matching. An empty tag lists everything.
func (s *Store) List(ctx context.Context, opt ListOptions) ([]Bookmark, int64, error) {
	// A query that reduces to nothing searchable — punctuation only — is not a
	// search, and falls through to an ordinary listing rather than returning
	// an empty page.
	if expr := ftsQuery(opt.Query); expr != "" {
		return s.search(ctx, expr, opt)
	}

	tag, limit, offset := opt.Tag, opt.Limit, opt.Offset
	where, args := "", []any{}
	if tag != "" {
		where = ` WHERE EXISTS (
                    SELECT 1 FROM bookmark_tags t
                     WHERE t.bookmark_id = bookmarks.id AND t.tag = ?)`
		args = append(args, tag)
	}

	var total int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM bookmarks`+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("counting bookmarks: %w", err)
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT id, url, metadata, notes, created_at FROM bookmarks`+where+
			` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`,
		append(append([]any{}, args...), limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("listing bookmarks: %w", err)
	}
	defer rows.Close()

	items := make([]Bookmark, 0, limit)
	for rows.Next() {
		b, err := scan(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, b)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("listing bookmarks: %w", err)
	}

	if err := attachTags(ctx, s.db, items); err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

// Update applies a patch to an existing bookmark and returns the stored result.
func (s *Store) Update(ctx context.Context, id string, p Patch) (Bookmark, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Bookmark{}, fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	var exists bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM bookmarks WHERE id = ?)`, id).Scan(&exists); err != nil {
		return Bookmark{}, fmt.Errorf("reading bookmark: %w", err)
	}
	if !exists {
		return Bookmark{}, ErrNotFound
	}

	if p.Metadata != nil {
		if _, err := tx.ExecContext(ctx,
			`UPDATE bookmarks SET metadata = ? WHERE id = ?`, string(p.Metadata), id); err != nil {
			return Bookmark{}, fmt.Errorf("updating metadata: %w", err)
		}
	}
	if p.Notes != nil {
		if _, err := tx.ExecContext(ctx,
			`UPDATE bookmarks SET notes = ? WHERE id = ?`, *p.Notes, id); err != nil {
			return Bookmark{}, fmt.Errorf("updating notes: %w", err)
		}
	}
	if p.SetTags {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM bookmark_tags WHERE bookmark_id = ?`, id); err != nil {
			return Bookmark{}, fmt.Errorf("clearing tags: %w", err)
		}
		if err := addTags(ctx, tx, id, p.Tags); err != nil {
			return Bookmark{}, err
		}
	}

	if err := reindex(ctx, tx, id); err != nil {
		return Bookmark{}, err
	}

	updated, err := get(ctx, tx, id)
	if err != nil {
		return Bookmark{}, err
	}
	if err := tx.Commit(); err != nil {
		return Bookmark{}, fmt.Errorf("committing bookmark: %w", err)
	}
	return updated, nil
}

// UpdateMetadata replaces just the metadata document, which is what background
// enrichment does.
func (s *Store) UpdateMetadata(ctx context.Context, id string, metadata json.RawMessage) (Bookmark, error) {
	return s.Update(ctx, id, Patch{Metadata: metadata})
}

// SetContent stores the extracted article text for a bookmark, replacing any
// previous extraction. A bookmark that has since been deleted is ignored
// rather than reported: enrichment runs in the background, so the row going
// away underneath it is expected rather than exceptional.
func (s *Store) SetContent(ctx context.Context, id, text string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	// INSERT ... SELECT rather than VALUES: the select yields no row when the
	// bookmark is gone, which skips the write instead of tripping the foreign
	// key, and still takes the upsert branch when an extraction is replaced.
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO bookmark_content (bookmark_id, text, fetched_at)
		      SELECT id, ?, ? FROM bookmarks WHERE id = ?
		 ON CONFLICT (bookmark_id) DO UPDATE SET
		      text = excluded.text,
		      fetched_at = excluded.fetched_at`,
		stripSnippetMarkers(text), time.Now().UTC().Format(time.RFC3339), id,
	); err != nil {
		return fmt.Errorf("saving article text: %w", err)
	}

	// The article body is the bulk of what search looks at, so the index has
	// to move with it.
	if err := reindex(ctx, tx, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing article text: %w", err)
	}
	return nil
}

// MissingMetadata lists the bookmarks that have extracted article text but
// whose metadata document lacks the given top-level key.
func (s *Store) MissingMetadata(ctx context.Context, key string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT b.id FROM bookmarks b
		   JOIN bookmark_content c ON c.bookmark_id = b.id
		  WHERE json_type(b.metadata, '$.' || ?) IS NULL
		  ORDER BY b.id`, key)
	if err != nil {
		return nil, fmt.Errorf("listing bookmarks: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading bookmark id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Content returns the extracted article text for a bookmark. A bookmark with
// no extractable article returns an empty string and no error; only a missing
// bookmark is ErrNotFound.
func (s *Store) Content(ctx context.Context, id string) (string, error) {
	var text string
	err := s.db.QueryRowContext(ctx,
		`SELECT text FROM bookmark_content WHERE bookmark_id = ?`, id).Scan(&text)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// Distinguish "no article" from "no bookmark".
		var exists int
		if err := s.db.QueryRowContext(ctx,
			`SELECT 1 FROM bookmarks WHERE id = ?`, id).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return "", ErrNotFound
			}
			return "", fmt.Errorf("reading article text: %w", err)
		}
		return "", nil
	case err != nil:
		return "", fmt.Errorf("reading article text: %w", err)
	}
	return text, nil
}

// Delete removes a bookmark. Its tags go with it, by foreign key.
func (s *Store) Delete(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	res, err := tx.ExecContext(ctx, `DELETE FROM bookmarks WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("deleting bookmark: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	// Tags and article text go by foreign key; an FTS5 table takes none, so
	// its row has to be removed by hand or the bookmark stays searchable.
	if err := unindex(ctx, tx, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing deletion: %w", err)
	}
	return nil
}

// TagCount is a tag and how many bookmarks carry it.
type TagCount struct {
	Tag   string
	Count int64
}

// ListTags returns every tag in use, most used first, then alphabetically.
func (s *Store) ListTags(ctx context.Context) ([]TagCount, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT tag, COUNT(*) AS n FROM bookmark_tags
		  GROUP BY tag ORDER BY n DESC, tag ASC`)
	if err != nil {
		return nil, fmt.Errorf("listing tags: %w", err)
	}
	defer rows.Close()

	out := []TagCount{}
	for rows.Next() {
		var t TagCount
		if err := rows.Scan(&t.Tag, &t.Count); err != nil {
			return nil, fmt.Errorf("reading tag: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing tags: %w", err)
	}
	return out, nil
}

// addTags adds tags to a bookmark, ignoring any it already carries.
func addTags(ctx context.Context, q queryer, id string, tags []string) error {
	for _, tag := range tags {
		if _, err := q.ExecContext(ctx,
			`INSERT INTO bookmark_tags (bookmark_id, tag) VALUES (?, ?)
			 ON CONFLICT (bookmark_id, tag) DO NOTHING`, id, tag); err != nil {
			return fmt.Errorf("tagging bookmark: %w", err)
		}
	}
	return nil
}

func tagsFor(ctx context.Context, q queryer, id string) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT tag FROM bookmark_tags WHERE bookmark_id = ? ORDER BY tag`, id)
	if err != nil {
		return nil, fmt.Errorf("reading tags: %w", err)
	}
	defer rows.Close()

	tags := []string{}
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return nil, fmt.Errorf("reading tags: %w", err)
		}
		tags = append(tags, tag)
	}
	return tags, rows.Err()
}

// attachTags fills in the tags for a page of bookmarks in one query, rather
// than one per bookmark.
func attachTags(ctx context.Context, q queryer, items []Bookmark) error {
	if len(items) == 0 {
		return nil
	}

	placeholders := make([]string, len(items))
	args := make([]any, len(items))
	byID := make(map[string]*Bookmark, len(items))
	for i := range items {
		placeholders[i] = "?"
		args[i] = items[i].ID
		items[i].Tags = []string{}
		byID[items[i].ID] = &items[i]
	}

	rows, err := q.QueryContext(ctx,
		`SELECT bookmark_id, tag FROM bookmark_tags
		  WHERE bookmark_id IN (`+strings.Join(placeholders, ",")+`)
		  ORDER BY tag`, args...)
	if err != nil {
		return fmt.Errorf("reading tags: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var id, tag string
		if err := rows.Scan(&id, &tag); err != nil {
			return fmt.Errorf("reading tags: %w", err)
		}
		if b, ok := byID[id]; ok {
			b.Tags = append(b.Tags, tag)
		}
	}
	return rows.Err()
}

// queryer is satisfied by both *sql.DB and *sql.Tx.
type queryer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type scanner interface{ Scan(dest ...any) error }

// scanWithSnippet reads a bookmark row that carries a trailing snippet column.
func scanWithSnippet(row scanner, snippet *string) (Bookmark, error) {
	var (
		b         Bookmark
		meta      string
		createdAt string
	)
	if err := row.Scan(&b.ID, &b.URL, &meta, &b.Notes, &createdAt, snippet); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Bookmark{}, err
		}
		return Bookmark{}, fmt.Errorf("reading search result: %w", err)
	}
	b.Metadata = json.RawMessage(meta)
	t, err := parseTime(createdAt)
	if err != nil {
		return Bookmark{}, fmt.Errorf("bookmark %s has an unreadable created_at %q: %w", b.ID, createdAt, err)
	}
	b.CreatedAt = t
	return b, nil
}

func scan(row scanner) (Bookmark, error) {
	var (
		b         Bookmark
		meta      string
		createdAt string
	)
	if err := row.Scan(&b.ID, &b.URL, &meta, &b.Notes, &createdAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Bookmark{}, err
		}
		return Bookmark{}, fmt.Errorf("reading bookmark: %w", err)
	}
	b.Metadata = json.RawMessage(meta)
	t, err := parseTime(createdAt)
	if err != nil {
		return Bookmark{}, fmt.Errorf("bookmark %s has an unreadable created_at %q: %w", b.ID, createdAt, err)
	}
	b.CreatedAt = t
	return b, nil
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTime(v string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}
