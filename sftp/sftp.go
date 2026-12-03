// Package sftp is a depot.Store on an SFTP server: OpenSSH or a compatible
// server, such as a NAS or a hosted storage service.
//
// It has its own small SFTP version 3 client on golang.org/x/crypto/ssh,
// with only the operations depot needs. The server's host key must be
// configured: there is no way to accept any key.
//
// Blobs are files below Config.Root: the name "a/b/c" is the file
// Root/a/b/c. Put writes a temporary file next to the target (named with
// depot.ReservedPrefix) and renames it into place. Where the server offers
// the posix-rename@openssh.com extension (OpenSSH and most servers built on it)
// the rename replaces the old file atomically; elsewhere Put removes the
// old file first, so for a moment the name is missing (never half-written).
// PutNew must never replace an existing file. Where the server offers the
// hardlink@openssh.com extension (OpenSSH), PutNew links the temporary file
// to the target, which fails if the target exists, and then removes the
// temporary name. Elsewhere it uses the plain SFTP rename, which the
// protocol says refuses an existing target; a server that implements it as
// POSIX rename(2) would overwrite instead, so PutNew is only a safe lock on
// such servers if they offer the extension. Delete removes directories
// that became empty, up to Root.
//
// As with package local, "a" and "a/b" cannot both exist, and ContentType
// and Metadata are checked but not kept. A crashed Put can leave its
// temporary file behind; RemoveTemp (depot.TempCleaner) deletes old ones.
//
// The store keeps one SSH connection, opened by New, with Config.Sessions
// SFTP sessions on it, and gives each operation the least busy session.
// When the connection breaks, the next call dials a new one with all its
// sessions; a single session that ends is replaced on the same connection.
// Close the store when done.
package sftp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"path"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ownlabs-dev/depot"
	"github.com/ownlabs-dev/depot/internal/blobio"
)

// Config says where and how to connect. Password, PrivateKey and
// PrivateKeyPassphrase are secret; String and GoString redact them.
type Config struct {
	// Addr is host:port, or just a host for port 22. Hosted storage
	// sometimes uses another port, such as "backup.example.com:23".
	Addr string
	// User is the SSH user name.
	User string
	// Password for password authentication (also answered to
	// keyboard-interactive prompts). Optional if PrivateKey is set.
	Password string
	// PrivateKey is a PEM or OpenSSH private key for public key
	// authentication, encrypted with PrivateKeyPassphrase if that is set.
	PrivateKey           []byte
	PrivateKeyPassphrase string
	// HostKeys are the server's public host keys, at least one, in
	// authorized_keys format ("ssh-ed25519 AAAA…") or as lines from
	// known_hosts or ssh-keyscan ("host ssh-ed25519 AAAA…"). The server
	// must present one of them; only their key types are offered in the
	// handshake.
	HostKeys []string
	// Root is the directory on the server that holds the blobs, absolute
	// or relative to the login directory. Empty means the login
	// directory. It must exist, and be at most depot.MaxPrefixLength
	// bytes long.
	Root string
	// Timeout limits connecting, the SSH handshake and opening each SFTP
	// session (also when a session is replaced later). Zero means 30
	// seconds.
	Timeout time.Duration
	// Sessions is the number of SFTP sessions (channels on the one SSH
	// connection) that operations are spread over, at most MaxSessions.
	// Zero means DefaultSessions. If the server allows fewer per
	// connection, the store uses as many as it gets.
	Sessions int
}

// DefaultSessions is the number of SFTP sessions when Config.Sessions is
// zero, and MaxSessions the largest number allowed.
const (
	DefaultSessions = 4
	MaxSessions     = 64
)

const redacted = "REDACTED"

// String describes the config without secrets.
func (c Config) String() string {
	set := func(b bool) string {
		if b {
			return redacted
		}
		return `""`
	}
	return fmt.Sprintf("sftp.Config{Addr:%q, User:%q, Password:%s, PrivateKey:%s, PrivateKeyPassphrase:%s, HostKeys:%d, Root:%q, Timeout:%v, Sessions:%d}",
		c.Addr, c.User, set(c.Password != ""), set(len(c.PrivateKey) > 0), set(c.PrivateKeyPassphrase != ""),
		len(c.HostKeys), c.Root, c.Timeout, c.Sessions)
}

