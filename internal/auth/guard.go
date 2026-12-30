package auth

import (
	"sync"
	"time"
)

const (
	// maxLoginFailures is how many wrong passwords in a row are answered before
	// an account pauses.
	maxLoginFailures = 5
	// loginPause is short on purpose: it caps guessing at a few hundred tries an
	// hour while somebody who keeps an account paused on purpose cannot lock its
	// owner out for long.
	loginPause = time.Minute
	// loginGuardSize bounds the memory spent on made-up addresses.
	loginGuardSize = 10000
)

// loginGuard slows down password guessing per account. It does not look at the
// client address: behind a reverse proxy that is the proxy's, and the forwarded
// one can be forged.
type loginGuard struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]loginFailures
}

type loginFailures struct {
	count int
	last  time.Time
}

func newLoginGuard() *loginGuard {
	return &loginGuard{now: time.Now, entries: map[string]loginFailures{}}
}

func (g *loginGuard) allowed(account string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	e := g.entries[account]
	return e.count < maxLoginFailures || g.now().Sub(e.last) >= loginPause
}

func (g *loginGuard) failed(account string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	e := g.entries[account]
	if now.Sub(e.last) >= loginPause {
		e.count = 0
	}
	if len(g.entries) >= loginGuardSize {
		for k, old := range g.entries {
			if now.Sub(old.last) >= loginPause {
				delete(g.entries, k)
			}
		}
		if len(g.entries) >= loginGuardSize {
			clear(g.entries)
		}
	}
	g.entries[account] = loginFailures{count: e.count + 1, last: now}
}

func (g *loginGuard) succeeded(account string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.entries, account)
}
