package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"phone-agent/internal/domain"
)

var (
	ErrNotFound     = errors.New("not found")
	ErrConflict     = errors.New("conflict")
	ErrUnauthorized = errors.New("unauthorized")
)

type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	path = absolute
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS pairings (
 secret_hash TEXT PRIMARY KEY, expires_at INTEGER NOT NULL, used_at INTEGER
);
CREATE TABLE IF NOT EXISTS devices (
 id TEXT PRIMARY KEY, name TEXT NOT NULL, token_hash TEXT UNIQUE NOT NULL,
 created_at INTEGER NOT NULL, last_seen_at INTEGER, revoked_at INTEGER
);
CREATE TABLE IF NOT EXISTS workspaces (
 id TEXT PRIMARY KEY, name TEXT NOT NULL, path TEXT UNIQUE NOT NULL,
 is_git INTEGER NOT NULL, created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
 id TEXT PRIMARY KEY, provider TEXT NOT NULL, mode TEXT NOT NULL,
 workspace_id TEXT NOT NULL, title TEXT NOT NULL, status TEXT NOT NULL,
 sequence INTEGER NOT NULL DEFAULT 0, revision INTEGER NOT NULL DEFAULT 0,
 provider_session_id TEXT NOT NULL DEFAULT '',
 control_json TEXT, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL,
 FOREIGN KEY(workspace_id) REFERENCES workspaces(id)
);
CREATE TABLE IF NOT EXISTS events (
 session_id TEXT NOT NULL, sequence INTEGER NOT NULL, type TEXT NOT NULL,
 payload BLOB NOT NULL, created_at INTEGER NOT NULL, PRIMARY KEY(session_id, sequence),
 FOREIGN KEY(session_id) REFERENCES sessions(id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS approvals (
 id TEXT PRIMARY KEY, session_id TEXT NOT NULL, provider_request_id TEXT NOT NULL,
 title TEXT NOT NULL, detail BLOB NOT NULL, status TEXT NOT NULL,
 decided_by TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, decided_at INTEGER,
 FOREIGN KEY(session_id) REFERENCES sessions(id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX IF NOT EXISTS approvals_pending
 ON approvals(session_id, provider_request_id) WHERE status='pending';
CREATE TABLE IF NOT EXISTS commands (
 id TEXT PRIMARY KEY, session_id TEXT NOT NULL, kind TEXT NOT NULL,
 payload BLOB NOT NULL, status TEXT NOT NULL, error TEXT NOT NULL DEFAULT '',
 created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);
`
	_, err := s.db.Exec(schema)
	return err
}

func hash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func (s *Store) AddPairing(ctx context.Context, secret string, expires time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO pairings(secret_hash,expires_at) VALUES(?,?)`,
		hash(secret), expires.UnixMilli())
	return err
}

func (s *Store) ConsumePairing(ctx context.Context, secret string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE pairings SET used_at=? WHERE secret_hash=? AND used_at IS NULL AND expires_at>?`,
		now.UnixMilli(), hash(secret), now.UnixMilli())
	if err != nil {
		return err
	}
	n, _ := result.RowsAffected()
	if n != 1 {
		return ErrUnauthorized
	}
	return tx.Commit()
}

func (s *Store) AddDevice(ctx context.Context, id, name, token string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO devices(id,name,token_hash,created_at) VALUES(?,?,?,?)`,
		id, name, hash(token), now.UnixMilli())
	return err
}

func (s *Store) Authenticate(ctx context.Context, token string, now time.Time) (string, error) {
	var id string
	var revoked sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT id,revoked_at FROM devices WHERE token_hash=?`, hash(token)).Scan(&id, &revoked)
	if errors.Is(err, sql.ErrNoRows) || revoked.Valid {
		return "", ErrUnauthorized
	}
	if err != nil {
		return "", err
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE devices SET last_seen_at=? WHERE id=?`, now.UnixMilli(), id)
	return id, nil
}

type Device struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	CreatedAt time.Time  `json:"createdAt"`
	LastSeen  *time.Time `json:"lastSeenAt,omitempty"`
	Revoked   bool       `json:"revoked"`
}

