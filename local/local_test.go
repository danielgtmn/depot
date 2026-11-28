package local_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtmn/depot"
	"github.com/danielgtmn/depot/local"
	"github.com/danielgtmn/depot/storetest"
)

func newStore(t *testing.T) (*local.Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := local.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, dir
}

func TestConformance(t *testing.T) {
	storetest.Run(t, func(t *testing.T) depot.Store {
		s, dir := newStore(t)
		t.Cleanup(func() {
			// No temporary files may be left behind, whatever the test did.
			filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
				if err == nil && strings.HasPrefix(d.Name(), depot.ReservedPrefix) {
					t.Errorf("temporary file left behind: %s", p)
				}
				return nil
			})
		})
		return s
	})
}

func TestNewMissingDir(t *testing.T) {
	if _, err := local.New(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("New of a missing directory succeeded")
	}
	f := filepath.Join(t.TempDir(), "file")
	os.WriteFile(f, nil, 0o644)
	if _, err := local.New(f); err == nil {
		t.Error("New of a file succeeded")
	}
}

// Symbolic links never lead out of the directory.
func TestNoEscape(t *testing.T) {
	s, dir := newStore(t)
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret"), []byte("secret"), 0o644)
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	ctx := context.Background()
	if _, err := s.Get(ctx, "link/secret"); err == nil {
		t.Error("Get through a symbolic link out of the directory succeeded")
	}
	if err := s.Put(ctx, "link/new", strings.NewReader("x"), 1, nil); err == nil {
		t.Error("Put through a symbolic link out of the directory succeeded")
	}
	if _, err := os.Stat(filepath.Join(outside, "new")); err == nil {
		t.Error("Put wrote outside the directory")
	}
	var names []string
	s.List(ctx, "", func(i depot.Info) error { names = append(names, i.Name); return nil })
	if len(names) != 0 {
		t.Errorf("List followed the link: %q", names)
	}
}

// Files that are no valid blob names, and temporary files, are not listed.
func TestListSkipsForeignFiles(t *testing.T) {
	s, dir := newStore(t)
	os.WriteFile(filepath.Join(dir, "with space"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, depot.ReservedPrefix+"tmp-123"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "ok"), nil, 0o644)
	var names []string
	if err := s.List(context.Background(), "", func(i depot.Info) error { names = append(names, i.Name); return nil }); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names, []string{"ok"}) {
		t.Errorf("List = %q, want [ok]", names)
	}
}
