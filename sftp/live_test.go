//go:build live

// Tests against a real SFTP server (a NAS, a hosted storage service, …):
//
//	DEPOT_LIVE_SFTP_ADDR=u12345.your-storagebox.de:23 \
//	DEPOT_LIVE_SFTP_USER=u12345-sub1 \
//	DEPOT_LIVE_SFTP_PASSWORD=… (or DEPOT_LIVE_SFTP_KEY=path/to/key) \
//	DEPOT_LIVE_SFTP_HOSTKEY="$(ssh-keyscan -p 23 u12345.your-storagebox.de 2>/dev/null)" \
//	DEPOT_LIVE_SFTP_ROOT=depot-test \
//	go test -tags live -run Live ./sftp
//
// DEPOT_LIVE_SFTP_HOSTKEY may hold several lines. ROOT must exist; every
// test works in a new directory below it and removes it afterwards.

package sftp

import (
	"os"
	"strings"
	"testing"

	"github.com/ownlabs-dev/depot"
	"github.com/ownlabs-dev/depot/storetest"
)

func liveConfig(t *testing.T) Config {
	t.Helper()
	addr := os.Getenv("DEPOT_LIVE_SFTP_ADDR")
	if addr == "" {
		t.Skip("DEPOT_LIVE_SFTP_ADDR not set")
	}
	cfg := Config{
		Addr:     addr,
		User:     os.Getenv("DEPOT_LIVE_SFTP_USER"),
		Password: os.Getenv("DEPOT_LIVE_SFTP_PASSWORD"),
		Root:     os.Getenv("DEPOT_LIVE_SFTP_ROOT"),
	}
	for _, line := range strings.Split(os.Getenv("DEPOT_LIVE_SFTP_HOSTKEY"), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			cfg.HostKeys = append(cfg.HostKeys, line)
		}
	}
	if kf := os.Getenv("DEPOT_LIVE_SFTP_KEY"); kf != "" {
		key, err := os.ReadFile(kf)
		if err != nil {
			t.Fatal(err)
		}
		cfg.PrivateKey = key
		cfg.PrivateKeyPassphrase = os.Getenv("DEPOT_LIVE_SFTP_KEY_PASSPHRASE")
	}
	return cfg
}

func TestLiveConformance(t *testing.T) {
	cfg := liveConfig(t)
	storetest.Run(t, func(t *testing.T) depot.Store { return newTestStore(t, cfg) })
}

func TestLiveServer(t *testing.T) {
	s := newTestStore(t, liveConfig(t))
	c, err := s.conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("posix-rename@openssh.com: %v", c.posixRename)
	t.Logf("hardlink@openssh.com: %v", c.hardlink)
}

// The plain rename that PutNew falls back to without hardlink: if the
// PutNew tests fail here, the server's rename overwrites, and PutNew is no
// lock on it unless the server offers hardlink@openssh.com.
func TestLiveConformanceWithoutHardlink(t *testing.T) {
	cfg := liveConfig(t)
	storetest.Run(t, func(t *testing.T) depot.Store {
		s := newTestStore(t, cfg)
		s.noHardlink = true
		return s
	})
}
