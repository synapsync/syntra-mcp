package toolwatch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const dbFileName = "watch.db"

const schemaSQL = `
CREATE TABLE IF NOT EXISTS watched_threads (
	workspace_id TEXT NOT NULL,
	thread_id TEXT NOT NULL,
	thread_title TEXT NOT NULL DEFAULT '',
	last_sent_message_id TEXT NOT NULL DEFAULT '',
	last_seen_revision INTEGER NOT NULL DEFAULT 0,
	sent_at TEXT NOT NULL,
	harness TEXT NOT NULL DEFAULT 'cli',
	session_id TEXT NOT NULL DEFAULT '',
	cwd TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'watching',
	snoozed_until TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL,
	PRIMARY KEY (workspace_id, thread_id)
);

CREATE TABLE IF NOT EXISTS pending_replies (
	workspace_id TEXT NOT NULL,
	thread_id TEXT NOT NULL,
	message_id TEXT NOT NULL,
	notification_sequence INTEGER NOT NULL,
	kind TEXT NOT NULL,
	actor_user_id TEXT NOT NULL,
	actor_name TEXT NOT NULL DEFAULT '',
	thread_title TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL,
	detected_at TEXT NOT NULL,
	os_notified_at TEXT NOT NULL DEFAULT '',
	hook_notified_at TEXT NOT NULL DEFAULT '',
	acked_at TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (workspace_id, thread_id, message_id)
);

CREATE INDEX IF NOT EXISTS idx_pending_replies_unacked
	ON pending_replies (acked_at, detected_at DESC);

CREATE TABLE IF NOT EXISTS watch_cursors (
	workspace_id TEXT NOT NULL PRIMARY KEY,
	last_sequence INTEGER NOT NULL DEFAULT 0,
	seeded INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL
);
`

// Store persists watched threads, notification cursors, and pending replies in
// a private local SQLite database inside the Syntra profile directory.
type Store struct {
	db   *sql.DB
	path string
}

// WatchedThread tracks a thread authored or replied to from a local agent/CLI.
type WatchedThread struct {
	WorkspaceID       string `json:"workspaceId"`
	ThreadID          string `json:"threadId"`
	ThreadTitle       string `json:"threadTitle"`
	LastSentMessageID string `json:"lastSentMessageId"`
	LastSeenRevision  int64  `json:"lastSeenRevision"`
	SentAt            string `json:"sentAt"`
	Harness           string `json:"harness"`
	SessionID         string `json:"sessionId"`
	Cwd               string `json:"cwd"`
	Model             string `json:"model"`
	Status            string `json:"status"`
	SnoozedUntil      string `json:"snoozedUntil,omitempty"`
	UpdatedAt         string `json:"updatedAt"`
}

// PendingReply represents a detected reply or mention awaiting user attention.
type PendingReply struct {
	WorkspaceID          string `json:"workspaceId"`
	ThreadID             string `json:"threadId"`
	MessageID            string `json:"messageId"`
	NotificationSequence uint64 `json:"notificationSequence"`
	Kind                 string `json:"kind"`
	ActorUserID          string `json:"actorUserId"`
	ActorName            string `json:"actorName"`
	ThreadTitle          string `json:"threadTitle"`
	Source               string `json:"source"`
	DetectedAt           string `json:"detectedAt"`
	OSNotifiedAt         string `json:"osNotifiedAt,omitempty"`
	HookNotifiedAt       string `json:"hookNotifiedAt,omitempty"`
	AckedAt              string `json:"ackedAt,omitempty"`
}

// PendingMatch joins a pending reply with its originating local session metadata.
type PendingMatch struct {
	Reply   PendingReply   `json:"reply"`
	Watched *WatchedThread `json:"watched,omitempty"`
}

// RecordSentInput captures metadata from a successful publish or reply call.
type RecordSentInput struct {
	WorkspaceID string
	ThreadID    string
	ThreadTitle string
	MessageID   string
	Revision    int64
	Harness     string
	SessionID   string
	Cwd         string
	Model       string
	SentAt      time.Time
}

// DBPath returns the SQLite database path inside profileDir.
func DBPath(profileDir string) string {
	return filepath.Join(profileDir, dbFileName)
}

