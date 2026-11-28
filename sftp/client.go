package sftp

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// errConnLost marks errors after which the session (or the whole SSH
// connection) is unusable; the store opens a new one on the next call.
var errConnLost = errors.New("sftp: connection lost")

// conn is one SFTP session: a channel on an SSH connection that several
// sessions may share. Requests carry ids; a dispatcher goroutine hands each
// response to the waiting request, so many requests can be in flight at
// once.
type conn struct {
	ssh  *ssh.Client
	sess *ssh.Session
	w    io.WriteCloser

	wmu sync.Mutex // serializes packet writes

	mu      sync.Mutex
	nextID  uint32
	pending map[uint32]chan response
	err     error // set once the connection is dead

	posixRename bool
	hardlink    bool
	done        chan struct{}
}

type response struct {
	typ     byte
	payload []byte // after the request id
	err     error
}

// newConn starts the sftp subsystem on an SSH client and does the version
// handshake.
func newConn(client *ssh.Client) (*conn, error) {
	sess, err := client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("sftp: open session: %w", err)
	}
	w, err := sess.StdinPipe()
	if err != nil {
		sess.Close()
		return nil, fmt.Errorf("sftp: %w", err)
	}
	r, err := sess.StdoutPipe()
	if err != nil {
		sess.Close()
		return nil, fmt.Errorf("sftp: %w", err)
	}
	if err := sess.RequestSubsystem("sftp"); err != nil {
		sess.Close()
		return nil, fmt.Errorf("sftp: start sftp subsystem: %w", err)
	}
	if _, err := w.Write(newPacket(fxpInit).u32(3).packet()); err != nil {
		sess.Close()
		return nil, fmt.Errorf("sftp: %w", err)
	}
	typ, p, err := readPacket(r)
	if err != nil {
		sess.Close()
		return nil, fmt.Errorf("sftp: version handshake: %w", err)
	}
	if typ != fxpVersion {
		sess.Close()
		return nil, fmt.Errorf("sftp: version handshake: %w", errBadPacket)
	}
	v, ext, err := parseVersion(p)
	if err != nil {
		sess.Close()
		return nil, fmt.Errorf("sftp: version handshake: %w", err)
	}
	if v < 3 {
		sess.Close()
		return nil, fmt.Errorf("sftp: server speaks SFTP version %d, need 3", v)
	}
	c := &conn{
		ssh:         client,
		sess:        sess,
		w:           w,
		pending:     map[uint32]chan response{},
		posixRename: ext["posix-rename@openssh.com"] == "1",
		hardlink:    ext["hardlink@openssh.com"] == "1",
		done:        make(chan struct{}),
	}
	go c.dispatch(r)
	return c, nil
}

// openConn is newConn with a time limit. Opening a session and the version
// handshake have no context in x/crypto/ssh, so a server that stops
// answering would block the caller (and the store's lock) for good. After d,
// openConn gives up; a session that opens later after all is closed.
func openConn(client *ssh.Client, d time.Duration) (*conn, error) {
	type result struct {
		c   *conn
		err error
	}
	ch := make(chan result, 1)
	go func() {
		c, err := newConn(client)
		ch <- result{c, err}
	}()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.c, r.err
	case <-t.C:
		go func() {
			if r := <-ch; r.c != nil {
				r.c.close()
			}
		}()
		return nil, fmt.Errorf("sftp: open session: no answer within %v", d)
	}
}

func (c *conn) dispatch(r io.Reader) {
	for {
		typ, p, err := readPacket(r)
		if err == nil && len(p) < 4 {
			err = errBadPacket
		}
		if err != nil {
			c.kill(fmt.Errorf("%w: %v", errConnLost, err))
			return
		}
		id := binary.BigEndian.Uint32(p)
		c.mu.Lock()
		ch, ok := c.pending[id]
		delete(c.pending, id)
		c.mu.Unlock()
		if ok {
			ch <- response{typ: typ, payload: p[4:]}
		}
		// Responses to abandoned requests (canceled contexts) are dropped.
	}
}

