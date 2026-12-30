package e2e

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
)

// davServer is a minimal CalDAV server: collections are path prefixes and
// objects are stored as sent. It speaks just the verbs a sync uses.
type davServer struct {
	*httptest.Server
	mu    sync.Mutex
	items map[string]string // path -> body
}

func newDAVServer(t *testing.T) *davServer {
	t.Helper()
	d := &davServer{items: map[string]string{}}
	d.Server = httptest.NewServer(http.HandlerFunc(d.serve))
	t.Cleanup(d.Close)
	return d
}

func davETag(body string) string { return fmt.Sprintf(`"%x"`, sha256.Sum256([]byte(body)))[:18] + `"` }

func (d *davServer) serve(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	body, ok := d.items[r.URL.Path]
	if m := r.Header.Get("If-Match"); m != "" && (!ok || m != davETag(body)) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	switch r.Method {
	case "PROPFIND":
		var sb strings.Builder
		sb.WriteString(`<?xml version="1.0"?><multistatus xmlns="DAV:">`)
		fmt.Fprintf(&sb, `<response><href>%s</href><propstat><prop><resourcetype><collection/></resourcetype></prop><status>HTTP/1.1 200 OK</status></propstat></response>`, r.URL.Path)
		for p, b := range d.items {
			if strings.HasPrefix(p, r.URL.Path) {
				fmt.Fprintf(&sb, `<response><href>%s</href><propstat><prop><resourcetype/><getcontentlength>%d</getcontentlength><getetag>%s</getetag></prop><status>HTTP/1.1 200 OK</status></propstat></response>`, p, len(b), davETag(b))
			}
		}
		sb.WriteString(`</multistatus>`)
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, sb.String())
	case http.MethodGet:
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/calendar")
		w.Header().Set("ETag", davETag(body))
		_, _ = io.WriteString(w, body)
	case http.MethodPut:
		b, _ := io.ReadAll(r.Body)
		d.items[r.URL.Path] = string(b)
		w.Header().Set("ETag", davETag(string(b)))
		w.WriteHeader(http.StatusCreated)
	case http.MethodDelete:
		delete(d.items, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (d *davServer) put(path, body string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.items[path] = body
}

// titles lists the event titles below a collection, sorted.
func (d *davServer) titles(collection string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for p, b := range d.items {
		if !strings.HasPrefix(p, collection) {
			continue
		}
		for _, line := range strings.Split(b, "\r\n") {
			if s, ok := strings.CutPrefix(line, "SUMMARY:"); ok {
				out = append(out, s)
			}
		}
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// Re-pointing a sync job must never delete what the previous configuration
// copied, and turning it round must not duplicate anything.
func TestSyncJobSurvivesRetargeting(t *testing.T) {
	a, b := newDAVServer(t), newDAVServer(t)
	a.put("/old/1.ics", calendar(vevent("o1@a", "Old1", "20260615T090000Z")))
	a.put("/old/2.ics", calendar(vevent("o2@a", "Old2", "20260616T090000Z")))
	a.put("/new/3.ics", calendar(vevent("n3@a", "New3", "20260617T090000Z")))

	c := newInstance(t).newClient()
	c.register("sync@example.com")
	job := func(aPath, direction string) map[string]any {
		return map[string]any{
			"name": "Job", "kind": "caldav", "direction": direction, "conflict": "newest-wins",
			"aUrl": a.URL + aPath, "bUrl": b.URL + "/dst/", "intervalSeconds": 86400, "enabled": false,
		}
	}
	var created struct {
		ID string `json:"id"`
	}
	c.post("/api/sync", job("/old/", "a-to-b")).expect(http.StatusCreated).decode(&created)
	run := func(want string) {
		t.Helper()
		var res struct {
			LastStatus string `json:"lastStatus"`
		}
		c.post("/api/sync/"+created.ID+"/run", nil).expect(http.StatusOK).decode(&res)
		if res.LastStatus != want {
			t.Fatalf("status = %q, want %q", res.LastStatus, want)
		}
	}
	run("ok: +2 ~0 -0")

	c.put("/api/sync/"+created.ID, job("/new/", "a-to-b")).expect(http.StatusOK)
	run("ok: +1 ~0 -0")
	if got := b.titles("/dst/"); got != "New3,Old1,Old2" {
		t.Fatalf("destination = %s after changing the source URL, want nothing lost", got)
	}

	c.put("/api/sync/"+created.ID, job("/old/", "b-to-a")).expect(http.StatusOK)
	run("ok: +1 ~0 -0")
	if got := a.titles("/old/"); got != "New3,Old1,Old2" {
		t.Fatalf("former source = %s after turning the job round, want no duplicates", got)
	}
	run("ok: +0 ~0 -0")
}