// GoString is String, so %#v redacts as well.
func (c Config) GoString() string { return c.String() }

// closeTimeout limits cleanup work (closing handles, removing temporary
// files) that runs after the caller's context was canceled.
const closeTimeout = 10 * time.Second

// Store is a depot.Store on an SFTP server.
type Store struct {
	addr     string
	user     string
	root     string
	sshCfg   *ssh.ClientConfig
	dialTO   time.Duration
	sessions int

	mu     sync.Mutex
	p      *pool
	closed bool

	// noPosixRename makes Put use the fallback for servers without the
	// posix-rename extension, and noHardlink makes PutNew use the plain
	// rename instead of hardlink. For tests.
	noPosixRename bool
	noHardlink    bool
}

var (
	_ depot.Store       = (*Store)(nil)
	_ depot.TempCleaner = (*Store)(nil)
)

// String describes the store without credentials.
func (s *Store) String() string {
	return fmt.Sprintf("sftp.Store{%s@%s:%q}", s.user, s.addr, s.root)
}

// New checks cfg, connects and checks that Root is a directory.
func New(ctx context.Context, cfg Config) (*Store, error) {
	s, err := newStore(cfg)
	if err != nil {
		return nil, err
	}
	c, err := s.conn(ctx)
	if err != nil {
		return nil, err
	}
	if s.root != "." {
		a, err := c.stat(ctx, s.root)
		if err != nil {
			s.Close()
			return nil, fmt.Errorf("sftp: root %q: %w", s.root, err)
		}
		if !a.isDir() {
			s.Close()
			return nil, fmt.Errorf("sftp: root %q is not a directory", s.root)
		}
	}
	return s, nil
}

func newStore(cfg Config) (*Store, error) {
	addr := cfg.Addr
	if addr == "" {
		return nil, errors.New("sftp: Addr is required")
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(strings.Trim(addr, "[]"), "22")
	}
	if cfg.User == "" {
		return nil, errors.New("sftp: User is required")
	}
	keys, algos, err := parseHostKeys(cfg.HostKeys)
	if err != nil {
		return nil, err
	}
	var auth []ssh.AuthMethod
	if len(cfg.PrivateKey) > 0 {
		var signer ssh.Signer
		if cfg.PrivateKeyPassphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase(cfg.PrivateKey, []byte(cfg.PrivateKeyPassphrase))
		} else {
			signer, err = ssh.ParsePrivateKey(cfg.PrivateKey)
		}
		if err != nil {
			// The parser's message does not contain key material.
			return nil, fmt.Errorf("sftp: PrivateKey: %w", err)
		}
		auth = append(auth, ssh.PublicKeys(signer))
	}
	if cfg.Password != "" {
		pw := cfg.Password
		auth = append(auth, ssh.Password(pw), ssh.KeyboardInteractive(
			func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range answers {
					answers[i] = pw
				}
				return answers, nil
			}))
	}
	if len(auth) == 0 {
		return nil, errors.New("sftp: Password or PrivateKey is required")
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if len(cfg.Root) > depot.MaxPrefixLength {
		return nil, fmt.Errorf("sftp: Root longer than %d bytes", depot.MaxPrefixLength)
	}
	sessions := cfg.Sessions
	if sessions == 0 {
		sessions = DefaultSessions
	}
	if sessions < 0 || sessions > MaxSessions {
		return nil, fmt.Errorf("sftp: Sessions %d not between 1 and %d", cfg.Sessions, MaxSessions)
	}
	root := path.Clean(cfg.Root)
	if cfg.Root == "" {
		root = "."
	}
	return &Store{
		addr: addr,
		user: cfg.User,
		root: root,
		sshCfg: &ssh.ClientConfig{
			User:              cfg.User,
			Auth:              auth,
			HostKeyCallback:   hostKeyCallback(keys),
			HostKeyAlgorithms: algos,
			Timeout:           timeout,
		},
		dialTO:   timeout,
		sessions: sessions,
	}, nil
}