func (s *Store) Devices(ctx context.Context) ([]Device, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,created_at,last_seen_at,revoked_at FROM devices ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Device
	for rows.Next() {
		var d Device
		var created int64
		var last, revoked sql.NullInt64
		if err := rows.Scan(&d.ID, &d.Name, &created, &last, &revoked); err != nil {
			return nil, err
		}
		d.CreatedAt = time.UnixMilli(created)
		d.Revoked = revoked.Valid
		if last.Valid {
			t := time.UnixMilli(last.Int64)
			d.LastSeen = &t
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) RevokeDevice(ctx context.Context, id string, now time.Time) error {
	result, err := s.db.ExecContext(ctx, `UPDATE devices SET revoked_at=? WHERE id=? AND revoked_at IS NULL`, now.UnixMilli(), id)
	if err != nil {
		return err
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) AddWorkspace(ctx context.Context, w domain.Workspace) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO workspaces(id,name,path,is_git,created_at) VALUES(?,?,?,?,?)`,
		w.ID, w.Name, w.Path, boolInt(w.IsGit), w.CreatedAt.UnixMilli())
	if err != nil {
		return fmt.Errorf("add workspace: %w", err)
	}
	return nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func (s *Store) Workspaces(ctx context.Context) ([]domain.Workspace, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,name,path,is_git,created_at FROM workspaces ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Workspace
	for rows.Next() {
		w, err := scanWorkspace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

type scanner interface{ Scan(...any) error }

func scanWorkspace(row scanner) (domain.Workspace, error) {
	var w domain.Workspace
	var isGit int
	var created int64
	err := row.Scan(&w.ID, &w.Name, &w.Path, &isGit, &created)
	w.IsGit = isGit != 0
	w.CreatedAt = time.UnixMilli(created)
	return w, err
}

func (s *Store) Workspace(ctx context.Context, id string) (domain.Workspace, error) {
	w, err := scanWorkspace(s.db.QueryRowContext(ctx,
		`SELECT id,name,path,is_git,created_at FROM workspaces WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return w, err
}

func (s *Store) CreateSession(ctx context.Context, session domain.Session) error {
	var control any
	if session.Control != nil {
		raw, _ := json.Marshal(session.Control)
		control = string(raw)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions
 (id,provider,mode,workspace_id,title,status,sequence,revision,provider_session_id,control_json,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, session.ID, session.Provider, session.Mode, session.WorkspaceID,
		session.Title, session.Status, session.Sequence, session.Revision, session.ProviderSessionID, control,
		session.CreatedAt.UnixMilli(), session.UpdatedAt.UnixMilli())
	return err
}

func (s *Store) Session(ctx context.Context, id string) (domain.Session, error) {
	session, err := scanSession(s.db.QueryRowContext(ctx, sessionSelect+` WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Session{}, ErrNotFound
	}
	return session, err
}

const sessionSelect = `SELECT id,provider,mode,workspace_id,title,status,sequence,revision,
 provider_session_id,control_json,created_at,updated_at FROM sessions`

func scanSession(row scanner) (domain.Session, error) {
	var s domain.Session
	var provider, mode, status string
	var control sql.NullString
	var created, updated int64
	err := row.Scan(&s.ID, &provider, &mode, &s.WorkspaceID, &s.Title, &status, &s.Sequence, &s.Revision,
		&s.ProviderSessionID, &control, &created, &updated)
	if err != nil {
		return s, err
	}
	s.Provider, s.Mode, s.Status = domain.ProviderKind(provider), domain.SessionMode(mode), domain.SessionStatus(status)
	s.CreatedAt, s.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	if control.Valid {
		var lease domain.ControlLease
		if json.Unmarshal([]byte(control.String), &lease) == nil {
			s.Control = &lease
		}
	}
	return s, nil
}

func (s *Store) Sessions(ctx context.Context) ([]domain.Session, error) {
	rows, err := s.db.QueryContext(ctx, sessionSelect+` ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Session
	for rows.Next() {
		session, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, session)
	}
	return out, rows.Err()
}

func (s *Store) TransitionSession(ctx context.Context, id string, status domain.SessionStatus, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET status=?,revision=revision+1,updated_at=? WHERE id=?`,
		status, now.UnixMilli(), id)
	return err
}

func (s *Store) SetProviderSessionID(ctx context.Context, id, providerID string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET provider_session_id=?,updated_at=? WHERE id=?`,
		providerID, now.UnixMilli(), id)
	return err
}

func (s *Store) SetControl(ctx context.Context, id string, lease *domain.ControlLease, expectedRevision int64, now time.Time) (domain.Session, error) {
	var raw any
	if lease != nil {
		data, _ := json.Marshal(lease)
		raw = string(data)
	}
	result, err := s.db.ExecContext(ctx, `UPDATE sessions SET control_json=?,revision=revision+1,updated_at=?
 WHERE id=? AND revision=?`, raw, now.UnixMilli(), id, expectedRevision)
	if err != nil {
		return domain.Session{}, err
	}
	n, _ := result.RowsAffected()
	if n != 1 {
		return domain.Session{}, ErrConflict
	}
	return s.Session(ctx, id)
}

func (s *Store) AppendEvent(ctx context.Context, sessionID, eventType string, payload any, now time.Time) (domain.SessionEvent, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return domain.SessionEvent{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.SessionEvent{}, err
	}
	defer tx.Rollback()
	var seq int64
	if err := tx.QueryRowContext(ctx, `SELECT sequence FROM sessions WHERE id=?`, sessionID).Scan(&seq); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.SessionEvent{}, ErrNotFound
		}
		return domain.SessionEvent{}, err
	}
	seq++
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET sequence=?,updated_at=? WHERE id=?`, seq, now.UnixMilli(), sessionID); err != nil {
		return domain.SessionEvent{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO events(session_id,sequence,type,payload,created_at) VALUES(?,?,?,?,?)`,
		sessionID, seq, eventType, data, now.UnixMilli()); err != nil {
		return domain.SessionEvent{}, err
	}
	if seq > 2500 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM events WHERE session_id=? AND sequence<=?`,
			sessionID, seq-2000); err != nil {
			return domain.SessionEvent{}, err
		}
	}
	event := domain.SessionEvent{Sequence: seq, Type: eventType, Payload: data, CreatedAt: now}
	if err := tx.Commit(); err != nil {
		return domain.SessionEvent{}, err
	}
	return event, nil
}

func (s *Store) EventsAfter(ctx context.Context, sessionID string, after int64, limit int) ([]domain.SessionEvent, error) {
	if limit <= 0 || limit > 2000 {
		limit = 2000
	}
	rows, err := s.db.QueryContext(ctx, `SELECT sequence,type,payload,created_at FROM events
 WHERE session_id=? AND sequence>? ORDER BY sequence LIMIT ?`, sessionID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []domain.SessionEvent
	for rows.Next() {
		var e domain.SessionEvent
		var created int64
		if err := rows.Scan(&e.Sequence, &e.Type, &e.Payload, &created); err != nil {
			return nil, err
		}
		e.CreatedAt = time.UnixMilli(created)
		events = append(events, e)
	}
	return events, rows.Err()
}

func (s *Store) CreateApproval(ctx context.Context, a domain.Approval) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO approvals
 (id,session_id,provider_request_id,title,detail,status,created_at) VALUES(?,?,?,?,?,?,?)`,
		a.ID, a.SessionID, a.ProviderRequestID, a.Title, []byte(a.Detail), a.Status, a.CreatedAt.UnixMilli())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return ErrConflict
		}
		return err
	}
	return nil
}

