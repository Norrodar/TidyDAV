package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSyncJobCRUD(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	makeUser(t, st, "owner")

	j := &SyncJob{
		ID: "job-1", UserID: "owner", Name: "Cal", Kind: "caldav",
		Direction: "a-to-b", Conflict: "newest-wins",
		AURL: "https://a/cal", BURL: "https://b/cal",
		IntervalSeconds: 900, Enabled: true,
		WindowStart: "2026-01-01", WindowEnd: "2026-12-31",
	}
	if err := st.CreateSyncJob(ctx, j); err != nil {
		t.Fatalf("CreateSyncJob: %v", err)
	}

	got, err := st.SyncJobByID(ctx, "job-1")
	if err != nil {
		t.Fatalf("SyncJobByID: %v", err)
	}
	if got.Name != "Cal" || got.Kind != "caldav" || !got.Enabled || got.AURL != "https://a/cal" {
		t.Errorf("unexpected job: %+v", got)
	}
	if got.WindowStart != "2026-01-01" || got.WindowEnd != "2026-12-31" {
		t.Errorf("window not persisted: start=%q end=%q", got.WindowStart, got.WindowEnd)
	}

	// Window survives a config update.
	j.WindowEnd = "2027-06-30"
	if err := st.UpdateSyncJob(ctx, j); err != nil {
		t.Fatalf("UpdateSyncJob: %v", err)
	}
	if got, _ = st.SyncJobByID(ctx, "job-1"); got.WindowEnd != "2027-06-30" {
		t.Errorf("window end after update = %q, want 2027-06-30", got.WindowEnd)
	}

	if list, _ := st.SyncJobsByUser(ctx, "owner"); len(list) != 1 {
		t.Fatalf("SyncJobsByUser len = %d, want 1", len(list))
	}
	if enabled, _ := st.AllEnabledSyncJobs(ctx); len(enabled) != 1 {
		t.Fatalf("AllEnabledSyncJobs len = %d, want 1", len(enabled))
	}

	// Persist run outcome.
	if err := st.UpdateSyncJobRun(ctx, j, []byte(`{"items":{}}`), time.Now(), "ok: +1 ~0 -0"); err != nil {
		t.Fatalf("UpdateSyncJobRun: %v", err)
	}
	got, _ = st.SyncJobByID(ctx, "job-1")
	if got.LastStatus != "ok: +1 ~0 -0" || got.LastRunAt.IsZero() {
		t.Errorf("run not persisted: %+v", got)
	}

	// Disabling removes it from the enabled set.
	j.Enabled = false
	if err := st.UpdateSyncJob(ctx, j); err != nil {
		t.Fatalf("UpdateSyncJob: %v", err)
	}
	if enabled, _ := st.AllEnabledSyncJobs(ctx); len(enabled) != 0 {
		t.Errorf("disabled job still listed as enabled")
	}

	// Resetting the state is owner-scoped and keeps the configuration: it is the
	// way out of a run blocked by the vanish guard.
	if err := st.UpdateSyncJobRun(ctx, j, []byte(`{"items":{"u":{"uid":"u"}}}`), time.Now(), "blocked: dav: refusing to sync"); err != nil {
		t.Fatalf("UpdateSyncJobRun: %v", err)
	}
	if err := st.ResetSyncJobState(ctx, "job-1", "intruder"); !errors.Is(err, ErrNotFound) {
		t.Errorf("cross-owner reset = %v, want ErrNotFound", err)
	}
	if got, _ = st.SyncJobByID(ctx, "job-1"); len(got.State) == 0 {
		t.Fatal("cross-owner reset cleared the state")
	}
	if err := st.ResetSyncJobState(ctx, "job-1", "owner"); err != nil {
		t.Fatalf("ResetSyncJobState: %v", err)
	}
	got, _ = st.SyncJobByID(ctx, "job-1")
	if len(got.State) != 0 || got.LastStatus != "" {
		t.Errorf("state not cleared: state=%q status=%q", got.State, got.LastStatus)
	}
	if got.Name != "Cal" || got.AURL != "https://a/cal" {
		t.Errorf("reset changed the configuration: %+v", got)
	}

	// Owner-scoped delete.
	if err := st.DeleteSyncJob(ctx, "job-1", "intruder"); !errors.Is(err, ErrNotFound) {
		t.Errorf("cross-owner delete = %v, want ErrNotFound", err)
	}
	if err := st.DeleteSyncJob(ctx, "job-1", "owner"); err != nil {
		t.Fatalf("DeleteSyncJob: %v", err)
	}
	if _, err := st.SyncJobByID(ctx, "job-1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("job still present after delete")
	}
}

// The sync state describes one concrete pair of collections. Kept across a
// change of target it would make the next run delete the other side's items.
func TestUpdateSyncJobClearsStateWhenTargetChanges(t *testing.T) {
	state := []byte(`{"items":{"u":{"uid":"u"}}}`)
	tests := []struct {
		name   string
		change func(*SyncJob)
		keeps  bool
	}{
		{"name", func(j *SyncJob) { j.Name = "Renamed" }, true},
		{"password", func(j *SyncJob) { j.APassword = "rotated" }, true},
		{"interval and window", func(j *SyncJob) { j.IntervalSeconds, j.WindowStart = 60, "2026-01-01" }, true},
		{"conflict", func(j *SyncJob) { j.Conflict = "source-wins" }, true},
		{"kind", func(j *SyncJob) { j.Kind = "carddav" }, false},
		{"direction", func(j *SyncJob) { j.Direction = "b-to-a" }, false},
		{"url a", func(j *SyncJob) { j.AURL = "https://a/other" }, false},
		{"url b", func(j *SyncJob) { j.BURL = "https://b/other" }, false},
		{"username a", func(j *SyncJob) { j.AUsername = "other" }, false},
		{"username b", func(j *SyncJob) { j.BUsername = "other" }, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := newTestStore(t)
			ctx := context.Background()
			makeUser(t, st, "owner")
			old := &SyncJob{
				ID: "j", UserID: "owner", Name: "Cal", Kind: "caldav", Direction: "a-to-b",
				Conflict: "newest-wins", AURL: "https://a/cal", BURL: "https://b/cal",
			}
			if err := st.CreateSyncJob(ctx, old); err != nil {
				t.Fatalf("CreateSyncJob: %v", err)
			}
			if err := st.UpdateSyncJobRun(ctx, old, state, time.Now(), "ok: +1 ~0 -0"); err != nil {
				t.Fatalf("UpdateSyncJobRun: %v", err)
			}
			changed := *old
			tc.change(&changed)
			if err := st.UpdateSyncJob(ctx, &changed); err != nil {
				t.Fatalf("UpdateSyncJob: %v", err)
			}
			got, err := st.SyncJobByID(ctx, "j")
			if err != nil {
				t.Fatalf("SyncJobByID: %v", err)
			}
			if kept := len(got.State) > 0; kept != tc.keeps {
				t.Fatalf("state kept = %v, want %v", kept, tc.keeps)
			}

			// A run that was still in flight for the old target must not bring
			// the old state back.
			if err := st.UpdateSyncJobRun(ctx, old, state, time.Now(), "ok: +1 ~0 -0"); err != nil {
				t.Fatalf("late UpdateSyncJobRun: %v", err)
			}
			got, _ = st.SyncJobByID(ctx, "j")
			if kept := len(got.State) > 0; kept != tc.keeps {
				t.Errorf("state present after late run = %v, want %v", kept, tc.keeps)
			}
		})
	}
}
