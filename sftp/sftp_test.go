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

	"golang.org/x/crypto/ssh"

	"github.com/danielgtmn/depot"
	"github.com/danielgtmn/depot/storetest"
)

// testConfig reads the SFTP server from the environment, as printed by
// scripts/test-services.sh, and skips the test if there is none.
func testConfig(t *testing.T) Config {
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
func newTestStore(t *testing.T, cfg Config) *Store {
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
