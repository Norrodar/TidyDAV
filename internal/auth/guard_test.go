package auth

import (
	"strconv"
	"testing"
	"time"
)

func TestLoginGuard(t *testing.T) {
	now := time.Unix(1000, 0)
	g := newLoginGuard()
	g.now = func() time.Time { return now }

	for i := 0; i < maxLoginFailures; i++ {
		if !g.allowed("a") {
			t.Fatalf("paused after %d failures, want %d", i, maxLoginFailures)
		}
		g.failed("a")
	}
	if g.allowed("a") {
		t.Fatal("not paused after too many failures")
	}
	if !g.allowed("b") {
		t.Error("another account is paused as well")
	}

	now = now.Add(loginPause)
	if !g.allowed("a") {
		t.Fatal("pause did not end")
	}
	g.failed("a")
	if !g.allowed("a") {
		t.Error("the count did not start over after the pause")
	}

	g.succeeded("a")
	if _, ok := g.entries["a"]; ok {
		t.Error("a successful sign-in did not clear the failures")
	}

	for i := 0; i < loginGuardSize+10; i++ {
		g.failed(strconv.Itoa(i))
	}
	if len(g.entries) > loginGuardSize {
		t.Errorf("guard grew to %d entries", len(g.entries))
	}
}
