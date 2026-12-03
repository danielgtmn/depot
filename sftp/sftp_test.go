package sftp

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"os"
	"path"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ownlabs-dev/depot"
	"github.com/ownlabs-dev/depot/storetest"
)

// testConfig reads the SFTP server from the environment, as printed by
// scripts/test-services.sh, and skips the test if there is none.
func testConfig(t testing.TB) Config {
	t.Helper()
	addr := os.Getenv("DEPOT_TEST_SFTP_ADDR")
	if addr == "" {
		t.Skip("no SFTP server: run `eval \"$(scripts/test-services.sh start)\"` (make test-services)")
	}
	key, err := os.ReadFile(os.Getenv("DEPOT_TEST_SFTP_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	return Config{
		Addr:       addr,
		User:       os.Getenv("DEPOT_TEST_SFTP_USER"),
		PrivateKey: key,
		HostKeys:   []string{os.Getenv("DEPOT_TEST_SFTP_HOSTKEY")},
		Root:       os.Getenv("DEPOT_TEST_SFTP_ROOT"),
	}
}

// newTestStore returns a store in a new, empty directory below the
// configured root, removed again when the test ends.
func newTestStore(t testing.TB, cfg Config) *Store {
	t.Helper()
	ctx := context.Background()
	base, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var b [6]byte
	rand.Read(b[:])
	sub := path.Join(base.root, "test-"+hex.EncodeToString(b[:]))
	c, err := base.conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.mkdir(ctx, sub); err != nil {
		t.Fatal(err)
	}
	cfg.Root = sub
	s, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.Close()
		c, err := base.conn(ctx)
		if err == nil {
			err = removeAll(ctx, c, sub)
		}
		if err != nil {
			t.Errorf("cleanup %s: %v", sub, err)
		}
		base.Close()
	})
	return s
}

// removeAll removes a directory tree on the server. Temporary files left
// behind are an error: Put must clean up after itself.
func removeAll(ctx context.Context, c *conn, dir string) error {
	entries, err := c.readDir(ctx, dir)
	if err != nil {
		return err
	}
	var leftover []string
	for _, e := range entries {
		p := path.Join(dir, e.name)
		if strings.HasPrefix(e.name, depot.ReservedPrefix) {
			leftover = append(leftover, p)
		}
		if e.attrs.isDir() {
			if err := removeAll(ctx, c, p); err != nil {
				return err
			}
		} else if err := c.remove(ctx, p); err != nil {
			return err
		}
	}
	if err := c.rmdir(ctx, dir); err != nil {
		return err
	}
	if len(leftover) > 0 {
		return fmt.Errorf("temporary files left behind: %q", leftover)
	}
	return nil
}

func TestConformance(t *testing.T) {
	cfg := testConfig(t)
	storetest.Run(t, func(t *testing.T) depot.Store { return newTestStore(t, cfg) })
}

// Servers without posix-rename get the remove-and-rename fallback.
func TestConformanceWithoutPosixRename(t *testing.T) {
	cfg := testConfig(t)
	storetest.Run(t, func(t *testing.T) depot.Store {
		s := newTestStore(t, cfg)
		s.noPosixRename = true
		return s
	})
}

// Servers without hardlink@openssh.com get PutNew by plain rename.
func TestConformanceWithoutHardlink(t *testing.T) {
	cfg := testConfig(t)
	storetest.Run(t, func(t *testing.T) depot.Store {
		s := newTestStore(t, cfg)
		s.noHardlink = true
		return s
	})
}

