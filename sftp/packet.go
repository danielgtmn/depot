package sftp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// SFTP version 3 (draft-ietf-secsh-filexfer-02), only what depot needs.

// Packet types.
const (
	fxpInit          = 1
	fxpVersion       = 2
	fxpOpen          = 3
	fxpClose         = 4
	fxpRead          = 5
	fxpWrite         = 6
	fxpLstat         = 7
	fxpFstat         = 8
	fxpOpendir       = 11
	fxpReaddir       = 12
	fxpRemove        = 13
	fxpMkdir         = 14
	fxpRmdir         = 15
	fxpStat          = 17
	fxpRename        = 18
	fxpStatus        = 101
	fxpHandle        = 102
	fxpData          = 103
	fxpName          = 104
	fxpAttrs         = 105
	fxpExtended      = 200
	fxpExtendedReply = 201
)

// Status codes.
const (
	fxOK               = 0
	fxEOF              = 1
	fxNoSuchFile       = 2
	fxPermissionDenied = 3
	fxFailure          = 4
	fxBadMessage       = 5
	fxNoConnection     = 6
	fxConnectionLost   = 7
	fxOpUnsupported    = 8
)

// Open flags.
const (
	fxfRead   = 0x01
	fxfWrite  = 0x02
	fxfCreat  = 0x08
	fxfTrunc  = 0x10
	fxfExcl   = 0x20
	attrSize  = 0x01
	attrUIDGI = 0x02
	attrPerm  = 0x04
	attrTime  = 0x08
	attrExt   = 0x80000000
)

// File type bits in permissions (POSIX st_mode).
const (
	modeType = 0o170000
	modeReg  = 0o100000
	modeDir  = 0o040000
)

// Limits for what the server sends. All servers must accept packets of
// 34000 bytes; depot reads at most chunkSize per request, so anything much
// larger than that is a broken or hostile server.
const (
	maxPacket   = 256 << 10
	chunkSize   = 32 << 10
	maxHandle   = 256
	maxExtCount = 64
)

var errBadPacket = errors.New("sftp: malformed packet from server")

// encoder builds an outgoing packet: length, type, payload.
type encoder struct{ b []byte }

func newPacket(typ byte) *encoder {
	e := &encoder{b: make([]byte, 4, 64)}
	e.b = append(e.b, typ)
	return e
}

func (e *encoder) u32(v uint32) *encoder { e.b = binary.BigEndian.AppendUint32(e.b, v); return e }
func (e *encoder) u64(v uint64) *encoder { e.b = binary.BigEndian.AppendUint64(e.b, v); return e }
func (e *encoder) str(s string) *encoder {
	e.u32(uint32(len(s)))
	e.b = append(e.b, s...)
	return e
}
func (e *encoder) bytes(p []byte) *encoder {
	e.u32(uint32(len(p)))
	e.b = append(e.b, p...)
	return e
}

// bytes returns the finished packet with its length filled in.
func (e *encoder) packet() []byte {
	binary.BigEndian.PutUint32(e.b, uint32(len(e.b)-4))
	return e.b
}

// decoder reads fields of an incoming packet, failing on anything that
// does not fit into the remaining bytes.
type decoder struct {
	b   []byte
	err error
}

func (d *decoder) fail() {
	if d.err == nil {
		d.err = errBadPacket
	}
	d.b = nil
}

func (d *decoder) u32() uint32 {
	if len(d.b) < 4 {
		d.fail()
		return 0
	}
	v := binary.BigEndian.Uint32(d.b)
	d.b = d.b[4:]
	return v
}

func (d *decoder) u64() uint64 {
	if len(d.b) < 8 {
		d.fail()
		return 0
	}
	v := binary.BigEndian.Uint64(d.b)
	d.b = d.b[8:]
	return v
}

// bytes returns a length-prefixed field, aliasing the packet.
func (d *decoder) bytes() []byte {
	n := d.u32()
	if d.err != nil || uint64(n) > uint64(len(d.b)) {
		d.fail()
		return nil
	}
	v := d.b[:n:n]
	d.b = d.b[n:]
	return v
}

func (d *decoder) str() string { return string(d.bytes()) }

// readPacket reads one packet: its type and the rest of it.
func readPacket(r io.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:4]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:4])
	if n < 1 || n > maxPacket {
		return 0, nil, fmt.Errorf("%w: length %d", errBadPacket, n)
	}
	if _, err := io.ReadFull(r, hdr[4:5]); err != nil {
		return 0, nil, unexpected(err)
	}
	payload := make([]byte, n-1)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, unexpected(err)
	}
	return hdr[4], payload, nil
}

