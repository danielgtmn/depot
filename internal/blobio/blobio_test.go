package blobio

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/ownlabs-dev/depot"
)

func TestExact(t *testing.T) {
	for _, tc := range []struct {
		data string
		size int64
		ok   bool
	}{
		{"hello", 5, true},
		{"", 0, true},
		{"hello", 4, false},
		{"hello", 6, false},
		{"", 1, false},
		{"x", 0, false},
		{"anything", depot.UnknownSize, true},
	} {
		for _, wrap := range []func(io.Reader) io.Reader{
			func(r io.Reader) io.Reader { return r },
			iotest.OneByteReader,
			iotest.DataErrReader,
		} {
			got, err := io.ReadAll(Exact(wrap(strings.NewReader(tc.data)), tc.size))
			if tc.ok {
				if err != nil || string(got) != tc.data {
					t.Errorf("Exact(%q, %d) = %q, %v", tc.data, tc.size, got, err)
				}
			} else if !errors.Is(err, depot.ErrSize) {
				t.Errorf("Exact(%q, %d): err = %v, want ErrSize", tc.data, tc.size, err)
			}
		}
	}
}

func TestExactPassesReaderError(t *testing.T) {
	boom := errors.New("boom")
	_, err := io.ReadAll(Exact(io.MultiReader(strings.NewReader("ab"), iotest.ErrReader(boom)), 5))
	if !errors.Is(err, boom) {
		t.Errorf("err = %v, want boom", err)
	}
}

func TestWithContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := WithContext(ctx, strings.NewReader("abcdef"))
	buf := make([]byte, 2)
	if _, err := r.Read(buf); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := r.Read(buf); !errors.Is(err, context.Canceled) {
		t.Errorf("Read after cancel = %v", err)
	}
}

func TestRange(t *testing.T) {
	for _, tc := range []struct{ size, off, n, wantOff, wantN int64 }{
		{10, 0, -1, 0, 10},
		{10, 2, 3, 2, 3},
		{10, 8, 5, 8, 2},
		{10, 10, 1, 10, 0},
		{10, 20, -1, 10, 0},
		{0, 0, 5, 0, 0},
	} {
		off, n, err := Range(tc.size, tc.off, tc.n)
		if err != nil || off != tc.wantOff || n != tc.wantN {
			t.Errorf("Range(%d, %d, %d) = %d, %d, %v", tc.size, tc.off, tc.n, off, n, err)
		}
	}
	if _, _, err := Range(10, -1, 1); err == nil {
		t.Error("negative offset accepted")
	}
}
