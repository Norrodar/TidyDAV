package store

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const plainPassword = "correct-horse-battery"

func openAt(t *testing.T, path, key string, logTo io.Writer) *Store {
	t.Helper()
	st, err := Open(context.Background(), path, key, slog.New(slog.NewTextHandler(logTo, nil)))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return st
}

// diskContains looks for needle in the database file and its write-ahead log.
func diskContains(t *testing.T, path, needle string) bool {
	t.Helper()
	files, _ := filepath.Glob(path + "*")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if bytes.Contains(b, []byte(needle)) {
			return true
		}
	}
	return false
}

func seedCredentials(t *testing.T, st *Store) {
	t.Helper()
	ctx := context.Background()
	makeUser(t, st, "owner")
	if err := st.CreateSyncJob(ctx, &SyncJob{ID: "j", UserID: "owner", Name: "J", Kind: "caldav", Direction: "a-to-b",
		AURL: "https://a", APassword: plainPassword, BURL: "https://b"}); err != nil {
		t.Fatalf("CreateSyncJob: %v", err)
	}
	if err := st.CreateFeed(ctx, &Feed{ID: "f", UserID: "owner", Name: "F", Secret: "s",
		Sources:       []FeedSource{{URL: "https://a", Password: plainPassword}, {URL: "https://b"}},
		Notifications: json.RawMessage(`{"gotifyServer":"https://g","gotifyToken":"` + plainPassword + `","triggers":["filter"]}`),
	}); err != nil {
		t.Fatalf("CreateFeed: %v", err)
	}
}

func checkCredentials(t *testing.T, st *Store, want string) {
	t.Helper()
	ctx := context.Background()
	j, err := st.SyncJobByID(ctx, "j")
	if err != nil {
		t.Fatalf("SyncJobByID: %v", err)
	}
	if j.APassword != want || j.BPassword != "" {
		t.Errorf("job passwords = %q/%q, want %q and none", j.APassword, j.BPassword, want)
	}
	f, err := st.FeedByID(ctx, "f")
	if err != nil {
		t.Fatalf("FeedByID: %v", err)
	}
	if f.Sources[0].Password != want || f.Sources[1].Password != "" {
		t.Errorf("source passwords = %+v, want %q and none", f.Sources, want)
	}
	var n struct {
		GotifyServer, GotifyToken string
		Triggers                  []string
	}
	if err := json.Unmarshal(f.Notifications, &n); err != nil {
		t.Fatalf("notifications: %v", err)
	}
	if n.GotifyToken != want || n.GotifyServer != "https://g" || len(n.Triggers) != 1 {
		t.Errorf("notifications = %+v, want token %q and the rest untouched", n, want)
	}
}

func TestCredentialsAreEncryptedAtRest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.db")
	st := openAt(t, path, "key", io.Discard)
	seedCredentials(t, st)
	checkCredentials(t, st, plainPassword)

	// An update goes through the same path as an insert.
	f, _ := st.FeedByID(context.Background(), "f")
	if err := st.UpdateFeed(context.Background(), f); err != nil {
		t.Fatalf("UpdateFeed: %v", err)
	}
	j, _ := st.SyncJobByID(context.Background(), "j")
	if err := st.UpdateSyncJob(context.Background(), j); err != nil {
		t.Fatalf("UpdateSyncJob: %v", err)
	}
	checkCredentials(t, st, plainPassword)
	if diskContains(t, path, plainPassword) {
		t.Error("a credential is readable in the database file")
	}
	_ = st.Close()
}

func TestMigrateEncryptsPlainTextCredentials(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "c.db")
	st := openAt(t, path, "key", io.Discard)
	seedCredentials(t, st)
	// As an earlier release left them.
	for _, q := range []string{
		`UPDATE sync_jobs SET a_password = '` + plainPassword + `'`,
		`UPDATE feeds SET sources = '[{"url":"https://a","password":"` + plainPassword + `"},{"url":"https://b"}]',
		    notifications = '{"gotifyServer":"https://g","gotifyToken":"` + plainPassword + `","triggers":["filter"]}'`,
	} {
		if _, err := st.db.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed plain text: %v", err)
		}
	}
	_ = st.Close()
	if !diskContains(t, path, plainPassword) {
		t.Fatal("test setup: plain text did not reach the disk")
	}

	st = openAt(t, path, "key", io.Discard)
	checkCredentials(t, st, plainPassword)
	if diskContains(t, path, plainPassword) {
		t.Error("plain text survived the conversion")
	}
	_ = st.Close()
}

// A changed key must not lock anyone out: the entries stay listed, the
// credentials read as unset and the log says why.
func TestChangedKeyIsReportedNotFatal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.db")
	st := openAt(t, path, "key", io.Discard)
	seedCredentials(t, st)
	_ = st.Close()

	var log bytes.Buffer
	st = openAt(t, path, "another key", &log)
	checkCredentials(t, st, "")
	if !strings.Contains(log.String(), "TIDYDAV_SECRET_KEY") || !strings.Contains(log.String(), "count=3") {
		t.Errorf("log does not explain the problem: %s", log.String())
	}
	_ = st.Close()

	// Going back to the old key brings everything back.
	st = openAt(t, path, "key", io.Discard)
	checkCredentials(t, st, plainPassword)
	_ = st.Close()
}