func unexpected(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// attrs are the file attributes depot uses.
type attrs struct {
	flags uint32
	size  uint64
	perm  uint32
	mtime uint32
}

func (a attrs) isRegular() bool { return a.flags&attrPerm != 0 && a.perm&modeType == modeReg }
func (a attrs) isDir() bool     { return a.flags&attrPerm != 0 && a.perm&modeType == modeDir }

func (d *decoder) attrs() attrs {
	var a attrs
	a.flags = d.u32()
	if a.flags&attrSize != 0 {
		a.size = d.u64()
	}
	if a.flags&attrUIDGI != 0 {
		d.u32()
		d.u32()
	}
	if a.flags&attrPerm != 0 {
		a.perm = d.u32()
	}
	if a.flags&attrTime != 0 {
		d.u32() // atime
		a.mtime = d.u32()
	}
	if a.flags&attrExt != 0 {
		n := d.u32()
		if n > maxExtCount {
			d.fail()
			return a
		}
		for range n {
			d.bytes()
			d.bytes()
		}
	}
	return a
}

// StatusError is an SFTP status other than OK, as sent by the server.
type statusError struct {
	code uint32
	msg  string
}

func (e *statusError) Error() string {
	name := map[uint32]string{
		fxEOF: "end of file", fxNoSuchFile: "no such file", fxPermissionDenied: "permission denied",
		fxFailure: "failure", fxBadMessage: "bad message", fxNoConnection: "no connection",
		fxConnectionLost: "connection lost", fxOpUnsupported: "operation unsupported",
	}[e.code]
	if name == "" {
		name = fmt.Sprintf("status %d", e.code)
	}
	if e.msg != "" && len(e.msg) <= 200 {
		return fmt.Sprintf("sftp: %s (%q)", name, e.msg)
	}
	return "sftp: " + name
}

func isStatus(err error, code uint32) bool {
	var se *statusError
	return errors.As(err, &se) && se.code == code
}

// The parsers below take the payload after the request id.

func parseStatus(p []byte) error {
	d := &decoder{b: p}
	code := d.u32()
	if d.err != nil {
		return d.err
	}
	// Version 3 servers send a message and a language tag; some omit them.
	var msg string
	if len(d.b) > 0 {
		msg = d.str()
	}
	if d.err != nil {
		return d.err
	}
	if code == fxOK {
		return nil
	}
	return &statusError{code: code, msg: msg}
}

func parseHandle(p []byte) (string, error) {
	d := &decoder{b: p}
	h := d.bytes()
	if d.err != nil || len(h) == 0 || len(h) > maxHandle || len(d.b) != 0 {
		return "", errBadPacket
	}
	return string(h), nil
}

func parseData(p []byte, max int) ([]byte, error) {
	d := &decoder{b: p}
	data := d.bytes()
	// Some servers append an end-of-file flag; ignore trailing bytes.
	if d.err != nil || len(data) > max {
		return nil, errBadPacket
	}
	return data, nil
}

func parseAttrs(p []byte) (attrs, error) {
	d := &decoder{b: p}
	a := d.attrs()
	if d.err != nil {
		return attrs{}, d.err
	}
	return a, nil
}

type nameEntry struct {
	name  string
	attrs attrs
}

func parseName(p []byte) ([]nameEntry, error) {
	d := &decoder{b: p}
	n := d.u32()
	// Every entry takes at least 12 bytes (two empty strings and flags).
	if d.err != nil || uint64(n)*12 > uint64(len(d.b)) {
		return nil, errBadPacket
	}
	entries := make([]nameEntry, 0, n)
	for range n {
		name := d.str()
		d.bytes() // longname
		a := d.attrs()
		if d.err != nil {
			return nil, d.err
		}
		entries = append(entries, nameEntry{name: name, attrs: a})
	}
	return entries, nil
}

// parseVersion reads the server's VERSION packet (without request id).
func parseVersion(p []byte) (uint32, map[string]string, error) {
	d := &decoder{b: p}
	v := d.u32()
	ext := map[string]string{}
	for len(d.b) > 0 && d.err == nil {
		if len(ext) >= maxExtCount {
			return 0, nil, errBadPacket
		}
		name := d.str()
		data := d.str()
		ext[name] = data
	}
	if d.err != nil {
		return 0, nil, d.err
	}
	return v, ext, nil
}

// parseResponse checks the response type and parses it; used by the fuzz
// test to reach every parser.
func parseResponse(typ byte, p []byte) error {
	switch typ {
	case fxpStatus:
		err := parseStatus(p)
		if errors.Is(err, errBadPacket) {
			return err
		}
		return nil
	case fxpHandle:
		_, err := parseHandle(p)
		return err
	case fxpData:
		_, err := parseData(p, chunkSize)
		return err
	case fxpAttrs:
		_, err := parseAttrs(p)
		return err
	case fxpName:
		_, err := parseName(p)
		return err
	case fxpVersion:
		_, _, err := parseVersion(p)
		return err
	}
	return errBadPacket
}
