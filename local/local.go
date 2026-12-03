// Package local is a depot.Store in a directory of the local file system,
// for tests and for disks such as USB drives.
//
// Blobs are plain files: the name "a/b/c" is the file a/b/c below the
// directory. All access goes through os.Root, so nothing outside the
// directory is read or written, even through symbolic links.
//
// Put writes a temporary file next to the target (named with
// depot.ReservedPrefix), syncs it and renames it into place. PutNew links
// the temporary file to the target, which fails if the target exists, so
// it needs a file system with hard links (not FAT or exFAT). Delete removes
// directories that became empty. A crashed Put can leave its temporary
// file behind; RemoveTemp (depot.TempCleaner) deletes old ones.
//
// File systems are not object stores: a name cannot be both a blob and a
// directory, so "a" and "a/b" cannot both exist, and on case-insensitive
// file systems (macOS, Windows) "A" and "a" are the same blob. ContentType
// and Metadata are checked but not kept.
package local

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/ownlabs-dev/depot"
	"github.com/ownlabs-dev/depot/internal/blobio"
)

// Store is a depot.Store in a local directory.
type Store struct {
	root *os.Root
}

var (
	_ depot.Store       = (*Store)(nil)
	_ depot.TempCleaner = (*Store)(nil)
)

// New opens the existing directory dir as a store. It does not create
// dir: a missing directory, such as an unmounted disk, is an error rather
// than a reason to write somewhere else.
func New(dir string) (*Store, error) {
	fi, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("local: %w", err)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("local: %s is not a directory", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("local: %w", err)
	}
	return &Store{root: root}, nil
}

// Close releases the directory. The store must not be used afterwards.
func (s *Store) Close() error { return s.root.Close() }

// Put implements depot.Store.
func (s *Store) Put(ctx context.Context, name string, r io.Reader, size int64, opts *depot.PutOptions) error {
	return s.put(ctx, name, r, size, opts, false)
}

// PutNew implements depot.Store.
func (s *Store) PutNew(ctx context.Context, name string, r io.Reader, size int64, opts *depot.PutOptions) error {
	return s.put(ctx, name, r, size, opts, true)
}

func (s *Store) put(ctx context.Context, name string, r io.Reader, size int64, opts *depot.PutOptions, exclusive bool) (err error) {
	if err := check(ctx, name); err != nil {
		return err
	}
	if err := depot.CheckPutOptions(opts); err != nil {
		return err
	}
	if size < 0 && size != depot.UnknownSize {
		return fmt.Errorf("local: invalid size %d", size)
	}
	if exclusive {
		// Fail early without writing; the link below decides for real.
		if _, err := s.root.Lstat(osPath(name)); err == nil {
			return fmt.Errorf("local: %q: %w", name, depot.ErrExists)
		}
	}
	dir := path.Dir(name)
	tmp, f, err := s.createTemp(dir)
	if err != nil {
		return err
	}
	defer func() {
		if f != nil {
			f.Close()
		}
		if err != nil {
			s.root.Remove(tmp)
		}
	}()
	if _, err := io.Copy(f, blobio.WithContext(ctx, blobio.Exact(r, size))); err != nil {
		return fmt.Errorf("local: write %q: %w", name, err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("local: write %q: %w", name, err)
	}
	cerr := f.Close()
	f = nil
	if cerr != nil {
		return fmt.Errorf("local: write %q: %w", name, cerr)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if exclusive {
		if err := s.root.Link(tmp, osPath(name)); err != nil {
			if errors.Is(err, fs.ErrExist) {
				return fmt.Errorf("local: %q: %w", name, depot.ErrExists)
			}
			return fmt.Errorf("local: put %q: %w", name, err)
		}
		s.root.Remove(tmp)
	} else if err := s.root.Rename(tmp, osPath(name)); err != nil {
		return fmt.Errorf("local: put %q: %w", name, err)
	}
	s.syncDir(dir)
	return nil
}

// createTemp creates a temporary file in dir, creating dir as needed. A
// concurrent Delete may remove a directory that just became empty, so a
// missing directory is retried a few times.
func (s *Store) createTemp(dir string) (string, *os.File, error) {
	var b [12]byte
	rand.Read(b[:])
	tmp := path.Join(dir, depot.ReservedPrefix+"tmp-"+hex.EncodeToString(b[:]))
	var err error
	for attempt := range 50 {
		if attempt > 0 {
			runtime.Gosched() // let the concurrent Delete finish
		}
		if dir != "." {
			if err = s.root.MkdirAll(osPath(dir), 0o755); err != nil {
				if dirVanished(err) {
					continue
				}
				return "", nil, fmt.Errorf("local: create directory for %q: %w", dir, err)
			}
		}
		var f *os.File
		f, err = s.root.OpenFile(osPath(tmp), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			return tmp, f, nil
		}
		if !dirVanished(err) {
			break
		}
	}
	return "", nil, fmt.Errorf("local: create temporary file in %q: %w", dir, err)
}

// dirVanished reports whether err is what creating something in a
// directory gives when a concurrent Delete removed that directory (it had
// just become empty) in between: ENOENT on Linux; on macOS also EINVAL, or
// EEXIST from MkdirAll racing with the removal (#23); on Windows "access
// denied" while the deletion is still pending. The caller re-creates the
// directory and tries again, a bounded number of times, so a real
// permission problem still surfaces.
func dirVanished(err error) bool {
	if runtime.GOOS == "windows" && errors.Is(err, fs.ErrPermission) {
		return true
	}
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrExist) || errors.Is(err, syscall.EINVAL)
}

// syncDir makes a rename durable where the platform supports syncing a
// directory. Failures are ignored: the data itself is synced already.
func (s *Store) syncDir(dir string) {
	if d, err := s.root.Open(osPath(dir)); err == nil {
		d.Sync()
		d.Close()
	}
}

// Get implements depot.Store.
func (s *Store) Get(ctx context.Context, name string) (io.ReadCloser, error) {
	return s.GetRange(ctx, name, 0, -1)
}

// GetRange implements depot.Store.
func (s *Store) GetRange(ctx context.Context, name string, offset, length int64) (io.ReadCloser, error) {
	if err := check(ctx, name); err != nil {
		return nil, err
	}
	if offset < 0 {
		return nil, fmt.Errorf("local: negative offset %d", offset)
	}
	f, err := s.root.Open(osPath(name))
	if err != nil {
		return nil, notFound(name, err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("local: stat %q: %w", name, err)
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("local: %q: %w", name, depot.ErrNotFound)
	}
	off, n, _ := blobio.Range(fi.Size(), offset, length)
	return &blobio.ReadCloser{
		Reader:    blobio.WithContext(ctx, io.NewSectionReader(f, off, n)),
		CloseFunc: f.Close,
	}, nil
}

// Stat implements depot.Store.
func (s *Store) Stat(ctx context.Context, name string) (depot.Info, error) {
	if err := check(ctx, name); err != nil {
		return depot.Info{}, err
	}
	fi, err := s.root.Stat(osPath(name))
	if err != nil {
		return depot.Info{}, notFound(name, err)
	}
	if !fi.Mode().IsRegular() {
		return depot.Info{}, fmt.Errorf("local: %q: %w", name, depot.ErrNotFound)
	}
	return depot.Info{Name: name, Size: fi.Size(), ModTime: fi.ModTime()}, nil
}

// List implements depot.Store.
func (s *Store) List(ctx context.Context, prefix string, fn func(depot.Info) error) error {
	if err := depot.ValidPrefix(prefix); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Start in the deepest directory the prefix names completely.
	start := "."
	if i := strings.LastIndexByte(prefix, '/'); i >= 0 {
		start = prefix[:i]
	}
	err := fs.WalkDir(s.root.FS(), start, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == start && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNotDir)) {
				return fs.SkipAll
			}
			if errors.Is(err, fs.ErrNotExist) {
				return nil // removed while walking
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if p == start {
			if !d.IsDir() {
				return fs.SkipAll
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), depot.ReservedPrefix) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			// Descend only where names can still match the prefix.
			if strings.HasPrefix(p+"/", prefix) || strings.HasPrefix(prefix, p+"/") {
				return nil
			}
			return fs.SkipDir
		}
		if !d.Type().IsRegular() || !strings.HasPrefix(p, prefix) || depot.ValidName(p) != nil {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		return fn(depot.Info{Name: p, Size: fi.Size(), ModTime: fi.ModTime()})
	})
	return err
}