// kill marks the session dead, fails every waiting request and closes the
// session's channel. The SSH connection is the pool's to close.
func (c *conn) kill(err error) {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return
	}
	c.err = err
	pending := c.pending
	c.pending = nil
	c.mu.Unlock()
	for _, ch := range pending {
		ch <- response{err: err}
	}
	close(c.done)
	c.sess.Close()
}

func (c *conn) dead() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err != nil
}

func (c *conn) close() { c.kill(fmt.Errorf("%w: closed", errConnLost)) }

// load is the number of requests in flight, for picking the least busy
// session.
func (c *conn) load() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pending)
}

// call is a request in flight.
type call struct {
	id uint32
	ch chan response
}

// start sends a request built by e (whose id is filled in here).
func (c *conn) start(typ byte, build func(e *encoder)) (call, error) {
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return call{}, err
	}
	c.nextID++
	id := c.nextID
	ch := make(chan response, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	e := newPacket(typ).u32(id)
	if build != nil {
		build(e)
	}
	c.wmu.Lock()
	_, err := c.w.Write(e.packet())
	c.wmu.Unlock()
	if err != nil {
		c.kill(fmt.Errorf("%w: %v", errConnLost, err))
		return call{}, c.errOr(err)
	}
	return call{id: id, ch: ch}, nil
}

func (c *conn) errOr(err error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	return err
}

// wait returns the response to a call, or ctx's error. On cancellation
// the response is dropped when it arrives.
func (c *conn) wait(ctx context.Context, cl call) (response, error) {
	select {
	case r := <-cl.ch:
		return r, r.err
	case <-ctx.Done():
		c.abandon(cl)
		return response{}, ctx.Err()
	}
}

func (c *conn) abandon(cl call) {
	c.mu.Lock()
	if c.pending != nil {
		delete(c.pending, cl.id)
	}
	c.mu.Unlock()
}

func (c *conn) do(ctx context.Context, typ byte, build func(e *encoder)) (response, error) {
	if err := ctx.Err(); err != nil {
		return response{}, err
	}
	cl, err := c.start(typ, build)
	if err != nil {
		return response{}, err
	}
	return c.wait(ctx, cl)
}

// status sends a request whose answer is a status.
func (c *conn) status(ctx context.Context, typ byte, build func(e *encoder)) error {
	r, err := c.do(ctx, typ, build)
	if err != nil {
		return err
	}
	return expectStatus(r)
}

func expectStatus(r response) error {
	if r.typ != fxpStatus {
		return fmt.Errorf("%w: unexpected response type %d", errBadPacket, r.typ)
	}
	return parseStatus(r.payload)
}

