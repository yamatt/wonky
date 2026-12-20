package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/yamatt/wonky/src/server/internal/markdown"
)

// searchColumns is the column list the index is written with, kept beside the
// migration that creates it so the two cannot drift.
const searchColumns = `bookmark_id, url, title, description, author, notes, tags, content`

// searchWeights are the bm25 weights, one per column in the order above.
//
// bookmark_id is UNINDEXED but still occupies a column position, so it takes a
// zero. Title outweighs everything because a word in a title is what the page
// is about; article text is weighted lowest because there is so much of it that
// an incidental mention would otherwise outrank a real one. Notes sit high:
// they are the one field the person wrote themselves.
const searchWeights = `0.0, 2.0, 10.0, 4.0, 3.0, 6.0, 5.0, 1.0`

// snippetOpen and snippetClose mark a match inside a snippet. They are control
// characters rather than markup so that the surrounding text can be escaped
// before they are turned into tags: article text comes from whatever page was
// bookmarked, and must never reach a browser as live HTML.
const (
	snippetOpen  = "\x02"
	snippetClose = "\x03"
)

// reindex rebuilds a bookmark's row in the full-text index. It is called from
// inside the transaction of every write path, so the index commits or rolls
// back with the data it describes.
//
// Notes are the one column not taken straight from the table. They are stored
// as the Markdown that was typed, and what belongs in the index is the text of
// the note: indexing the source would let a stray asterisk count as a word,
// would file a bookmark under the hostname of every link in its note, and
// would have snippet() quote the markup back at the person searching.
func reindex(ctx context.Context, q queryer, id string) error {
	if _, err := q.ExecContext(ctx,
		`DELETE FROM bookmark_search WHERE bookmark_id = ?`, id); err != nil {
		return fmt.Errorf("clearing search index: %w", err)
	}

	var notes string
	err := q.QueryRowContext(ctx, `SELECT notes FROM bookmarks WHERE id = ?`, id).Scan(&notes)
	if errors.Is(err, sql.ErrNoRows) {
		// Nothing to index. A caller inside a transaction that has just
		// written the row never lands here; one reindexing something already
		// deleted has had the row removed above, which is the whole job.
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading notes for the search index: %w", err)
	}

	if _, err := q.ExecContext(ctx,
		`INSERT INTO bookmark_search (`+searchColumns+`)
		 SELECT b.id,
		        b.url,
		        COALESCE(json_extract(b.metadata, '$.title'), ''),
		        COALESCE(json_extract(b.metadata, '$.description'), ''),
		        COALESCE(json_extract(b.metadata, '$.author'), ''),
		        ?,
		        COALESCE((SELECT group_concat(t.tag, ' ') FROM bookmark_tags t
		                   WHERE t.bookmark_id = b.id), ''),
		        COALESCE((SELECT c.text FROM bookmark_content c
		                   WHERE c.bookmark_id = b.id), '')
		   FROM bookmarks b
		  WHERE b.id = ?`, markdown.Plain(notes), id); err != nil {
		return fmt.Errorf("writing search index: %w", err)
	}
	return nil
}

// unindex drops a bookmark from the full-text index. An FTS5 table takes no
// foreign key, so deletion is not cascaded for us.
func unindex(ctx context.Context, q queryer, id string) error {
	if _, err := q.ExecContext(ctx,
		`DELETE FROM bookmark_search WHERE bookmark_id = ?`, id); err != nil {
		return fmt.Errorf("removing from search index: %w", err)
	}
	return nil
}

