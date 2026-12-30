package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// SyncJob defines a DAV synchronisation between two collections.
type SyncJob struct {
	ID        string
	UserID    string
	Name      string
	Kind      string // caldav | carddav
	Direction string // a-to-b | b-to-a | bidirectional
	Conflict  string // newest-wins | source-wins

	AURL      string
	AUsername string
	APassword string
	BURL      string
	BUsername string
	BPassword string

	IntervalSeconds int
	Enabled         bool
	// WindowStart/WindowEnd bound the CalDAV sync date window (RFC3339 date,
	// empty = unbounded). Ignored for CardDAV.
	WindowStart string
	WindowEnd   string
	State       json.RawMessage
	LastRunAt   time.Time
	LastStatus  string

	CreatedAt time.Time
	UpdatedAt time.Time
}

const syncJobColumns = "id, user_id, name, kind, direction, conflict, " +
	"a_url, a_username, a_password, b_url, b_username, b_password, " +
	"interval_seconds, enabled, window_start, window_end, state, last_run_at, last_status, created_at, updated_at"

// CreateSyncJob inserts a new sync job.
func (s *Store) CreateSyncJob(ctx context.Context, j *SyncJob) error {
	now := time.Now().UTC()
	if j.CreatedAt.IsZero() {
		j.CreatedAt = now
	}
	j.UpdatedAt = now
	aPass, bPass, err := s.sealJob(j)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO sync_jobs (`+syncJobColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.ID, j.UserID, j.Name, j.Kind, j.Direction, j.Conflict,
		j.AURL, j.AUsername, aPass, j.BURL, j.BUsername, bPass,
		j.IntervalSeconds, boolToInt(j.Enabled), j.WindowStart, j.WindowEnd, notifOrEmpty(j.State),
		formatTime(j.LastRunAt), j.LastStatus,
		j.CreatedAt.Format(time.RFC3339), j.UpdatedAt.Format(time.RFC3339),
	)
	if err != nil {
		return fmt.Errorf("create sync job: %w", err)
	}
	return nil
}

// sealJob returns the job's passwords as they go into the database.
func (s *Store) sealJob(j *SyncJob) (aPass, bPass string, err error) {
	if aPass, err = s.seal.seal(j.APassword); err != nil {
		return "", "", err
	}
	bPass, err = s.seal.seal(j.BPassword)
	return aPass, bPass, err
}

// UpdateSyncJob updates a job's configuration (owner-scoped). State and run
// metadata are updated separately by UpdateSyncJobRun.
//
// Changing what the job points at (kind, direction, an endpoint or the account
// used there) clears the sync state in the same statement: the state describes
// the old pair of collections, and applied to a new one it would read every old
// item as "deleted on the source" and remove it from the other side.
func (s *Store) UpdateSyncJob(ctx context.Context, j *SyncJob) error {
	j.UpdatedAt = time.Now().UTC()
	aPass, bPass, err := s.sealJob(j)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE sync_jobs SET name = ?, kind = ?, direction = ?, conflict = ?,
		     a_url = ?, a_username = ?, a_password = ?, b_url = ?, b_username = ?, b_password = ?,
		     interval_seconds = ?, enabled = ?, window_start = ?, window_end = ?, updated_at = ?,
		     state = CASE WHEN `+sameSyncTarget+` THEN state ELSE '' END,
		     last_status = CASE WHEN `+sameSyncTarget+` THEN last_status ELSE '' END
		 WHERE id = ? AND user_id = ?`,
		j.Name, j.Kind, j.Direction, j.Conflict,
		j.AURL, j.AUsername, aPass, j.BURL, j.BUsername, bPass,
		j.IntervalSeconds, boolToInt(j.Enabled), j.WindowStart, j.WindowEnd, j.UpdatedAt.Format(time.RFC3339),
		j.Kind, j.Direction, j.AURL, j.AUsername, j.BURL, j.BUsername,
		j.Kind, j.Direction, j.AURL, j.AUsername, j.BURL, j.BUsername,
		j.ID, j.UserID,
	)
	if err != nil {
		return fmt.Errorf("update sync job: %w", err)
	}
	return checkAffected(res)
}

// sameSyncTarget matches a row whose sync target equals the bound values. In an
// UPDATE it sees the row as it was before the statement.
const sameSyncTarget = "(kind = ? AND direction = ? AND a_url = ? AND a_username = ? AND b_url = ? AND b_username = ?)"