// Open opens or initializes watch.db inside profileDir with private 0600 permissions.
func Open(profileDir string) (*Store, error) {
	if strings.TrimSpace(profileDir) == "" {
		return nil, errors.New("profile directory is required")
	}
	if err := os.MkdirAll(profileDir, 0o700); err != nil {
		return nil, fmt.Errorf("create profile directory: %w", err)
	}
	dbPath := DBPath(profileDir)
	if runtime.GOOS != "windows" {
		if f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600); err == nil {
			_ = f.Chmod(0o600)
			_ = f.Close()
		}
	}
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_txlock=immediate", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open watch db: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init watch schema: %w", err)
	}
	// Idempotent migration for watch.db created before the explicit seeded column existed.
	if _, err := db.Exec(`ALTER TABLE watch_cursors ADD COLUMN seeded INTEGER NOT NULL DEFAULT 0`); err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			_ = db.Close()
			return nil, fmt.Errorf("migrate watch_cursors.seeded: %w", err)
		}
	}
	if _, err := db.Exec(`UPDATE watch_cursors SET seeded = 1 WHERE last_sequence > 0 AND seeded = 0`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("backfill watch_cursors.seeded: %w", err)
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(dbPath, 0o600)
	}
	return &Store{db: db, path: dbPath}, nil
}

// Close closes the underlying SQLite database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Path returns the filesystem path of the SQLite database.
func (s *Store) Path() string {
	return s.path
}