const approvalSelect = `SELECT id,session_id,provider_request_id,title,detail,status,decided_by,created_at,decided_at FROM approvals`

func scanApproval(row scanner) (domain.Approval, error) {
	var a domain.Approval
	var status string
	var created int64
	var decided sql.NullInt64
	err := row.Scan(&a.ID, &a.SessionID, &a.ProviderRequestID, &a.Title, &a.Detail, &status, &a.DecidedBy, &created, &decided)
	a.Status = domain.ApprovalStatus(status)
	a.CreatedAt = time.UnixMilli(created)
	if decided.Valid {
		t := time.UnixMilli(decided.Int64)
		a.DecidedAt = &t
	}
	return a, err
}

func (s *Store) Approvals(ctx context.Context, sessionID string) ([]domain.Approval, error) {
	rows, err := s.db.QueryContext(ctx, approvalSelect+` WHERE session_id=? ORDER BY created_at`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) Approval(ctx context.Context, id string) (domain.Approval, error) {
	a, err := scanApproval(s.db.QueryRowContext(ctx, approvalSelect+` WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return a, err
}

func (s *Store) DecideApproval(ctx context.Context, id, decision, deviceID string, now time.Time) (domain.Approval, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE approvals SET status=?,decided_by=?,decided_at=?
 WHERE id=? AND status='pending'`, decision, deviceID, now.UnixMilli(), id)
	if err != nil {
		return domain.Approval{}, err
	}
	n, _ := result.RowsAffected()
	if n != 1 {
		return domain.Approval{}, ErrConflict
	}
	return s.Approval(ctx, id)
}

func (s *Store) CancelPendingApprovals(ctx context.Context, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE approvals SET status='canceled',decided_by='runtime',decided_at=?
 WHERE status='pending'`, now.UnixMilli())
	return err
}

func (s *Store) ReserveCommand(ctx context.Context, command domain.Command) (domain.Command, bool, error) {
	existing, err := s.Command(ctx, command.ID)
	if err == nil {
		if existing.SessionID != command.SessionID {
			return domain.Command{}, false, ErrConflict
		}
		return existing, false, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return domain.Command{}, false, err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO commands
 (id,session_id,kind,payload,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`,
		command.ID, command.SessionID, command.Kind, []byte(command.Payload), command.Status,
		command.CreatedAt.UnixMilli(), command.UpdatedAt.UnixMilli())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			existing, getErr := s.Command(ctx, command.ID)
			if getErr == nil && existing.SessionID != command.SessionID {
				return domain.Command{}, false, ErrConflict
			}
			return existing, false, getErr
		}
		return domain.Command{}, false, err
	}
	return command, true, nil
}

func (s *Store) Command(ctx context.Context, id string) (domain.Command, error) {
	var c domain.Command
	var created, updated int64
	err := s.db.QueryRowContext(ctx, `SELECT id,session_id,kind,payload,status,error,created_at,updated_at
 FROM commands WHERE id=?`, id).Scan(&c.ID, &c.SessionID, &c.Kind, &c.Payload, &c.Status, &c.Error, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	c.CreatedAt, c.UpdatedAt = time.UnixMilli(created), time.UnixMilli(updated)
	return c, err
}

func (s *Store) FinishCommand(ctx context.Context, id, status, message string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE commands SET status=?,error=?,updated_at=? WHERE id=?`,
		status, message, now.UnixMilli(), id)
	return err
}