// UpdateSyncJobRun persists the sync state and last-run outcome of a job. j is
// the job as it was when the run started: if it was pointed elsewhere in the
// meantime, the outcome belongs to the old target and is dropped, so the next
// run starts from the cleared state.
func (s *Store) UpdateSyncJobRun(ctx context.Context, j *SyncJob, state json.RawMessage, lastRun time.Time, status string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE sync_jobs SET state = ?, last_run_at = ?, last_status = ?, updated_at = ? WHERE id = ? AND `+sameSyncTarget,
		notifOrEmpty(state), formatTime(lastRun), status, time.Now().UTC().Format(time.RFC3339), j.ID,
		j.Kind, j.Direction, j.AURL, j.AUsername, j.BURL, j.BUsername,
	)
	if err != nil {
		return fmt.Errorf("update sync job run: %w", err)
	}
	return nil
}

// ResetSyncJobState clears the persisted sync state of a job owned by userID.
// The next run then treats both sides as it would on a first run: nothing is
// deleted (no state claims an item ever existed) and a one-way job refills its
// destination from the source. This is the way out of a run blocked by
// dav.ErrCollectionVanished, without losing the job's configuration.
func (s *Store) ResetSyncJobState(ctx context.Context, id, userID string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE sync_jobs SET state = '', last_status = '', updated_at = ? WHERE id = ? AND user_id = ?`,
		time.Now().UTC().Format(time.RFC3339), id, userID,
	)
	if err != nil {
		return fmt.Errorf("reset sync job state: %w", err)
	}
	return checkAffected(res)
}

// DeleteSyncJob removes a job owned by userID.
func (s *Store) DeleteSyncJob(ctx context.Context, id, userID string) error {
	res, err := s.db.ExecContext(ctx, "DELETE FROM sync_jobs WHERE id = ? AND user_id = ?", id, userID)
	if err != nil {
		return fmt.Errorf("delete sync job: %w", err)
	}
	return checkAffected(res)
}

// SyncJobByID returns a job by id, or ErrNotFound.
func (s *Store) SyncJobByID(ctx context.Context, id string) (*SyncJob, error) {
	row := s.db.QueryRowContext(ctx, "SELECT "+syncJobColumns+" FROM sync_jobs WHERE id = ?", id)
	j, err := s.scanSyncJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("query sync job: %w", err)
	}
	return j, nil
}

// SyncJobsByUser lists a user's jobs, oldest first.
func (s *Store) SyncJobsByUser(ctx context.Context, userID string) ([]*SyncJob, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+syncJobColumns+" FROM sync_jobs WHERE user_id = ? ORDER BY created_at", userID)
	if err != nil {
		return nil, fmt.Errorf("query sync jobs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return s.scanSyncJobs(rows)
}

// AllEnabledSyncJobs returns every enabled job across users.
func (s *Store) AllEnabledSyncJobs(ctx context.Context) ([]*SyncJob, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+syncJobColumns+" FROM sync_jobs WHERE enabled = 1 ORDER BY created_at")
	if err != nil {
		return nil, fmt.Errorf("query enabled sync jobs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return s.scanSyncJobs(rows)
}

func (s *Store) scanSyncJobs(rows *sql.Rows) ([]*SyncJob, error) {
	var jobs []*SyncJob
	for rows.Next() {
		j, err := s.scanSyncJob(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

func (s *Store) scanSyncJob(sc rowScanner) (*SyncJob, error) {
	var (
		j                         SyncJob
		enabled                   int64
		state                     string
		lastRun, created, updated string
	)
	if err := sc.Scan(&j.ID, &j.UserID, &j.Name, &j.Kind, &j.Direction, &j.Conflict,
		&j.AURL, &j.AUsername, &j.APassword, &j.BURL, &j.BUsername, &j.BPassword,
		&j.IntervalSeconds, &enabled, &j.WindowStart, &j.WindowEnd, &state, &lastRun, &j.LastStatus, &created, &updated); err != nil {
		return nil, err
	}
	j.APassword, j.BPassword = s.openOrEmpty(j.APassword), s.openOrEmpty(j.BPassword)
	j.Enabled = enabled != 0
	j.State = json.RawMessage(state)
	j.LastRunAt = parseTime(lastRun)
	j.CreatedAt = parseTime(created)
	j.UpdatedAt = parseTime(updated)
	return &j, nil
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