// ftsQuery turns whatever someone typed into a safe FTS5 query.
//
// FTS5 has its own expression syntax, in which a bare apostrophe, colon,
// asterisk, parenthesis or the words AND, OR and NOT are operators. Passing a
// search box straight through is a syntax error waiting to happen — `C++ (or
// rust)` does not parse — so every word is wrapped as a quoted phrase, where
// FTS5 treats it as literal text. Words are then required together, and the
// last one is given a prefix match so that results narrow as you type.
//
// It returns "" when nothing searchable is left, which the caller reads as
// "not a search".
func ftsQuery(raw string) string {
	words := strings.FieldsFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r)
	})

	terms := make([]string, 0, len(words))
	for _, w := range words {
		// A word of pure punctuation tokenizes to nothing, and requiring it
		// would match nothing at all, so "go ---" would come back empty.
		if !strings.ContainsFunc(w, func(r rune) bool {
			return unicode.IsLetter(r) || unicode.IsDigit(r)
		}) {
			continue
		}
		// Doubling quotes is how a quote is escaped inside an FTS5 phrase.
		terms = append(terms, `"`+strings.ReplaceAll(w, `"`, `""`)+`"`)
	}
	if len(terms) == 0 {
		return ""
	}

	// Prefix-match the final word only: the earlier ones are complete, but the
	// one being typed is not yet.
	terms[len(terms)-1] += "*"
	return strings.Join(terms, " AND ")
}

// splitSnippet turns FTS5's marked excerpt into alternating runs of plain
// text, saying for each whether it is part of the match.
//
// No markup is produced here, and none is stored. The database layer has no
// business emitting HTML: doing so would put an escaping obligation on every
// consumer, and anything that forgot would have an injection bug, since the
// text came from whatever page was bookmarked. Runs of plain text can be
// rendered by ordinary templating, which escapes as a matter of course.
func splitSnippet(raw string) []SnippetRun {
	if raw == "" {
		return nil
	}

	var (
		runs  []SnippetRun
		buf   strings.Builder
		match bool
	)
	flush := func() {
		if buf.Len() > 0 {
			runs = append(runs, SnippetRun{Text: buf.String(), Match: match})
			buf.Reset()
		}
	}

	for _, r := range raw {
		switch string(r) {
		case snippetOpen:
			flush()
			match = true
		case snippetClose:
			flush()
			match = false
		default:
			buf.WriteRune(r)
		}
	}
	flush()
	return runs
}

// stripSnippetMarkers removes the control characters used as snippet markers
// from text on its way into the index, so that a document containing one
// cannot fake a highlight.
func stripSnippetMarkers(s string) string {
	if !strings.ContainsAny(s, snippetOpen+snippetClose) {
		return s
	}
	return strings.NewReplacer(snippetOpen, "", snippetClose, "").Replace(s)
}

// search runs a full-text query. expr is already an FTS5 expression from
// ftsQuery; opt supplies an optional tag filter and the page window.
func (s *Store) search(ctx context.Context, expr string, opt ListOptions) ([]Bookmark, int64, error) {
	where := ` WHERE bookmark_search MATCH ?`
	args := []any{expr}
	if opt.Tag != "" {
		where += ` AND EXISTS (
                     SELECT 1 FROM bookmark_tags t
                      WHERE t.bookmark_id = bookmark_search.bookmark_id AND t.tag = ?)`
		args = append(args, opt.Tag)
	}

	from := ` FROM bookmark_search
	          JOIN bookmarks b ON b.id = bookmark_search.bookmark_id`

	var total int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*)`+from+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("counting search results: %w", err)
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT b.id, b.url, b.metadata, b.notes, b.created_at,
		        snippet(bookmark_search, -1, '`+snippetOpen+`', '`+snippetClose+`', '…', 18)`+
			from+where+
			// bm25 returns a negative score, more negative being a better
			// match, so ascending order is best-first.
			` ORDER BY bm25(bookmark_search, `+searchWeights+`), b.created_at DESC, b.id DESC
			  LIMIT ? OFFSET ?`,
		append(append([]any{}, args...), opt.Limit, opt.Offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("searching bookmarks: %w", err)
	}
	defer rows.Close()

	items := make([]Bookmark, 0, opt.Limit)
	for rows.Next() {
		var raw string
		b, err := scanWithSnippet(rows, &raw)
		if err != nil {
			return nil, 0, err
		}
		b.Snippet = splitSnippet(raw)
		items = append(items, b)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("searching bookmarks: %w", err)
	}

	if err := attachTags(ctx, s.db, items); err != nil {
		return nil, 0, err
	}
	return items, total, nil
}