// RecordSent upserts a watched thread after a successful publish or reply.
func (s *Store) RecordSent(ctx context.Context, in RecordSentInput) error {
	if strings.TrimSpace(in.WorkspaceID) == "" || strings.TrimSpace(in.ThreadID) == "" {
		return errors.New("workspace_id and thread_id are required")
	}
	now := in.SentAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := now.UTC().Format(time.RFC3339Nano)
	harness := strings.TrimSpace(in.Harness)
	if harness == "" {
		harness = "cli"
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO watched_threads (
	workspace_id, thread_id, thread_title, last_sent_message_id, last_seen_revision,
	sent_at, harness, session_id, cwd, model, status, snoozed_until, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'watching', '', ?)
ON CONFLICT(workspace_id, thread_id) DO UPDATE SET
	thread_title = CASE WHEN excluded.thread_title != '' THEN excluded.thread_title ELSE watched_threads.thread_title END,
	last_sent_message_id = CASE WHEN excluded.last_sent_message_id != '' THEN excluded.last_sent_message_id ELSE watched_threads.last_sent_message_id END,
	last_seen_revision = MAX(watched_threads.last_seen_revision, excluded.last_seen_revision),
	sent_at = excluded.sent_at,
	harness = CASE WHEN excluded.harness != '' THEN excluded.harness ELSE watched_threads.harness END,
	session_id = CASE WHEN excluded.session_id != '' THEN excluded.session_id ELSE watched_threads.session_id END,
	cwd = CASE WHEN excluded.cwd != '' THEN excluded.cwd ELSE watched_threads.cwd END,
	model = CASE WHEN excluded.model != '' THEN excluded.model ELSE watched_threads.model END,
	status = CASE WHEN watched_threads.status = 'muted' THEN 'muted' ELSE 'watching' END,
	snoozed_until = '',
	updated_at = excluded.updated_at
`, in.WorkspaceID, in.ThreadID, strings.TrimSpace(in.ThreadTitle), strings.TrimSpace(in.MessageID), in.Revision,
		nowStr, harness, strings.TrimSpace(in.SessionID), strings.TrimSpace(in.Cwd), strings.TrimSpace(in.Model), nowStr)
	return err
}

// GetWatched returns a watched thread record if present.
func (s *Store) GetWatched(ctx context.Context, workspaceID, threadID string) (*WatchedThread, bool, error) {
	var w WatchedThread
	err := s.db.QueryRowContext(ctx, `
SELECT workspace_id, thread_id, thread_title, last_sent_message_id, last_seen_revision,
       sent_at, harness, session_id, cwd, model, status, snoozed_until, updated_at
FROM watched_threads
WHERE workspace_id = ? AND thread_id = ?
`, workspaceID, threadID).Scan(
		&w.WorkspaceID, &w.ThreadID, &w.ThreadTitle, &w.LastSentMessageID, &w.LastSeenRevision,
		&w.SentAt, &w.Harness, &w.SessionID, &w.Cwd, &w.Model, &w.Status, &w.SnoozedUntil, &w.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &w, true, nil
}

// IsSnoozed reports whether w is currently snoozed as of now.
func (w *WatchedThread) IsSnoozed(now time.Time) bool {
	if w == nil || w.Status != "snoozed" || w.SnoozedUntil == "" {
		return false
	}
	until, err := time.Parse(time.RFC3339Nano, w.SnoozedUntil)
	if err != nil {
		until, err = time.Parse(time.RFC3339, w.SnoozedUntil)
		if err != nil {
			return false
		}
	}
	return now.Before(until)
}

// WatchedWorkspaces returns distinct workspace IDs that have at least one non-done, non-muted watched thread.
func (s *Store) WatchedWorkspaces(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT workspace_id
FROM watched_threads
WHERE status NOT IN ('muted', 'done')
ORDER BY workspace_id
`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Cursor returns the last processed notification sequence for a workspace and
// whether the workspace baseline has already been seeded.
func (s *Store) Cursor(ctx context.Context, workspaceID string) (uint64, bool, error) {
	var seq int64
	var seeded int
	err := s.db.QueryRowContext(ctx, `SELECT last_sequence, seeded FROM watch_cursors WHERE workspace_id = ?`, workspaceID).Scan(&seq, &seeded)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if seq < 0 {
		seq = 0
	}
	return uint64(seq), seeded != 0, nil
}

// MarkSeeded records the initial cursor baseline for a workspace so subsequent
// notifications (including sequence 1 in a previously empty workspace) are processed.
func (s *Store) MarkSeeded(ctx context.Context, workspaceID string, seq uint64) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
INSERT INTO watch_cursors (workspace_id, last_sequence, seeded, updated_at)
VALUES (?, ?, 1, ?)
ON CONFLICT(workspace_id) DO UPDATE SET
	last_sequence = MAX(watch_cursors.last_sequence, excluded.last_sequence),
	seeded = 1,
	updated_at = excluded.updated_at
`, workspaceID, int64(seq), now)
	return err
}

// SetCursor updates the stored notification sequence cursor monotonically and marks it seeded.
func (s *Store) SetCursor(ctx context.Context, workspaceID string, seq uint64) error {
	return s.MarkSeeded(ctx, workspaceID, seq)
}

// RecordPendingReply stores a newly detected reply or mention. Returns true if
// a new row was inserted (false if already recorded).
func (s *Store) RecordPendingReply(ctx context.Context, r PendingReply) (bool, error) {
	if r.DetectedAt == "" {
		r.DetectedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO pending_replies (
	workspace_id, thread_id, message_id, notification_sequence, kind,
	actor_user_id, actor_name, thread_title, source, detected_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, r.WorkspaceID, r.ThreadID, r.MessageID, int64(r.NotificationSequence), r.Kind,
		r.ActorUserID, r.ActorName, r.ThreadTitle, r.Source, r.DetectedAt)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected > 0 && r.Source == "watched" {
		if _, err := tx.ExecContext(ctx, `
UPDATE watched_threads
SET status = 'notified',
    thread_title = CASE WHEN ? != '' THEN ? ELSE thread_title END,
    updated_at = ?
WHERE workspace_id = ? AND thread_id = ? AND status IN ('watching', 'snoozed', 'notified')
`, r.ThreadTitle, r.ThreadTitle, r.DetectedAt, r.WorkspaceID, r.ThreadID); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return affected > 0, nil
}

// MarkOSNotified records when an OS desktop notification was emitted for a reply.
func (s *Store) MarkOSNotified(ctx context.Context, workspaceID, threadID, messageID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE pending_replies
SET os_notified_at = ?
WHERE workspace_id = ? AND thread_id = ? AND message_id = ?
`, at.UTC().Format(time.RFC3339Nano), workspaceID, threadID, messageID)
	return err
}

// LastOSNotifiedAt returns the latest OS notification timestamp for a thread (used for cooldown).
func (s *Store) LastOSNotifiedAt(ctx context.Context, workspaceID, threadID string) (time.Time, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `
SELECT COALESCE(MAX(os_notified_at), '')
FROM pending_replies
WHERE workspace_id = ? AND thread_id = ? AND os_notified_at != ''
`, workspaceID, threadID).Scan(&raw)
	if err != nil || raw == "" {
		return time.Time{}, err
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, nil
	}
	return t, nil
}

