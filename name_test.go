package depot_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/ownlabs-dev/depot"
)

func TestValidName(t *testing.T) {
	seg := strings.Repeat("a", depot.MaxSegmentLength)
	for _, name := range []string{
		"a", "a/b", "A-z_0.9", "..a", "a..b", ".x", "-", "_", "a/b/c/d",
		seg, seg + "/" + seg, ".depot", "x.depot-", "depot-x",
		strings.Repeat("ab/", 255) + "abc", // 768 bytes
	} {
		if err := depot.ValidName(name); err != nil {
			t.Errorf("ValidName(%q) = %v, want nil", name, err)
		}
	}
	for _, name := range []string{
		"", "/", "/a", "a/", "a//b", ".", "..", "./a", "a/.", "a/../b",
		"a b", "a\tb", "a\\b", "ä", "a\x00", "a:b", "a+b", "a%2Fb",
		".depot-", ".depot-tmp-1", "a/.depot-x/b", seg + "a",
		"a.", "x..", "a./b", "a/b.", "...",
		strings.Repeat("ab/", 255) + "abcd", // 769 bytes
	} {
		err := depot.ValidName(name)
		if !errors.Is(err, depot.ErrInvalidName) {
			t.Errorf("ValidName(%q) = %v, want ErrInvalidName", name, err)
		}
	}
}

func TestValidPrefix(t *testing.T) {
	for _, p := range []string{"", "a", "a/", "a/b", "a/b/", "a/.", "a/..", ".", "..", ".depot", "a/.depot"} {
		if err := depot.ValidPrefix(p); err != nil {
			t.Errorf("ValidPrefix(%q) = %v, want nil", p, err)
		}
	}
	for _, p := range []string{"/", "/a", "a//", "./", "../", "a/../", "a b", "ä", ".depot-", "a/.depot-x", ".depot-x/"} {
		if err := depot.ValidPrefix(p); !errors.Is(err, depot.ErrInvalidName) {
			t.Errorf("ValidPrefix(%q) = %v, want ErrInvalidName", p, err)
		}
	}
}

func TestInvalidNameErrorIsShort(t *testing.T) {
	err := depot.ValidName(strings.Repeat("\x01", 10000))
	if len(err.Error()) > 200 {
		t.Errorf("error for a huge name has %d bytes", len(err.Error()))
	}
}

func TestCheckPutOptions(t *testing.T) {
	good := []*depot.PutOptions{
		nil, {}, {ContentType: "application/octet-stream"},
		{Metadata: map[string]string{"a": "", "snapshot-id": "2026-11-28 12:00", "x-1": "~!"}},
	}
	for _, o := range good {
		if err := depot.CheckPutOptions(o); err != nil {
			t.Errorf("CheckPutOptions(%+v) = %v", o, err)
		}
	}
	bad := []*depot.PutOptions{
		{ContentType: "a\r\nb"},
		{ContentType: strings.Repeat("a", 257)},
		{Metadata: map[string]string{"A": "x"}},
		{Metadata: map[string]string{"a_b": "x"}},
		{Metadata: map[string]string{strings.Repeat("k", 65): "x"}},
		{Metadata: map[string]string{"k": "\x7f"}},
		{Metadata: map[string]string{"k": "x "}},
		{Metadata: map[string]string{"k": strings.Repeat("v", 2048)}},
	}
	for _, o := range bad {
		if err := depot.CheckPutOptions(o); !errors.Is(err, depot.ErrInvalidOptions) {
			t.Errorf("CheckPutOptions(%+v) = %v, want ErrInvalidOptions", o, err)
		}
	}
}

// FuzzValidName checks that every accepted name has the documented shape,
// and that names and prefixes agree.
func FuzzValidName(f *testing.F) {
	for _, s := range []string{"a", "a/b", "/a", "a//b", "..", ".depot-x", "a/.", "ä", "a b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		err := depot.ValidName(name)
		if err != nil {
			if !errors.Is(err, depot.ErrInvalidName) {
				t.Fatalf("error %v does not wrap ErrInvalidName", err)
			}
			return
		}
		if name == "" || len(name) > depot.MaxNameLength || name[0] == '/' || name[len(name)-1] == '/' {
			t.Fatalf("accepted %q", name)
		}
		for seg := range strings.SplitSeq(name, "/") {
			if seg == "" || seg[len(seg)-1] == '.' || len(seg) > depot.MaxSegmentLength ||
				strings.HasPrefix(seg, depot.ReservedPrefix) {
				t.Fatalf("accepted %q with segment %q", name, seg)
			}
			for _, c := range []byte(seg) {
				if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-", rune(c)) {
					t.Fatalf("accepted %q with byte %q", name, c)
				}
			}
		}
		// A valid name is a valid prefix, and so is every start of it.
		for i := 0; i <= len(name); i++ {
			if err := depot.ValidPrefix(name[:i]); err != nil {
				t.Fatalf("ValidName(%q) ok but ValidPrefix(%q) = %v", name, name[:i], err)
			}
		}
		if err := depot.ValidPrefix(name + "/"); err != nil {
			t.Fatalf("ValidPrefix(%q) = %v", name+"/", err)
		}
	})
}