// parseHostKeys reads the configured host keys and returns them with the
// host key algorithms to offer.
func parseHostKeys(lines []string) ([]ssh.PublicKey, []string, error) {
	if len(lines) == 0 {
		return nil, nil, errors.New("sftp: HostKeys is required: the server's host key must be known (ssh-keyscan)")
	}
	var keys []ssh.PublicKey
	var algos []string
	seen := map[string]bool{}
	add := func(a string) {
		if !seen[a] {
			seen[a] = true
			algos = append(algos, a)
		}
	}
	for i, line := range lines {
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			// known_hosts and ssh-keyscan lines start with the host.
			var kerr error
			_, _, key, _, _, kerr = ssh.ParseKnownHosts([]byte(line))
			if kerr != nil {
				return nil, nil, fmt.Errorf("sftp: HostKeys[%d]: not a public key line", i)
			}
		}
		keys = append(keys, key)
		switch key.Type() {
		case ssh.KeyAlgoRSA:
			add(ssh.KeyAlgoRSASHA512)
			add(ssh.KeyAlgoRSASHA256)
		default:
			add(key.Type())
		}
	}
	return keys, algos, nil
}

func hostKeyCallback(keys []ssh.PublicKey) ssh.HostKeyCallback {
	return func(_ string, _ net.Addr, got ssh.PublicKey) error {
		for _, k := range keys {
			if bytes.Equal(k.Marshal(), got.Marshal()) {
				return nil
			}
		}
		return fmt.Errorf("sftp: host key %s %s is not one of the configured HostKeys", got.Type(), ssh.FingerprintSHA256(got))
	}
}

// Close closes the connection. The store must not be used afterwards.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.p != nil {
		s.p.close()
		s.p = nil
	}
	return nil
}

// conn returns the least busy live session, dialing a new connection
// with all its sessions if the old one broke.
func (s *Store) conn(ctx context.Context) (*conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("sftp: store is closed")
	}
	if s.p != nil && s.p.alive() {
		if c, err := s.p.pick(); err == nil {
			return c, nil
		}
		// The connection may have died just now: start over.
	}
	if s.p != nil {
		s.p.close()
		s.p = nil
	}
	p, err := s.dial(ctx)
	if err != nil {
		return nil, err
	}
	s.p = p
	return p.pick()
}

func (s *Store) dial(ctx context.Context) (*pool, error) {
	ctx, cancel := context.WithTimeout(ctx, s.dialTO)
	defer cancel()
	var d net.Dialer
	nc, err := d.DialContext(ctx, "tcp", s.addr)
	if err != nil {
		return nil, fmt.Errorf("sftp: connect: %w", err)
	}
	// The handshake has no context; a deadline (and closing on cancel)
	// stands in for it.
	if dl, ok := ctx.Deadline(); ok {
		nc.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { nc.Close() })
	sc, chans, reqs, err := ssh.NewClientConn(nc, s.addr, s.sshCfg)
	if !stop() {
		if err == nil {
			sc.Close()
		}
		nc.Close()
		return nil, fmt.Errorf("sftp: connect: %w", context.Cause(ctx))
	}
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("sftp: ssh handshake: %w", err)
	}
	nc.SetDeadline(time.Time{})
	client := ssh.NewClient(sc, chans, reqs)
	p, err := newPool(client, s.sessions, s.dialTO)
	if err != nil {
		client.Close()
		return nil, err
	}
	return p, nil
}

// retry runs fn on a connection, and once more on a new connection if the
// old one turned out to be dead. Only for operations that can be repeated.
func (s *Store) retry(ctx context.Context, fn func(c *conn) error) error {
	c, err := s.conn(ctx)
	if err != nil {
		return err
	}
	err = fn(c)
	if err != nil && errors.Is(err, errConnLost) && ctx.Err() == nil {
		s.forget(c)
		if c, err2 := s.conn(ctx); err2 == nil {
			return fn(c)
		}
	}
	return err
}