func (c *conn) handle(ctx context.Context, typ byte, build func(e *encoder)) (string, error) {
	r, err := c.do(ctx, typ, build)
	if err != nil {
		return "", err
	}
	switch r.typ {
	case fxpHandle:
		return parseHandle(r.payload)
	case fxpStatus:
		if err := parseStatus(r.payload); err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("%w: unexpected response type %d", errBadPacket, r.typ)
}

func (c *conn) open(ctx context.Context, p string, flags uint32) (string, error) {
	return c.handle(ctx, fxpOpen, func(e *encoder) {
		e.str(p).u32(flags)
		if flags&fxfCreat != 0 {
			e.u32(attrPerm).u32(0o644)
		} else {
			e.u32(0)
		}
	})
}

func (c *conn) closeHandle(ctx context.Context, h string) error {
	return c.status(ctx, fxpClose, func(e *encoder) { e.str(h) })
}

func (c *conn) statAttrs(ctx context.Context, typ byte, arg string) (attrs, error) {
	r, err := c.do(ctx, typ, func(e *encoder) { e.str(arg) })
	if err != nil {
		return attrs{}, err
	}
	switch r.typ {
	case fxpAttrs:
		return parseAttrs(r.payload)
	case fxpStatus:
		if err := parseStatus(r.payload); err != nil {
			return attrs{}, err
		}
	}
	return attrs{}, fmt.Errorf("%w: unexpected response type %d", errBadPacket, r.typ)
}

func (c *conn) stat(ctx context.Context, p string) (attrs, error) {
	return c.statAttrs(ctx, fxpStat, p)
}

func (c *conn) lstat(ctx context.Context, p string) (attrs, error) {
	return c.statAttrs(ctx, fxpLstat, p)
}

func (c *conn) fstat(ctx context.Context, h string) (attrs, error) {
	return c.statAttrs(ctx, fxpFstat, h)
}

func (c *conn) mkdir(ctx context.Context, p string) error {
	return c.status(ctx, fxpMkdir, func(e *encoder) { e.str(p).u32(attrPerm).u32(0o755) })
}

func (c *conn) rmdir(ctx context.Context, p string) error {
	return c.status(ctx, fxpRmdir, func(e *encoder) { e.str(p) })
}

func (c *conn) remove(ctx context.Context, p string) error {
	return c.status(ctx, fxpRemove, func(e *encoder) { e.str(p) })
}

// rename is SFTP v3 rename, which fails if newPath exists.
func (c *conn) rename(ctx context.Context, oldPath, newPath string) error {
	return c.status(ctx, fxpRename, func(e *encoder) { e.str(oldPath).str(newPath) })
}

// posixRenameTo replaces newPath atomically (OpenSSH extension).
func (c *conn) posixRenameTo(ctx context.Context, oldPath, newPath string) error {
	return c.status(ctx, fxpExtended, func(e *encoder) {
		e.str("posix-rename@openssh.com").str(oldPath).str(newPath)
	})
}

// hardlinkTo makes newPath a hard link to oldPath (OpenSSH extension). Like
// link(2) it fails if newPath exists.
func (c *conn) hardlinkTo(ctx context.Context, oldPath, newPath string) error {
	return c.status(ctx, fxpExtended, func(e *encoder) {
		e.str("hardlink@openssh.com").str(oldPath).str(newPath)
	})
}

// readDir returns all entries of a directory except "." and "..".
func (c *conn) readDir(ctx context.Context, p string) ([]nameEntry, error) {
	h, err := c.handle(ctx, fxpOpendir, func(e *encoder) { e.str(p) })
	if err != nil {
		return nil, err
	}
	defer c.closeHandle(context.WithoutCancel(ctx), h)
	var all []nameEntry
	for {
		r, err := c.do(ctx, fxpReaddir, func(e *encoder) { e.str(h) })
		if err != nil {
			return nil, err
		}
		switch r.typ {
		case fxpName:
			entries, err := parseName(r.payload)
			if err != nil {
				return nil, err
			}
			for _, en := range entries {
				if en.name != "." && en.name != ".." {
					all = append(all, en)
				}
			}
		case fxpStatus:
			err := parseStatus(r.payload)
			if isStatus(err, fxEOF) {
				return all, nil
			}
			if err == nil {
				err = fmt.Errorf("%w: OK status to READDIR", errBadPacket)
			}
			return nil, err
		default:
			return nil, fmt.Errorf("%w: unexpected response type %d", errBadPacket, r.typ)
		}
	}
}

// writeAll writes everything from r to the open handle h, keeping up to
// window write requests in flight. It returns the number of bytes written.
func (c *conn) writeAll(ctx context.Context, h string, r io.Reader) (int64, error) {
	const window = 64
	var (
		off      int64
		inflight []call
		buf      = make([]byte, chunkSize)
	)
	waitOne := func() error {
		cl := inflight[0]
		inflight = inflight[1:]
		resp, err := c.wait(ctx, cl)
		if err != nil {
			return err
		}
		return expectStatus(resp)
	}
	fail := func(err error) (int64, error) {
		for _, cl := range inflight {
			c.abandon(cl)
		}
		return off, err
	}
	for {
		n, rerr := io.ReadFull(r, buf)
		if n > 0 {
			if err := ctx.Err(); err != nil {
				return fail(err)
			}
			data := buf[:n]
			cl, err := c.start(fxpWrite, func(e *encoder) { e.str(h).u64(uint64(off)).bytes(data) })
			if err != nil {
				return fail(err)
			}
			inflight = append(inflight, cl)
			off += int64(n)
			if len(inflight) >= window {
				if err := waitOne(); err != nil {
					return fail(err)
				}
			}
		}
		if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
			break
		}
		if rerr != nil {
			return fail(rerr)
		}
	}
	for len(inflight) > 0 {
		if err := waitOne(); err != nil {
			return fail(err)
		}
	}
	return off, nil
}

