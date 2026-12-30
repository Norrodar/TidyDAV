package e2e

import (
	"net/http"
	"testing"

	"github.com/Norrodar/TidyDAV/internal/config"
)

// An access key is all an anonymous user has: it must lead back to their
// calendars after the cookie is gone.
func TestAccessKeyLeadsBackToTheCalendars(t *testing.T) {
	in := newInstance(t, func(c *config.Config) { c.AccessMode = config.AccessBoth })
	c := in.newClient()
	var created struct {
		Secret string `json:"secret"`
	}
	c.post("/auth/secret", nil).expect(http.StatusOK).decode(&created)
	c.createFeed(map[string]any{"name": "Mine", "sources": []map[string]any{}, "rules": []map[string]any{}})

	other := in.newClient()
	other.post("/auth/secret/login", map[string]any{"secret": "guessed"}).expect(http.StatusUnauthorized)
	other.get("/api/feeds").expect(http.StatusUnauthorized)
	other.post("/auth/secret/login", map[string]any{"secret": " " + created.Secret + " "}).expect(http.StatusOK)
	var feeds []feedResult
	other.get("/api/feeds").expect(http.StatusOK).decode(&feeds)
	if len(feeds) != 1 {
		t.Fatalf("got %d calendars after signing in with the key, want 1", len(feeds))
	}

	// The anonymous visitor came first, but the first account is still the admin.
	admin := in.newClient()
	admin.register("admin@example.com")
	admin.get("/api/audit").expect(http.StatusOK)
	other.get("/api/audit").expect(http.StatusForbidden)
}

func TestAccessKeyIsRefusedInAuthMode(t *testing.T) {
	c := newInstance(t).newClient()
	c.post("/auth/secret", nil).expect(http.StatusForbidden)
	c.post("/auth/secret/login", map[string]any{"secret": "x"}).expect(http.StatusForbidden)
}

func TestRepeatedWrongPasswordsPauseTheAccount(t *testing.T) {
	in := newInstance(t)
	in.newClient().register("victim@example.com")
	c := in.newClient()
	try := func(email string) *response {
		return c.post("/auth/login", map[string]any{"email": email, "password": "wrong"})
	}
	for i := 0; i < 5; i++ {
		try("victim@example.com").expect(http.StatusUnauthorized)
	}
	try("Victim@example.com").expect(http.StatusTooManyRequests)
	try("someone-else@example.com").expect(http.StatusUnauthorized)
}

func TestSecurityHeaders(t *testing.T) {
	r := newInstance(t).anonymous().get("/").expect(http.StatusOK)
	for name, want := range map[string]string{
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "DENY",
		"Content-Security-Policy": "frame-ancestors 'none'",
		"Referrer-Policy":         "same-origin",
	} {
		if got := r.Header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}