// forget is called when an operation on c found its session gone. If the
// whole SSH connection is gone, the pool is dropped, so the next call dials
// anew: noticing the loss takes each session (and the pool) a moment, and
// until then conn could hand out another dying session. If only this
// session died, pick replaces it.
func (s *Store) forget(c *conn) {
	if _, _, err := c.ssh.SendRequest("keepalive@openssh.com", true, nil); err == nil {
		return // the connection is fine
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.p != nil && s.p.ssh == c.ssh {
		s.p.close()
		s.p = nil
	}
}

func (s *Store) path(name string) string { return path.Join(s.root, name) }

func check(ctx context.Context, name string) error {
	if err := depot.ValidName(name); err != nil {
		return err
	}
	return ctx.Err()
}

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
		return fmt.Errorf("sftp: invalid size %d", size)
	}
	c, err := s.conn(ctx)
	if err != nil {
		return err
	}
	target := s.path(name)
	if exclusive {
		// Fail early without writing; the rename below decides for real.
		if _, err := c.lstat(ctx, target); err == nil {
			return fmt.Errorf("sftp: %q: %w", name, depot.ErrExists)
		} else if !isStatus(err, fxNoSuchFile) {
			return wrap("put", name, err)
		}
	}
	tmp, h, err := s.createTemp(ctx, c, path.Dir(target))
	if err != nil {
		return wrap("put", name, err)
	}
	cleanup := func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
		defer cancel()
		if h != "" {
			c.closeHandle(cctx, h)
		}
		c.remove(cctx, tmp)
	}
	defer func() {
		if err != nil {
			cleanup()
		}
	}()
	if _, err := c.writeAll(ctx, h, blobio.WithContext(ctx, blobio.Exact(r, size))); err != nil {
		return wrap("write", name, err)
	}
	err = c.closeHandle(ctx, h)
	h = ""
	if err != nil {
		return wrap("write", name, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if exclusive {
		return s.putNew(ctx, c, name, tmp, target)
	}
	if c.posixRename && !s.noPosixRename {
		if err := c.posixRenameTo(ctx, tmp, target); err != nil {
			return wrap("put", name, err)
		}
		return nil
	}
	// Without posix-rename: rename, and if the target is in the way,
	// remove it and try again. Other writers of the same name may get in
	// between, so this takes as many rounds as there are writers.
	for range 100 {
		err = c.rename(ctx, tmp, target)
		if err == nil {
			return nil
		}
		if errors.Is(err, errConnLost) || ctx.Err() != nil {
			break
		}
		if rerr := c.remove(ctx, target); rerr != nil && !isStatus(rerr, fxNoSuchFile) {
			break
		}
	}
	return wrap("put", name, err)
}

// putNew moves the written temporary file tmp to target, unless target
// exists. A plain SFTP v3 rename must refuse an existing target, but a
// server that implements it with POSIX rename(2) overwrites instead. So
// where the server offers hardlink@openssh.com, which fails on an existing
// target like link(2) on every server, the temporary file is linked to the
// target and then removed. The plain rename is the fallback for servers
// without the extension, or whose file system has no hard links.
func (s *Store) putNew(ctx context.Context, c *conn, name, tmp, target string) error {
	exists := func(err error) error {
		if _, serr := c.lstat(ctx, target); serr == nil {
			return fmt.Errorf("sftp: %q: %w", name, depot.ErrExists)
		}
		return wrap("put", name, err)
	}
	if c.hardlink && !s.noHardlink {
		err := c.hardlinkTo(ctx, tmp, target)
		if err == nil {
			// The blob is stored. If removing the temporary name fails,
			// it is left behind like after a crash (List ignores it).
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
			c.remove(cctx, tmp)
			cancel()
			return nil
		}
		var se *statusError
		if !errors.As(err, &se) || ctx.Err() != nil {
			return wrap("put", name, err)
		}
		if err := exists(err); errors.Is(err, depot.ErrExists) {
			return err
		}
		// The link failed with the target free: no hard links on this
		// file system. The rename decides.
	}
	if err := c.rename(ctx, tmp, target); err != nil {
		return exists(err)
	}
	return nil
}

// createTemp opens a new temporary file in dir for writing, creating dir
// as needed. A concurrent Delete may remove a directory that just became
// empty, so a missing directory is retried a few times.
func (s *Store) createTemp(ctx context.Context, c *conn, dir string) (string, string, error) {
	var b [12]byte
	rand.Read(b[:])
	tmp := path.Join(dir, depot.ReservedPrefix+"tmp-"+hex.EncodeToString(b[:]))
	var err error
	for range 10 {
		var h string
		h, err = c.open(ctx, tmp, fxfWrite|fxfCreat|fxfExcl)
		if err == nil {
			return tmp, h, nil
		}
		if !isStatus(err, fxNoSuchFile) {
			return "", "", err
		}
		if err = s.mkdirAll(ctx, c, dir); err != nil {
			return "", "", err
		}
	}
	return "", "", err
}

// mkdirAll creates dir and its parents below the root.
func (s *Store) mkdirAll(ctx context.Context, c *conn, dir string) error {
	if dir == s.root || dir == "." || dir == "/" {
		return nil
	}
	err := c.mkdir(ctx, dir)
	if err == nil {
		return nil
	}
	if errors.Is(err, errConnLost) || ctx.Err() != nil {
		return err
	}
	if a, serr := c.stat(ctx, dir); serr == nil {
		if a.isDir() {
			return nil // exists already, maybe made by another writer
		}
		return fmt.Errorf("%s is not a directory: %w", dir, err)
	}
	if err := s.mkdirAll(ctx, c, path.Dir(dir)); err != nil {
		return err
	}
	if err := c.mkdir(ctx, dir); err != nil {
		if a, serr := c.stat(ctx, dir); serr == nil && a.isDir() {
			return nil
		}
		return err
	}
	return nil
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
		return nil, fmt.Errorf("sftp: negative offset %d", offset)
	}
	var rc io.ReadCloser
	err := s.retry(ctx, func(c *conn) error {
		h, err := c.open(ctx, s.path(name), fxfRead)
		if err != nil {
			return err
		}
		a, err := c.fstat(ctx, h)
		if err == nil && !a.isRegular() {
			err = &statusError{code: fxNoSuchFile}
		}
		if err == nil && a.flags&attrSize == 0 {
			err = fmt.Errorf("%w: no size in attributes", errBadPacket)
		}
		if err != nil {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
			c.closeHandle(cctx, h)
			cancel()
			return err
		}
		off, n, _ := blobio.Range(int64(a.size), offset, length)
		rc = &fileReader{ctx: ctx, c: c, h: h, next: off, end: off + n}
		return nil
	})
	if err != nil {
		return nil, wrap("get", name, err)
	}
	return &blobio.ReadCloser{Reader: blobio.WithContext(ctx, rc), CloseFunc: rc.Close}, nil
}