// Delete implements depot.Store.
func (s *Store) Delete(ctx context.Context, name string) error {
	if err := check(ctx, name); err != nil {
		return err
	}
	fi, err := s.root.Lstat(osPath(name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("local: delete %q: %w", name, err)
	}
	if fi.IsDir() {
		return nil // no blob of that name
	}
	if err := s.root.Remove(osPath(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("local: delete %q: %w", name, err)
	}
	// Remove directories that became empty, up to the store's directory.
	// Removing a directory that is not empty fails, which ends the loop.
	for d := path.Dir(name); d != "."; d = path.Dir(d) {
		if s.root.Remove(osPath(d)) != nil {
			break
		}
	}
	return nil
}

// RemoveTemp implements depot.TempCleaner: it deletes temporary files
// older than age that a crashed Put left behind, and directories that
// became empty.
func (s *Store) RemoveTemp(ctx context.Context, age time.Duration) (int, error) {
	if age <= 0 {
		return 0, fmt.Errorf("local: RemoveTemp: age %v is not positive", age)
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	cutoff := time.Now().Add(-age)
	n := 0
	var dirs []string
	err := fs.WalkDir(s.root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil // removed while walking
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !strings.HasPrefix(d.Name(), depot.ReservedPrefix) {
			return nil
		}
		if d.IsDir() {
			return fs.SkipDir // not made by depot
		}
		if !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !fi.ModTime().Before(cutoff) {
			return nil
		}
		if err := s.root.Remove(osPath(p)); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		n++
		dirs = append(dirs, path.Dir(p))
		return nil
	})
	// Remove directories that became empty, as Delete does.
	for _, dir := range dirs {
		for d := dir; d != "."; d = path.Dir(d) {
			if s.root.Remove(osPath(d)) != nil {
				break
			}
		}
	}
	if err != nil {
		return n, fmt.Errorf("local: RemoveTemp: %w", err)
	}
	return n, nil
}

func check(ctx context.Context, name string) error {
	if err := depot.ValidName(name); err != nil {
		return err
	}
	return ctx.Err()
}

func notFound(name string, err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNotDir) {
		return fmt.Errorf("local: %q: %w", name, depot.ErrNotFound)
	}
	return fmt.Errorf("local: %q: %w", name, err)
}

// errNotDir is what opening "a/b" gives when "a" is a file.
var errNotDir error = syscall.ENOTDIR

func osPath(name string) string { return filepath.FromSlash(name) }
