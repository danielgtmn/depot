package sftp

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// silentServer is an SSH server that completes the handshake but never
// answers a request to open a session channel, like a server that hangs.
func silentServer(t *testing.T) (addr string, hostKey ssh.PublicKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(nc, cfg)
				if err != nil {
					nc.Close()
					return
				}
				go ssh.DiscardRequests(reqs)
				for range chans {
					// Never accept or reject: the client waits.
				}
			}()
		}
	}()
	return ln.Addr().String(), signer.PublicKey()
}

func TestOpenSessionTimeout(t *testing.T) {
	addr, key := silentServer(t)
	client, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{
		User:            "x",
		HostKeyCallback: ssh.FixedHostKey(key),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	start := time.Now()
	_, err = openConn(client, 200*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "no answer") {
		t.Fatalf("openConn = %v, want a timeout", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("openConn took %v", d)
	}

	// The same through New: it must give up after Timeout, not hang.
	start = time.Now()
	_, err = New(t.Context(), Config{
		Addr:     addr,
		User:     "x",
		Password: "x",
		HostKeys: []string{string(ssh.MarshalAuthorizedKey(key))},
		Timeout:  300 * time.Millisecond,
	})
	if err == nil {
		t.Fatal("New against a server that never opens a session succeeded")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("New took %v", d)
	}
}