// fileReader reads [off, end) of an open handle with up to window read
// requests in flight, in order.
type fileReader struct {
	ctx      context.Context
	c        *conn
	h        string
	next     int64 // offset of the next request to send
	end      int64
	inflight []readCall
	buf      []byte
	err      error
}

type readCall struct {
	call
	off int64
	n   int
}

const readWindow = 16

func (f *fileReader) fill() {
	for len(f.inflight) < readWindow && f.next < f.end {
		n := int(min(int64(chunkSize), f.end-f.next))
		off := f.next
		cl, err := f.c.start(fxpRead, func(e *encoder) { e.str(f.h).u64(uint64(off)).u32(uint32(n)) })
		if err != nil {
			f.err = err
			return
		}
		f.inflight = append(f.inflight, readCall{call: cl, off: off, n: n})
		f.next += int64(n)
	}
}

func (f *fileReader) Read(p []byte) (int, error) {
	for len(f.buf) == 0 {
		if f.err != nil {
			return 0, f.err
		}
		if len(f.inflight) == 0 && f.next >= f.end {
			f.err = io.EOF
			return 0, io.EOF
		}
		f.fill()
		if f.err != nil {
			return 0, f.err
		}
		rc := f.inflight[0]
		f.inflight = f.inflight[1:]
		resp, err := f.c.wait(f.ctx, rc.call)
		if err != nil {
			f.err = err
			return 0, err
		}
		switch resp.typ {
		case fxpData:
			data, err := parseData(resp.payload, rc.n)
			if err != nil {
				f.err = err
				return 0, err
			}
			if len(data) < rc.n {
				// A short read: ask for the rest before anything later.
				off, n := rc.off+int64(len(data)), rc.n-len(data)
				cl, err := f.c.start(fxpRead, func(e *encoder) { e.str(f.h).u64(uint64(off)).u32(uint32(n)) })
				if err != nil {
					f.err = err
					return 0, err
				}
				f.inflight = append([]readCall{{call: cl, off: off, n: n}}, f.inflight...)
			}
			f.buf = data
		case fxpStatus:
			err := parseStatus(resp.payload)
			if isStatus(err, fxEOF) {
				err = io.ErrUnexpectedEOF // the file is shorter than its size said
			} else if err == nil {
				err = fmt.Errorf("%w: OK status to READ", errBadPacket)
			}
			f.err = err
			return 0, err
		default:
			f.err = fmt.Errorf("%w: unexpected response type %d", errBadPacket, resp.typ)
			return 0, f.err
		}
	}
	n := copy(p, f.buf)
	f.buf = f.buf[n:]
	return n, nil
}

func (f *fileReader) Close() error {
	for _, rc := range f.inflight {
		f.c.abandon(rc.call)
	}
	f.inflight = nil
	if f.err == nil {
		f.err = errors.New("sftp: read after close")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(f.ctx), closeTimeout)
	defer cancel()
	return f.c.closeHandle(ctx, f.h)
}
