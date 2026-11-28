package depot

import (
	"fmt"
	"strings"
)

// Limits for names, chosen so that every backend can store every valid
// name: S3 keys are at most 1024 bytes, which leaves room for a store
// prefix of up to MaxPrefixLength bytes, and file names on common file
// systems are at most 255 bytes.
const (
	MaxNameLength    = 768
	MaxSegmentLength = 255
	// MaxPrefixLength is the longest prefix (s3) or root directory (sftp)
	// a backend may put before names.
	MaxPrefixLength = 255
)

// ReservedPrefix starts the names of temporary files that the file-based
// backends (local, sftp) write next to a blob before renaming them into
// place. No segment of a valid name may start with it, so such files never
// collide with blobs, and List skips them.
const ReservedPrefix = ".depot-"

// ValidName reports whether name may be used as a blob name, and returns an
// error wrapping ErrInvalidName if not. Every backend calls it first.
//
// A name is one or more segments separated by '/'. A segment consists of
// the characters A–Z, a–z, 0–9, '.', '_' and '-', does not end with '.'
// (so it is never "." or ".."; some file systems drop a trailing dot), does
// not start with ReservedPrefix and is at most MaxSegmentLength bytes. So a
// name has no leading or trailing '/', no "//", no spaces and no other
// characters, and at most MaxNameLength bytes.
//
// Apps that store user-chosen file names map them to valid names
// themselves, for example with a hash or an id.
func ValidName(name string) error {
	if name == "" {
		return invalid(name, "empty")
	}
	if len(name) > MaxNameLength {
		return invalid(name, fmt.Sprintf("longer than %d bytes", MaxNameLength))
	}
	for seg := range strings.SplitSeq(name, "/") {
		if err := validSegment(name, seg); err != nil {
			return err
		}
	}
	return nil
}

// ValidPrefix reports whether prefix may be passed to List, and returns an
// error wrapping ErrInvalidName if not. A prefix is empty, or a valid name,
// or a valid name followed by '/', or a valid name whose last segment is
// cut short (any non-empty start of a valid segment, including ".").
func ValidPrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	if len(prefix) > MaxNameLength {
		return invalid(prefix, fmt.Sprintf("longer than %d bytes", MaxNameLength))
	}
	segs := strings.Split(prefix, "/")
	last := segs[len(segs)-1]
	for _, seg := range segs[:len(segs)-1] {
		if err := validSegment(prefix, seg); err != nil {
			return err
		}
	}
	if last == "" {
		// A trailing '/' after at least one full segment; a lone "/" has
		// an empty first segment and fails above.
		return nil
	}
	if len(last) > MaxSegmentLength {
		return invalid(prefix, "segment too long")
	}
	for i := 0; i < len(last); i++ {
		if !nameChar(last[i]) {
			return invalid(prefix, fmt.Sprintf("character %q not allowed", last[i]))
		}
	}
	// A cut-short segment may still match valid names: "." matches ".a",
	// ".depot" matches ".depots". It may not start with the reserved
	// prefix, which matches only temporary files.
	if strings.HasPrefix(last, ReservedPrefix) {
		return invalid(prefix, "starts with the reserved "+ReservedPrefix)
	}
	return nil
}

func validSegment(name, seg string) error {
	switch {
	case seg == "":
		return invalid(name, "empty segment")
	case seg == "." || seg == "..":
		return invalid(name, "segment "+seg)
	case seg[len(seg)-1] == '.':
		// Windows and SMB shares drop a trailing dot: "a." would be
		// stored as "a".
		return invalid(name, "segment ends with '.'")
	case len(seg) > MaxSegmentLength:
		return invalid(name, fmt.Sprintf("segment longer than %d bytes", MaxSegmentLength))
	case strings.HasPrefix(seg, ReservedPrefix):
		return invalid(name, "segment starts with the reserved "+ReservedPrefix)
	}
	for i := 0; i < len(seg); i++ {
		if !nameChar(seg[i]) {
			return invalid(name, fmt.Sprintf("character %q not allowed", seg[i]))
		}
	}
	return nil
}

func nameChar(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' ||
		c == '.' || c == '_' || c == '-'
}

// invalid quotes at most the first 32 bytes of a bad name, so a huge or
// binary name does not flood logs.
func invalid(name, why string) error {
	if len(name) > 32 {
		name = name[:32] + "…"
	}
	return fmt.Errorf("%w %q: %s", ErrInvalidName, name, why)
}

// Limits for PutOptions.
const (
	MaxContentTypeLength = 256
	MaxMetadataKeyLength = 64
	MaxMetadataSize      = 2048
)

// CheckPutOptions returns an error wrapping ErrInvalidOptions if opts break
// the rules documented on PutOptions. A nil opts is valid.
func CheckPutOptions(opts *PutOptions) error {
	if opts == nil {
		return nil
	}
	if len(opts.ContentType) > MaxContentTypeLength {
		return fmt.Errorf("%w: content type longer than %d bytes", ErrInvalidOptions, MaxContentTypeLength)
	}
	if !printable(opts.ContentType) {
		return fmt.Errorf("%w: content type has characters other than printable ASCII", ErrInvalidOptions)
	}
	total := 0
	for k, v := range opts.Metadata {
		if k == "" || len(k) > MaxMetadataKeyLength {
			return fmt.Errorf("%w: metadata key must have 1 to %d characters", ErrInvalidOptions, MaxMetadataKeyLength)
		}
		for i := 0; i < len(k); i++ {
			c := k[i]
			if !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-') {
				return fmt.Errorf("%w: metadata key %q: only a-z, 0-9 and '-' allowed", ErrInvalidOptions, k)
			}
		}
		if !printable(v) || strings.TrimSpace(v) != v {
			// Leading and trailing spaces would be lost in HTTP headers.
			return fmt.Errorf("%w: metadata value for %q: printable ASCII without leading or trailing spaces only", ErrInvalidOptions, k)
		}
		total += len(k) + len(v)
	}
	if total > MaxMetadataSize {
		return fmt.Errorf("%w: metadata larger than %d bytes", ErrInvalidOptions, MaxMetadataSize)
	}
	return nil
}

// printable reports whether s has only printable ASCII (space to '~').
func printable(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}