func TestServerHasHardlink(t *testing.T) {
	s := newTestStore(t, testConfig(t))
	c, err := s.conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !c.hardlink {
		t.Fatal("OpenSSH test server does not advertise hardlink@openssh.com")
	}
	// The extension refuses an existing target, which PutNew relies on.
	ctx := t.Context()
	if err := s.PutNew(ctx, "lock", strings.NewReader("x"), 1, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.hardlinkTo(ctx, s.path("lock"), s.path("lock2")); err != nil {
		t.Fatal(err)
	}
	if err := c.hardlinkTo(ctx, s.path("lock2"), s.path("lock")); err == nil {
		t.Error("hardlink onto an existing name succeeded")
	}
	if err := s.Delete(ctx, "lock2"); err != nil {
		t.Fatal(err)
	}
}

// One session is the old behaviour, and must keep working.
func TestConformanceOneSession(t *testing.T) {
	cfg := testConfig(t)
	cfg.Sessions = 1
	storetest.Run(t, func(t *testing.T) depot.Store { return newTestStore(t, cfg) })
}

// Operations are spread over all sessions of the one SSH connection.
func TestSessions(t *testing.T) {
	cfg := testConfig(t)
	cfg.Sessions = 3
	s := newTestStore(t, cfg)
	ctx := t.Context()
	seen := map[*conn]bool{}
	for range 3 {
		c, err := s.conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		seen[c] = true
	}
	if len(seen) != 3 {
		t.Fatalf("3 idle picks gave %d sessions, want 3", len(seen))
	}
	for c := range seen {
		if c.ssh != s.p.ssh {
			t.Error("a session is on another SSH connection")
		}
	}

	// One session ends: it is replaced on the same connection.
	s.mu.Lock()
	client, dead := s.p.ssh, s.p.conns[1]
	s.mu.Unlock()
	dead.sess.Close()
	<-dead.done
	for i := range 6 {
		if err := s.Put(ctx, fmt.Sprintf("after-session/%d", i), strings.NewReader("x"), 1, nil); err != nil {
			t.Fatalf("Put after a session ended: %v", err)
		}
	}
	s.mu.Lock()
	if s.p.ssh != client {
		t.Error("the SSH connection was replaced for one lost session")
	}
	for _, c := range s.p.conns {
		if c == dead || c.dead() {
			t.Error("the lost session is still in the pool")
		}
	}
	s.mu.Unlock()
}

func TestServerHasPosixRename(t *testing.T) {
	s := newTestStore(t, testConfig(t))
	c, err := s.conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !c.posixRename {
		t.Error("OpenSSH test server does not advertise posix-rename@openssh.com")
	}
}

func TestWrongHostKey(t *testing.T) {
	cfg := testConfig(t)
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	sshPub, _ := ssh.NewPublicKey(pub)
	cfg.HostKeys = []string{string(ssh.MarshalAuthorizedKey(sshPub))}
	_, err := New(t.Context(), cfg)
	if err == nil || !strings.Contains(err.Error(), "host key") {
		t.Fatalf("New with a wrong host key = %v, want a host key error", err)
	}
}

func TestReconnect(t *testing.T) {
	s := newTestStore(t, testConfig(t))
	ctx := t.Context()
	if err := s.Put(ctx, "a", strings.NewReader("x"), 1, nil); err != nil {
		t.Fatal(err)
	}
	// Break the connection under the store.
	c, _ := s.conn(ctx)
	c.ssh.Close()
	<-c.done
	if _, err := s.Stat(ctx, "a"); err != nil {
		t.Fatalf("Stat after the connection broke: %v", err)
	}
	if err := s.Put(ctx, "b", strings.NewReader("y"), 1, nil); err != nil {
		t.Fatalf("Put after reconnect: %v", err)
	}
	// Every session moved to the new connection.
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.p.ssh == c.ssh {
		t.Fatal("no new SSH connection")
	}
	if len(s.p.conns) != DefaultSessions {
		t.Errorf("%d sessions after reconnect, want %d", len(s.p.conns), DefaultSessions)
	}
	for _, sc := range s.p.conns {
		if sc.ssh != s.p.ssh || sc.dead() {
			t.Error("a session is not on the new connection")
		}
	}
}

func TestMissingRoot(t *testing.T) {
	cfg := testConfig(t)
	cfg.Root = path.Join(cfg.Root, "does-not-exist")
	if _, err := New(t.Context(), cfg); err == nil {
		t.Error("New with a missing root succeeded")
	}
}

func TestConfigRedacts(t *testing.T) {
	cfg := Config{
		Addr:                 "u1.your-storagebox.de:23",
		User:                 "u1",
		Password:             "hunter2-password",
		PrivateKey:           []byte("-----BEGIN OPENSSH PRIVATE KEY-----secretkeybytes"),
		PrivateKeyPassphrase: "passphrase-secret",
		HostKeys:             []string{"ssh-ed25519 AAAA"},
		Root:                 "backups",
	}
	for _, out := range []string{
		fmt.Sprint(cfg), fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg),
		fmt.Sprintf("%v", &cfg), fmt.Sprintf("%s", cfg),
	} {
		for _, secret := range []string{"hunter2", "secretkeybytes", "passphrase-secret"} {
			if strings.Contains(out, secret) {
				t.Errorf("config printed with secret: %s", out)
			}
		}
		if !strings.Contains(out, "u1.your-storagebox.de:23") {
			t.Errorf("config output lacks the address: %s", out)
		}
	}
}

