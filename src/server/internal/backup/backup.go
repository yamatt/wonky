// Package backup writes everything an instance keeps on disk to one archive.
package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/yamatt/wonky/src/server/internal/store"
)

// Names inside the archive. They are fixed, whatever DB_PATH and MEDIA_DIR
// say, and match the layout of /data in the container image.
const (
	DBName   = "wonky.db"
	MediaDir = "media"
)

// Write creates a gzipped tar at dest holding a snapshot of the database and
// the media directory. An existing file is replaced, but only once the new
// archive is complete.
//
// One file rather than a directory because it is usually fetched over SFTP,
// where every file costs a round trip.
//
// The archive holds the instance's ActivityPub private key, so it is readable
// only by its owner.
func Write(ctx context.Context, dbPath, mediaDir, dest string) (err error) {
	work, err := os.MkdirTemp(filepath.Dir(dest), ".wonky-backup-*")
	if err != nil {
		return fmt.Errorf("creating a working directory: %w", err)
	}
	defer os.RemoveAll(work)

	// The database goes first. Media is written before the row that names it,
	// so this order means the archive has every file its database refers to.
	snapshot := filepath.Join(work, DBName)
	if err := store.Snapshot(ctx, dbPath, snapshot); err != nil {
		return err
	}

	partial := filepath.Join(work, "archive")
	out, err := os.OpenFile(partial, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("creating the archive: %w", err)
	}
	defer out.Close()

	gz := gzip.NewWriter(out)
	tw := tar.NewWriter(gz)
	if err := addFile(tw, snapshot, DBName); err != nil {
		return err
	}
	if err := addMedia(ctx, tw, mediaDir); err != nil {
		return err
	}
	// Each Close flushes, so an error from any of them is a truncated archive.
	if err := errors.Join(tw.Close(), gz.Close(), out.Sync(), out.Close()); err != nil {
		return fmt.Errorf("finishing the archive: %w", err)
	}
	if err := os.Rename(partial, dest); err != nil {
		return fmt.Errorf("saving the archive: %w", err)
	}
	return nil
}

func addMedia(ctx context.Context, tw *tar.Writer, dir string) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		// The server may delete a file mid-walk, and an instance that has
		// never captured anything may have no media directory at all.
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading media: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		// A .part file is a download still in progress.
		if !d.Type().IsRegular() || strings.HasSuffix(p, ".part") {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		err = addFile(tw, p, path.Join(MediaDir, filepath.ToSlash(rel)))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	})
}

func addFile(tw *tar.Writer, src, name string) error {
	f, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("adding %s: %w", name, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("adding %s: %w", name, err)
	}
	err = tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg,
		Name:     name,
		Size:     info.Size(),
		Mode:     int64(info.Mode().Perm()),
		ModTime:  info.ModTime(),
	})
	if err != nil {
		return fmt.Errorf("adding %s: %w", name, err)
	}
	if _, err := io.Copy(tw, f); err != nil {
		return fmt.Errorf("adding %s: %w", name, err)
	}
	return nil
}
