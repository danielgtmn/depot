package sftp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

func payload(fields ...any) []byte {
	var b []byte
	for _, f := range fields {
		switch v := f.(type) {
		case uint32:
			b = binary.BigEndian.AppendUint32(b, v)
		case uint64:
			b = binary.BigEndian.AppendUint64(b, v)
		case string:
			b = binary.BigEndian.AppendUint32(b, uint32(len(v)))
			b = append(b, v...)
		}
	}
	return b
}

func TestReadPacketLimits(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   []byte
	}{
		{"zero length", []byte{0, 0, 0, 0}},
		{"too long", binary.BigEndian.AppendUint32(nil, maxPacket+1)},
		{"huge", []byte{0xff, 0xff, 0xff, 0xff, 1}},
		{"truncated", append(binary.BigEndian.AppendUint32(nil, 10), 101, 1, 2)},
	} {
		if _, _, err := readPacket(bytes.NewReader(tc.in)); err == nil {
			t.Errorf("%s: accepted", tc.name)
		}
	}
	pkt := newPacket(fxpStatus).u32(7).u32(fxOK).str("").str("").packet()
	typ, p, err := readPacket(bytes.NewReader(pkt))
	if err != nil || typ != fxpStatus || binary.BigEndian.Uint32(p) != 7 {
		t.Errorf("readPacket = %d, %x, %v", typ, p, err)
	}
	if _, _, err := readPacket(bytes.NewReader(nil)); err != io.EOF {
		t.Errorf("readPacket of nothing = %v, want io.EOF", err)
	}
}

func TestParseStatus(t *testing.T) {
	if err := parseStatus(payload(uint32(fxOK), "", "")); err != nil {
		t.Errorf("OK = %v", err)
	}
	if err := parseStatus(payload(uint32(fxOK))); err != nil {
		t.Errorf("OK without message = %v", err)
	}
	err := parseStatus(payload(uint32(fxNoSuchFile), "No such file", "en"))
	if !isStatus(err, fxNoSuchFile) {
		t.Errorf("NO_SUCH_FILE = %v", err)
	}
	if err := parseStatus(payload(uint32(fxFailure), "x")[:6]); !errors.Is(err, errBadPacket) {
		t.Errorf("truncated message = %v", err)
	}
	if err := parseStatus([]byte{0}); !errors.Is(err, errBadPacket) {
		t.Errorf("short status = %v", err)
	}
}

func TestParseName(t *testing.T) {
	p := payload(uint32(2),
		"a", "-rw-r--r-- a", uint32(attrSize|attrPerm|attrTime), uint64(5), uint32(0o100644), uint32(1), uint32(2),
		"d", "drwx d", uint32(attrPerm), uint32(0o040755))
	entries, err := parseName(p)
	if err != nil || len(entries) != 2 {
		t.Fatalf("parseName = %v, %v", entries, err)
	}
	if e := entries[0]; e.name != "a" || e.attrs.size != 5 || !e.attrs.isRegular() || e.attrs.mtime != 2 {
		t.Errorf("entry 0 = %+v", e)
	}
	if !entries[1].attrs.isDir() {
		t.Errorf("entry 1 = %+v", entries[1])
	}
	// A count that cannot fit must not allocate or loop.
	if _, err := parseName(payload(uint32(0xffffffff))); !errors.Is(err, errBadPacket) {
		t.Errorf("huge count = %v", err)
	}
	if _, err := parseName(payload(uint32(1), "a", "b", uint32(attrExt), uint32(maxExtCount+1))); !errors.Is(err, errBadPacket) {
		t.Errorf("too many extended attributes = %v", err)
	}
}

func TestParseHandleAndData(t *testing.T) {
	if h, err := parseHandle(payload("h1")); err != nil || h != "h1" {
		t.Errorf("parseHandle = %q, %v", h, err)
	}
	for _, p := range [][]byte{payload(""), payload(string(make([]byte, maxHandle+1))), append(payload("h"), 0)} {
		if _, err := parseHandle(p); err == nil {
			t.Errorf("parseHandle(%x) accepted", p)
		}
	}
	if _, err := parseData(payload("abc"), 2); err == nil {
		t.Error("parseData accepted more than requested")
	}
	if d, err := parseData(payload("abc"), 3); err != nil || string(d) != "abc" {
		t.Errorf("parseData = %q, %v", d, err)
	}
}

func TestParseVersion(t *testing.T) {
	v, ext, err := parseVersion(payload(uint32(3), "posix-rename@openssh.com", "1", "statvfs@openssh.com", "2"))
	if err != nil || v != 3 || ext["posix-rename@openssh.com"] != "1" {
		t.Errorf("parseVersion = %d, %v, %v", v, ext, err)
	}
	if _, _, err := parseVersion(payload(uint32(3), "name-without-data")); err == nil {
		t.Error("extension without data accepted")
	}
}

// FuzzPacket feeds arbitrary bytes from the "server" to the packet reader
// and every parser. They must never panic, and never accept more than the
// limits allow.
func FuzzPacket(f *testing.F) {
	f.Add(byte(fxpStatus), payload(uint32(fxNoSuchFile), "msg", ""))
	f.Add(byte(fxpHandle), payload("handle"))
	f.Add(byte(fxpData), payload("data"))
	f.Add(byte(fxpAttrs), payload(uint32(attrSize|attrPerm), uint64(1), uint32(0o100644)))
	f.Add(byte(fxpName), payload(uint32(1), "a", "b", uint32(0)))
	f.Add(byte(fxpVersion), payload(uint32(3), "posix-rename@openssh.com", "1"))
	f.Fuzz(func(t *testing.T, typ byte, p []byte) {
		if err := parseResponse(typ, p); err == nil {
			switch typ {
			case fxpData:
				if d, _ := parseData(p, chunkSize); len(d) > chunkSize {
					t.Fatal("data beyond chunk size accepted")
				}
			case fxpHandle:
				if h, _ := parseHandle(p); len(h) > maxHandle || h == "" {
					t.Fatal("bad handle accepted")
				}
			case fxpName:
				if e, _ := parseName(p); len(e)*12 > len(p) {
					t.Fatal("more entries than bytes")
				}
			}
		}
		// The same bytes as a stream of framed packets.
		r := bytes.NewReader(p)
		for {
			_, body, err := readPacket(r)
			if err != nil {
				break
			}
			if len(body) >= maxPacket {
				t.Fatal("packet over the limit accepted")
			}
		}
	})
}