// Stat implements depot.Store.
func (s *Store) Stat(ctx context.Context, name string) (depot.Info, error) {
	if err := check(ctx, name); err != nil {
		return depot.Info{}, err
	}
	var a attrs
	err := s.retry(ctx, func(c *conn) (err error) {
		a, err = c.stat(ctx, s.path(name))
		return err
	})
	if err == nil && !a.isRegular() {
		err = &statusError{code: fxNoSuchFile}
	}
	if err != nil {
		return depot.Info{}, wrap("stat", name, err)
	}
	return info(name, a), nil
}

func info(name string, a attrs) depot.Info {
	return depot.Info{Name: name, Size: int64(a.size), ModTime: time.Unix(int64(a.mtime), 0)}
}

// List implements depot.Store.
func (s *Store) List(ctx context.Context, prefix string, fn func(depot.Info) error) error {
	if err := depot.ValidPrefix(prefix); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	start := ""
	if i := strings.LastIndexByte(prefix, '/'); i >= 0 {
		start = prefix[:i]
	}
	c, err := s.conn(ctx)
	if err != nil {
		return err
	}
	return s.walk(ctx, c, start, prefix, fn, true)
}

// walk lists dir (a name relative to the root, "" for the root) and the
// directories below it that can hold names with the prefix.
func (s *Store) walk(ctx context.Context, c *conn, dir, prefix string, fn func(depot.Info) error, top bool) error {
	entries, err := c.readDir(ctx, path.Join(s.root, dir))
	if err != nil {
		if isStatus(err, fxNoSuchFile) || (top && isStatus(err, fxFailure)) {
			// Missing, removed meanwhile, or (for the start) a file.
			return nil
		}
		return fmt.Errorf("sftp: list %q: %w", dir, err)
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if strings.HasPrefix(e.name, depot.ReservedPrefix) || strings.Contains(e.name, "/") {
			continue
		}
		p := e.name
		if dir != "" {
			p = dir + "/" + e.name
		}
		a := e.attrs
		if a.flags&attrPerm == 0 {
			// The server left out the type: ask.
			if a, err = c.lstat(ctx, path.Join(s.root, p)); err != nil {
				continue
			}
		}
		switch {
		case a.isDir():
			if strings.HasPrefix(p+"/", prefix) || strings.HasPrefix(prefix, p+"/") {
				if err := s.walk(ctx, c, p, prefix, fn, false); err != nil {
					return err
				}
			}
		case a.isRegular():
			if strings.HasPrefix(p, prefix) && depot.ValidName(p) == nil {
				if err := fn(info(p, a)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// RemoveTemp implements depot.TempCleaner: it deletes temporary files
// older than age that a crashed Put left behind, and directories that
// became empty. The age is measured against the server's modification
// times with the local clock, so leave room for clock skew.
func (s *Store) RemoveTemp(ctx context.Context, age time.Duration) (int, error) {
	if age <= 0 {
		return 0, fmt.Errorf("sftp: RemoveTemp: age %v is not positive", age)
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	c, err := s.conn(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	_, err = s.removeTemp(ctx, c, "", time.Now().Add(-age), &n)
	return n, err
}

// removeTemp deletes old temporary files in dir (a name relative to the
// root, "" for the root) and below, and dir itself if that leaves it
// empty, which it reports.
func (s *Store) removeTemp(ctx context.Context, c *conn, dir string, cutoff time.Time, n *int) (bool, error) {
	entries, err := c.readDir(ctx, path.Join(s.root, dir))
	if err != nil {
		if dir != "" && isStatus(err, fxNoSuchFile) {
			return false, nil // removed meanwhile
		}
		return false, fmt.Errorf("sftp: RemoveTemp %q: %w", dir, err)
	}
	removed := false
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if strings.Contains(e.name, "/") {
			continue
		}
		p := path.Join(dir, e.name)
		a := e.attrs
		if a.flags&attrPerm == 0 {
			// The server left out the type: ask.
			if a, err = c.lstat(ctx, path.Join(s.root, p)); err != nil {
				continue
			}
		}
		temp := strings.HasPrefix(e.name, depot.ReservedPrefix)
		switch {
		case a.isDir() && !temp:
			// READDIR may describe what a symbolic link points to: make
			// sure this is a directory below the root, not a way out.
			if la, err := c.lstat(ctx, path.Join(s.root, p)); err != nil || !la.isDir() {
				continue
			}
			emptied, err := s.removeTemp(ctx, c, p, cutoff, n)
			if err != nil {
				return false, err
			}
			removed = removed || emptied
		case a.isRegular() && temp && a.flags&attrTime != 0 && time.Unix(int64(a.mtime), 0).Before(cutoff):
			if err := c.remove(ctx, path.Join(s.root, p)); err != nil {
				if isStatus(err, fxNoSuchFile) {
					continue
				}
				return false, fmt.Errorf("sftp: RemoveTemp %q: %w", p, err)
			}
			*n++
			removed = true
		}
	}
	// Like Delete, remove a directory that this left empty; rmdir fails
	// if it is not.
	if removed && dir != "" {
		return c.rmdir(ctx, path.Join(s.root, dir)) == nil, nil
	}
	return false, nil
}

// Delete implements depot.Store.
func (s *Store) Delete(ctx context.Context, name string) error {
	if err := check(ctx, name); err != nil {
		return err
	}
	err := s.retry(ctx, func(c *conn) error {
		a, err := c.lstat(ctx, s.path(name))
		if isStatus(err, fxNoSuchFile) {
			return nil
		}
		if err != nil {
			return err
		}
		if a.isDir() {
			return nil // no blob of that name
		}
		if err := c.remove(ctx, s.path(name)); err != nil && !isStatus(err, fxNoSuchFile) {
			return err
		}
		// Remove directories that became empty, up to the root. Removing
		// a directory that is not empty fails, which ends the loop.
		for d := path.Dir(name); d != "."; d = path.Dir(d) {
			if c.rmdir(ctx, s.path(d)) != nil {
				break
			}
		}
		return nil
	})
	if err != nil {
		return wrap("delete", name, err)
	}
	return nil
}

// wrap turns protocol errors into depot errors where they mean the same.
func wrap(op, name string, err error) error {
	if errors.Is(err, depot.ErrSize) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if isStatus(err, fxNoSuchFile) {
		return fmt.Errorf("sftp: %s %q: %w", op, name, depot.ErrNotFound)
	}
	return fmt.Errorf("sftp: %s %q: %w", op, name, err)
}
