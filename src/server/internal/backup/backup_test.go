package backup_test

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/yamatt/wonky/src/server/internal/backup"
	"github.com/yamatt/wonky/src/server/internal/store"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// extract unpacks an archive the way a restore would, returning its directory
// and how many files it held.
func extract(t *testing.T, archive string) (string, int) {
	t.Helper()
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	dir, n := t.TempDir(), 0
	for tr := tar.NewReader(gz); ; n++ {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return dir, n
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, h.Name), string(body))
	}
}

func TestBackupRestores(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath, media := filepath.Join(dir, "live.db"), filepath.Join(dir, "shots")

	// Left open throughout, as the server's would be, so the bookmark is
	// still in the write-ahead log when the backup is taken.
	live, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	const url = "https://example.com/"
	id := store.IDForURL(url)
	_, _, err = live.Upsert(ctx, store.Bookmark{
		ID: id, URL: url, Notes: "keep me", Tags: []string{"saved"},
		Metadata: json.RawMessage(`{"title":"Example"}`),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := live.SaveAPKeys(ctx, store.Keys{PrivatePEM: "private", PublicPEM: "public"}); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(media, id+".webp"), "screenshot")
	write(t, filepath.Join(media, "icons", "abc.png"), "icon")
	write(t, filepath.Join(media, id+".123.part"), "unfinished")

	dest := filepath.Join(dir, "out", "backup.tar.gz")
	write(t, dest, "yesterday's backup")
	if err := backup.Write(ctx, dbPath, media, dest); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("archive mode is %v, want 0600: it holds a private key", info.Mode().Perm())
	}
	if left, _ := os.ReadDir(filepath.Dir(dest)); len(left) != 1 {
		t.Errorf("backup left working files behind: %v", left)
	}

	got, n := extract(t, dest)
	if n != 3 {
		t.Errorf("archive holds %d files, want the database and two media files", n)
	}
	for name, want := range map[string]string{
		"media/" + id + ".webp": "screenshot",
		"media/icons/abc.png":   "icon",
	} {
		if b, err := os.ReadFile(filepath.Join(got, name)); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", name, b, err, want)
		}
	}

	restored, err := store.Open(ctx, filepath.Join(got, backup.DBName))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	b, err := restored.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if b.Notes != "keep me" || len(b.Tags) != 1 || b.Tags[0] != "saved" {
		t.Errorf("restored bookmark is %+v", b)
	}
	if keys, err := restored.APKeys(ctx); err != nil || keys.PrivatePEM != "private" {
		t.Errorf("restored keys: %v, %v", keys, err)
	}
	found, _, err := restored.List(ctx, store.ListOptions{Query: "keep", Limit: 10})
	if err != nil || len(found) != 1 {
		t.Errorf("searching the restored database found %d, %v; want 1", len(found), err)
	}
}

func TestBackupWithoutMedia(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	dbPath := filepath.Join(dir, "live.db")
	st, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	dest := filepath.Join(dir, "backup.tar.gz")
	if err := backup.Write(ctx, dbPath, filepath.Join(dir, "none"), dest); err != nil {
		t.Fatal(err)
	}
	if _, n := extract(t, dest); n != 1 {
		t.Errorf("archive holds %d files, want only the database", n)
	}
}

// A wrong DB_PATH has to fail rather than produce a valid, empty backup, and
// a failure has to leave the previous archive alone.
func TestBackupOfWrongDatabase(t *testing.T) {
	for name, content := range map[string]*string{
		"missing":        nil,
		"empty":          new(string),
		"not a database": func() *string { s := "just some text, not SQLite"; return &s }(),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			dbPath, dest := filepath.Join(dir, "x.db"), filepath.Join(dir, "backup.tar.gz")
			if content != nil {
				write(t, dbPath, *content)
			}
			write(t, dest, "previous")
			if err := backup.Write(context.Background(), dbPath, dir, dest); err == nil {
				t.Fatal("backup succeeded")
			}
			if content == nil {
				if _, err := os.Stat(dbPath); err == nil {
					t.Error("backup created the missing database")
				}
			}
			if b, _ := os.ReadFile(dest); string(b) != "previous" {
				t.Errorf("previous archive was replaced with %q", b)
			}
		})
	}
}