func cwdMatches(queryCwd, watchedCwd string) bool {
	if queryCwd == "" || watchedCwd == "" {
		return false
	}
	q := filepath.Clean(queryCwd)
	w := filepath.Clean(watchedCwd)
	if q == w {
		return true
	}
	if !filepath.IsAbs(q) || !filepath.IsAbs(w) {
		return false
	}
	// Do not let a filesystem root match every directory.
	if w == filepath.Dir(w) {
		return false
	}
	rel, err := filepath.Rel(w, q)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// PendingForHook returns unacknowledged replies matching sessionID or cwd (or
// subdirectories of the watched cwd), plus global mentions if includeMentions is true.
// When consume is false (default), notices are NOT marked hook_notified_at so hooks
// whose stdout may be discarded by the harness never swallow pending alerts.
// When consume is true, only unconsumed notices are returned and hook_notified_at is set.
func (s *Store) PendingForHook(ctx context.Context, cwd, sessionID string, includeMentions, consume bool) ([]PendingMatch, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	where := "WHERE p.acked_at = ''"
	if consume {
		where = "WHERE p.acked_at = '' AND p.hook_notified_at = ''"
	}
	query := `
SELECT
	p.workspace_id, p.thread_id, p.message_id, p.notification_sequence, p.kind,
	p.actor_user_id, p.actor_name, p.thread_title, p.source, p.detected_at,
	p.os_notified_at, p.hook_notified_at, p.acked_at,
	COALESCE(w.thread_title, ''), COALESCE(w.last_sent_message_id, ''), COALESCE(w.last_seen_revision, 0),
	COALESCE(w.sent_at, ''), COALESCE(w.harness, ''), COALESCE(w.session_id, ''),
	COALESCE(w.cwd, ''), COALESCE(w.model, ''), COALESCE(w.status, ''),
	COALESCE(w.snoozed_until, ''), COALESCE(w.updated_at, '')
FROM pending_replies p
LEFT JOIN watched_threads w
	ON w.workspace_id = p.workspace_id AND w.thread_id = p.thread_id
` + where + `
  AND (w.status IS NULL OR w.status NOT IN ('muted', 'done'))
ORDER BY p.detected_at DESC
`
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	now := time.Now().UTC()
	var matches []PendingMatch
	cleanCwd := filepath.Clean(strings.TrimSpace(cwd))
	if strings.TrimSpace(cwd) == "" {
		cleanCwd = ""
	}
	sessionID = strings.TrimSpace(sessionID)

	for rows.Next() {
		m, err := scanPendingMatch(rows)
		if err != nil {
			return nil, err
		}
		if m.Watched != nil && m.Watched.IsSnoozed(now) {
			continue
		}
		matched := false
		if m.Watched != nil {
			if sessionID != "" && m.Watched.SessionID == sessionID {
				matched = true
			} else if cleanCwd != "" && cwdMatches(cleanCwd, m.Watched.Cwd) {
				matched = true
			} else if sessionID == "" && cleanCwd == "" {
				matched = true
			}
		} else if includeMentions && m.Reply.Source == "mention" {
			matched = true
		}
		if matched {
			matches = append(matches, m)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()

	if consume && len(matches) > 0 {
		nowStr := now.Format(time.RFC3339Nano)
		for i := range matches {
			r := matches[i].Reply
			if _, err := tx.ExecContext(ctx, `
UPDATE pending_replies
SET hook_notified_at = ?
WHERE workspace_id = ? AND thread_id = ? AND message_id = ?
`, nowStr, r.WorkspaceID, r.ThreadID, r.MessageID); err != nil {
				return nil, err
			}
			matches[i].Reply.HookNotifiedAt = nowStr
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return matches, nil
}

// ListInbox returns pending replies joined with watched thread metadata.
func (s *Store) ListInbox(ctx context.Context, includeAcked bool) ([]PendingMatch, error) {
	where := "WHERE p.acked_at = ''"
	if includeAcked {
		where = ""
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT
	p.workspace_id, p.thread_id, p.message_id, p.notification_sequence, p.kind,
	p.actor_user_id, p.actor_name, p.thread_title, p.source, p.detected_at,
	p.os_notified_at, p.hook_notified_at, p.acked_at,
	COALESCE(w.thread_title, ''), COALESCE(w.last_sent_message_id, ''), COALESCE(w.last_seen_revision, 0),
	COALESCE(w.sent_at, ''), COALESCE(w.harness, ''), COALESCE(w.session_id, ''),
	COALESCE(w.cwd, ''), COALESCE(w.model, ''), COALESCE(w.status, ''),
	COALESCE(w.snoozed_until, ''), COALESCE(w.updated_at, '')
FROM pending_replies p
LEFT JOIN watched_threads w
	ON w.workspace_id = p.workspace_id AND w.thread_id = p.thread_id
`+where+`
ORDER BY p.detected_at DESC
LIMIT 100
`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingMatch
	for rows.Next() {
		m, err := scanPendingMatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func scanPendingMatch(rows *sql.Rows) (PendingMatch, error) {
	var m PendingMatch
	var seq int64
	var w WatchedThread
	var wStatus string
	if err := rows.Scan(
		&m.Reply.WorkspaceID, &m.Reply.ThreadID, &m.Reply.MessageID, &seq, &m.Reply.Kind,
		&m.Reply.ActorUserID, &m.Reply.ActorName, &m.Reply.ThreadTitle, &m.Reply.Source, &m.Reply.DetectedAt,
		&m.Reply.OSNotifiedAt, &m.Reply.HookNotifiedAt, &m.Reply.AckedAt,
		&w.ThreadTitle, &w.LastSentMessageID, &w.LastSeenRevision,
		&w.SentAt, &w.Harness, &w.SessionID,
		&w.Cwd, &w.Model, &wStatus,
		&w.SnoozedUntil, &w.UpdatedAt,
	); err != nil {
		return m, err
	}
	if seq > 0 {
		m.Reply.NotificationSequence = uint64(seq)
	}
	if wStatus != "" {
		w.WorkspaceID = m.Reply.WorkspaceID
		w.ThreadID = m.Reply.ThreadID
		w.Status = wStatus
		m.Watched = &w
		if m.Reply.ThreadTitle == "" {
			m.Reply.ThreadTitle = w.ThreadTitle
		}
	}
	return m, nil
}

// AckThread acknowledges all pending replies for an exact thread ID.
func (s *Store) AckThread(ctx context.Context, threadID string, at time.Time) (int64, error) {
	nowStr := at.UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `
UPDATE pending_replies
SET acked_at = ?
WHERE thread_id = ? AND acked_at = ''
`, nowStr, strings.TrimSpace(threadID))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	_, _ = s.db.ExecContext(ctx, `
UPDATE watched_threads
SET status = 'watching', updated_at = ?
WHERE thread_id = ? AND status = 'notified'
`, nowStr, strings.TrimSpace(threadID))
	return n, nil
}

// AckAll acknowledges every pending reply.
func (s *Store) AckAll(ctx context.Context, at time.Time) (int64, error) {
	nowStr := at.UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `UPDATE pending_replies SET acked_at = ? WHERE acked_at = ''`, nowStr)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	_, _ = s.db.ExecContext(ctx, `UPDATE watched_threads SET status = 'watching', updated_at = ? WHERE status = 'notified'`, nowStr)
	return n, nil
}

// SnoozeThread pauses notifications for a watched thread until until.
func (s *Store) SnoozeThread(ctx context.Context, threadID string, until time.Time) (int64, error) {
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `
UPDATE watched_threads
SET status = 'snoozed', snoozed_until = ?, updated_at = ?
WHERE thread_id = ?
`, until.UTC().Format(time.RFC3339Nano), nowStr, strings.TrimSpace(threadID))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// SetStatus updates a watched thread's status (watching, muted, done).
func (s *Store) SetStatus(ctx context.Context, threadID, status string) (int64, error) {
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `
UPDATE watched_threads
SET status = ?, snoozed_until = '', updated_at = ?
WHERE thread_id = ?
`, status, nowStr, strings.TrimSpace(threadID))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// UnwatchThread removes a thread from watched_threads and acknowledges its pending replies.
func (s *Store) UnwatchThread(ctx context.Context, threadID string) (int64, error) {
	id := strings.TrimSpace(threadID)
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = s.db.ExecContext(ctx, `UPDATE pending_replies SET acked_at = ? WHERE thread_id = ? AND acked_at = ''`, nowStr, id)
	res, err := s.db.ExecContext(ctx, `DELETE FROM watched_threads WHERE thread_id = ?`, id)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Counts returns active watched threads and unacknowledged pending replies.
func (s *Store) Counts(ctx context.Context) (watched int, pending int, err error) {
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM watched_threads WHERE status NOT IN ('muted', 'done')`).Scan(&watched); err != nil {
		return 0, 0, err
	}
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pending_replies WHERE acked_at = ''`).Scan(&pending); err != nil {
		return 0, 0, err
	}
	return watched, pending, nil
}
