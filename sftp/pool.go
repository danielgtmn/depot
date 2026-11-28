package sftp

import (
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// pool is one SSH connection with several SFTP sessions on it. Requests
// within a session are pipelined already; more sessions let the server
// work on several requests at once (OpenSSH runs a process per session)
// and give large transfers a channel window each. The store's mutex
// guards the pool.
type pool struct {
	ssh   *ssh.Client
	conns []*conn
	next  int           // where pick starts looking, so ties rotate
	lost  chan struct{} // closed when the SSH connection ends
	open  time.Duration // limit for opening a session (openConn)
}

// newPool opens up to n sessions on client. Servers may allow fewer
// sessions per connection than asked for (OpenSSH: MaxSessions, 10 by
// default); the pool then keeps the ones it got. It fails only if not even
// one session opens. Opening a session may take at most open.
func newPool(client *ssh.Client, n int, open time.Duration) (*pool, error) {
	conns := make([]*conn, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { conns[i], errs[i] = openConn(client, open) })
	}
	wg.Wait()
	p := &pool{ssh: client, lost: make(chan struct{}), open: open}
	for i, c := range conns {
		if errs[i] == nil {
			p.conns = append(p.conns, c)
		}
	}
	if len(p.conns) == 0 {
		return nil, errs[0]
	}
	go func() {
		client.Wait()
		close(p.lost)
	}()
	return p, nil
}

// alive reports whether the SSH connection is still up.
func (p *pool) alive() bool {
	select {
	case <-p.lost:
		return false
	default:
		return true
	}
}

// pick returns the session with the fewest requests in flight. A session
// that died while the SSH connection lives on is replaced, or dropped if
// no new one opens. It fails when no session is left.
func (p *pool) pick() (*conn, error) {
	var lastErr error
	live := p.conns[:0]
	for _, c := range p.conns {
		if c.dead() {
			nc, err := openConn(p.ssh, p.open)
			if err != nil {
				lastErr = err
				continue
			}
			c = nc
		}
		live = append(live, c)
	}
	clear(p.conns[len(live):])
	p.conns = live
	if len(p.conns) == 0 {
		return nil, lastErr
	}
	var best *conn
	bestLoad := 0
	for i := range p.conns {
		c := p.conns[(p.next+i)%len(p.conns)]
		if l := c.load(); best == nil || l < bestLoad {
			best, bestLoad = c, l
		}
	}
	p.next++
	return best, nil
}

// close ends every session and the SSH connection.
func (p *pool) close() {
	for _, c := range p.conns {
		c.close()
	}
	p.ssh.Close()
}