func TestStorePrintsNoSecrets(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	pemBlock, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := newStore(Config{
		Addr: "example.com", User: "u", Password: "hunter2-password",
		PrivateKey: pem.EncodeToMemory(pemBlock), HostKeys: []string{"example.com " + testHostKey(t)},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{fmt.Sprint(s), fmt.Sprintf("%+v", s), fmt.Sprintf("%#v", s)} {
		if strings.Contains(out, "hunter2") {
			t.Errorf("store printed with password: %s", out)
		}
	}
	if s.addr != "example.com:22" {
		t.Errorf("default port: addr = %q", s.addr)
	}
}

func TestConfigErrors(t *testing.T) {
	hk := testHostKey(t)
	for _, tc := range []struct {
		name string
		cfg  Config
	}{
		{"no addr", Config{User: "u", Password: "p", HostKeys: []string{hk}}},
		{"no user", Config{Addr: "h", Password: "p", HostKeys: []string{hk}}},
		{"no host key", Config{Addr: "h", User: "u", Password: "p"}},
		{"bad host key", Config{Addr: "h", User: "u", Password: "p", HostKeys: []string{"nonsense"}}},
		{"no auth", Config{Addr: "h", User: "u", HostKeys: []string{hk}}},
		{"long root", Config{Addr: "h", User: "u", Password: "p", HostKeys: []string{hk}, Root: strings.Repeat("r", depot.MaxPrefixLength+1)}},
		{"bad private key", Config{Addr: "h", User: "u", PrivateKey: []byte("not a key"), HostKeys: []string{hk}}},
		{"negative sessions", Config{Addr: "h", User: "u", Password: "p", HostKeys: []string{hk}, Sessions: -1}},
		{"too many sessions", Config{Addr: "h", User: "u", Password: "p", HostKeys: []string{hk}, Sessions: MaxSessions + 1}},
	} {
		if _, err := newStore(tc.cfg); err == nil {
			t.Errorf("%s: accepted", tc.name)
		}
	}
	s, err := newStore(Config{Addr: "h:23", User: "u", Password: "p", HostKeys: []string{
		hk, "[h]:23 " + rsaHostKey(t),
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{ssh.KeyAlgoED25519, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	if got := s.sshCfg.HostKeyAlgorithms; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("HostKeyAlgorithms = %v, want %v", got, want)
	}
}

// testHostKey returns a new ed25519 public key in authorized_keys format.
func testHostKey(t *testing.T) string {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

func rsaHostKey(t *testing.T) string {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

// RemoveTemp deletes old temporary files and the directories they leave
// empty, and nothing else.
func TestRemoveTemp(t *testing.T) {
	s := newTestStore(t, testConfig(t))
	ctx := t.Context()
	c, err := s.conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	file := func(p string, mtime time.Time) {
		t.Helper()
		full := s.path(p)
		if err := s.mkdirAll(ctx, c, path.Dir(full)); err != nil {
			t.Fatal(err)
		}
		h, err := c.open(ctx, full, fxfWrite|fxfCreat|fxfTrunc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.writeAll(ctx, h, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
		if err := c.closeHandle(ctx, h); err != nil {
			t.Fatal(err)
		}
		// SSH_FXP_SETSTAT with only the times.
		const fxpSetstat = 9
		if err := c.status(ctx, fxpSetstat, func(e *encoder) {
			e.str(full).u32(attrTime).u32(uint32(mtime.Unix())).u32(uint32(mtime.Unix()))
		}); err != nil {
			t.Fatal(err)
		}
	}
	r := depot.ReservedPrefix
	gone := []string{r + "tmp-old", "x/y/" + r + "tmp-old"}
	kept := []string{
		"blob", "d/blob", // blobs, old ones too
		".hidden", "with space", "a" + r + "tmp", // foreign files
		"d/" + r + "dir/" + r + "tmp-old", // inside a directory depot did not make
	}
	fresh := "d/" + r + "tmp-fresh" // a running Put
	for _, p := range append(gone, kept...) {
		file(p, old)
	}
	file(fresh, time.Now())
	// A symbolic link to the directory depot did not make: not followed.
	// (OpenSSH takes the target first, against the draft.)
	const fxpSymlink = 20
	if err := c.status(ctx, fxpSymlink, func(e *encoder) {
		e.str("d/" + r + "dir").str(s.path("link"))
	}); err != nil {
		t.Fatal(err)
	}

	n, err := s.RemoveTemp(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if n != len(gone) {
		t.Errorf("RemoveTemp removed %d files, want %d", n, len(gone))
	}
	for _, p := range gone {
		if _, err := c.lstat(ctx, s.path(p)); err == nil {
			t.Errorf("%s was not removed", p)
		}
	}
	for _, p := range append(kept, fresh) {
		if _, err := c.lstat(ctx, s.path(p)); err != nil {
			t.Errorf("%s was removed: %v", p, err)
		}
	}
	if _, err := c.lstat(ctx, s.path("x")); err == nil {
		t.Error("the directories left empty were not removed")
	}
	// The test cleanup reports temporary files as left behind by Put.
	for _, p := range []string{fresh, "a" + r + "tmp", "d/" + r + "dir/" + r + "tmp-old"} {
		if err := c.remove(ctx, s.path(p)); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.rmdir(ctx, s.path("d/"+r+"dir")); err != nil {
		t.Fatal(err)
	}
}
