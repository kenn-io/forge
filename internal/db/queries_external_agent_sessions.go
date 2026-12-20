package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ExternalAgentSession is an agent session that reports through hooks without
// a Forge runtime: one started outside Forge.
type ExternalAgentSession struct {
	Agent          string
	SessionID      string
	CWD            string
	TranscriptPath string
	// ProcessID and ProcessStart identify the agent's process, zero when its
	// hook could not tell. Only a process known gone proves the session ended
	// without a SessionEnd hook.
	ProcessID    int
	ProcessStart string
	// HerdrPaneID and HerdrSocketPath name the Herdr pane the agent runs in,
	// empty when it runs in any other terminal.
	HerdrPaneID     string
	HerdrSocketPath string
	// T3CodeThreadID names the T3 Code thread the agent runs in, empty when it
	// runs anywhere else. T3 Code runs every turn of such a session.
	T3CodeThreadID string
	// HookRepoID is the tracked origin verified at direct hook receipt.
	HookRepoID int64
	// Prompted records that a hook showed the agent received a prompt. A report
	// without one never clears it.
	Prompted    bool
	FirstSeenAt time.Time
	EndedAt     *time.Time
	// WorkspaceID and RuntimeSessionKey name the workspace and chat that adopted
	// the session. They stay set after the workspace is deleted, so a session
	// someone removed from Forge is never adopted again.
	WorkspaceID       string
	RuntimeSessionKey string
	// HandedOffAt is when the session moved into a Forge-run agent in its chat.
	HandedOffAt *time.Time
}

const externalAgentSessionSelect = `
	SELECT s.agent, s.session_id, s.cwd, s.transcript_path, s.process_id, s.process_start,
	       s.herdr_pane_id, s.herdr_socket_path, s.t3code_thread_id, COALESCE(s.hook_repo_id, 0), s.prompted, s.first_seen_at,
	       s.ended_at, s.workspace_id, s.runtime_session_key, s.handed_off_at
	FROM forge_external_agent_sessions s`

func scanExternalAgentSession(scanner interface{ Scan(...any) error }) (ExternalAgentSession, error) {
	var session ExternalAgentSession
	var ended, handedOff sql.NullTime
	err := scanner.Scan(
		&session.Agent, &session.SessionID, &session.CWD, &session.TranscriptPath,
		&session.ProcessID, &session.ProcessStart, &session.HerdrPaneID, &session.HerdrSocketPath,
		&session.T3CodeThreadID, &session.HookRepoID, &session.Prompted, &session.FirstSeenAt, &ended, &session.WorkspaceID, &session.RuntimeSessionKey, &handedOff,
	)
	if err != nil {
		return ExternalAgentSession{}, err
	}
	session.FirstSeenAt = session.FirstSeenAt.UTC()
	if ended.Valid {
		at := ended.Time.UTC()
		session.EndedAt = &at
	}
	if handedOff.Valid {
		at := handedOff.Time.UTC()
		session.HandedOffAt = &at
	}
	return session, nil
}

// RecordExternalAgentSession saves what a hook reported about a session. A
// report for a session that ended means it was resumed outside Forge and runs
// again, unless Forge now runs it. Keep omitted fields only within the same
// origin. A reused ID must never inherit another checkout's conversation.
func (d *DB) RecordExternalAgentSession(ctx context.Context, session ExternalAgentSession) error {
	_, err := d.rwExecContext(ctx, `
		INSERT INTO forge_external_agent_sessions
		    (agent, session_id, cwd, transcript_path, process_id, process_start,
		     herdr_pane_id, herdr_socket_path, t3code_thread_id, hook_repo_id, prompted)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, 0), ?)
		ON CONFLICT (agent, session_id) DO UPDATE SET
		    cwd = excluded.cwd,
		    hook_repo_id = excluded.hook_repo_id,
		    prompted = excluded.prompted OR (hook_repo_id IS excluded.hook_repo_id AND prompted),
		    transcript_path = CASE WHEN hook_repo_id IS NOT excluded.hook_repo_id THEN excluded.transcript_path
		        ELSE COALESCE(NULLIF(excluded.transcript_path, ''), transcript_path) END,
		    process_id = CASE WHEN hook_repo_id IS NOT excluded.hook_repo_id OR excluded.process_id != 0
		        THEN excluded.process_id ELSE process_id END,
		    process_start = CASE WHEN hook_repo_id IS NOT excluded.hook_repo_id THEN excluded.process_start
		        ELSE COALESCE(NULLIF(excluded.process_start, ''), process_start) END,
		    herdr_pane_id = excluded.herdr_pane_id,
		    herdr_socket_path = excluded.herdr_socket_path,
		    t3code_thread_id = excluded.t3code_thread_id,
		    ended_at = NULL
		WHERE handed_off_at IS NULL`,
		session.Agent, session.SessionID, session.CWD, session.TranscriptPath,
		session.ProcessID, session.ProcessStart, session.HerdrPaneID, session.HerdrSocketPath, session.T3CodeThreadID, session.HookRepoID, session.Prompted,
	)
	if err != nil {
		return fmt.Errorf("record external agent session: %w", err)
	}
	return nil
}

// MarkExternalAgentSessionEnded records that the session's agent process ended.
func (d *DB) MarkExternalAgentSessionEnded(ctx context.Context, agent, sessionID string, at time.Time) error {
	_, err := d.rwExecContext(ctx, `
		UPDATE forge_external_agent_sessions SET ended_at = ?
		WHERE agent = ? AND session_id = ? AND ended_at IS NULL`,
		at.UTC(), agent, sessionID,
	)
	if err != nil {
		return fmt.Errorf("mark external agent session ended: %w", err)
	}
	return nil
}

// MarkExternalAgentProcessEnded records that the session ended because the
// given process is gone. It reports false and changes nothing when a later
// report named another process, as when the session was resumed meanwhile.
func (d *DB) MarkExternalAgentProcessEnded(
	ctx context.Context, agent, sessionID string, processID int, processStart string, at time.Time,
) (bool, error) {
	res, err := d.rwExecContext(ctx, `
		UPDATE forge_external_agent_sessions SET ended_at = ?
		WHERE agent = ? AND session_id = ? AND ended_at IS NULL
		  AND process_id = ? AND process_start = ?`,
		at.UTC(), agent, sessionID, processID, processStart,
	)
	if err != nil {
		return false, fmt.Errorf("mark external agent process ended: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("mark external agent process ended: %w", err)
	}
	return affected == 1, nil
}

// ListRunningExternalAgentSessions returns sessions whose agent may still run,
// oldest first, so a worktree's first agent is considered before any agent it
// started.
func (d *DB) ListRunningExternalAgentSessions(ctx context.Context) ([]ExternalAgentSession, error) {
	return d.listExternalAgentSessions(ctx, `s.ended_at IS NULL AND s.handed_off_at IS NULL`)
}

// ListActiveExternalAgentSessions returns sessions whose outside host may still
// hold them, oldest first: running sessions and T3 Code-owned sessions (whose
// idle agent process T3 Code stops and resumes on the next turn).
func (d *DB) ListActiveExternalAgentSessions(ctx context.Context) ([]ExternalAgentSession, error) {
	return d.listExternalAgentSessions(ctx, `s.handed_off_at IS NULL AND (s.ended_at IS NULL OR s.t3code_thread_id != '')`)
}

// ListEndedUnadoptedExternalAgentSessions returns non-T3 Code sessions that
// ended at or after since without a workspace, oldest first. Their pull request
// may sync after the agent exits. Ended T3 Code sessions are returned by
// ListActiveExternalAgentSessions.
func (d *DB) ListEndedUnadoptedExternalAgentSessions(ctx context.Context, since time.Time) ([]ExternalAgentSession, error) {
	return d.listExternalAgentSessions(ctx, `s.ended_at >= ? AND s.workspace_id = '' AND s.t3code_thread_id = '' AND s.handed_off_at IS NULL`, since.UTC())
}

func (d *DB) listExternalAgentSessions(ctx context.Context, where string, args ...any) ([]ExternalAgentSession, error) {
	rows, err := d.roQueryContext(ctx,
		externalAgentSessionSelect+`
		WHERE `+where+`
		ORDER BY s.first_seen_at, s.rowid`, args...)
	if err != nil {
		return nil, fmt.Errorf("list external agent sessions: %w", err)
	}
	defer rows.Close()
	var sessions []ExternalAgentSession
	for rows.Next() {
		session, err := scanExternalAgentSession(rows)
		if err != nil {
			return nil, fmt.Errorf("scan external agent session: %w", err)
		}
		sessions = append(sessions, session)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list external agent sessions: %w", err)
	}
	return sessions, nil
}

// GetExternalAgentSession returns one session, or nil when none is saved.
func (d *DB) GetExternalAgentSession(ctx context.Context, agent, sessionID string) (*ExternalAgentSession, error) {
	return d.oneExternalAgentSession(ctx, `s.agent = ? AND s.session_id = ?`, agent, sessionID)
}

// GetExternalAgentSessionByRuntimeKey returns the session a chat mirrors, or
// nil when the chat mirrors none.
func (d *DB) GetExternalAgentSessionByRuntimeKey(ctx context.Context, key string) (*ExternalAgentSession, error) {
	return d.oneExternalAgentSession(ctx, `s.runtime_session_key = ?`, key)
}

func (d *DB) oneExternalAgentSession(ctx context.Context, where string, args ...any) (*ExternalAgentSession, error) {
	session, err := scanExternalAgentSession(d.roQueryRowContext(ctx,
		externalAgentSessionSelect+` WHERE `+where, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get external agent session: %w", err)
	}
	return &session, nil
}

// AdoptExternalAgentSession records the workspace and chat that adopted a session.
func (d *DB) AdoptExternalAgentSession(ctx context.Context, agent, sessionID, workspaceID, key string) error {
	_, err := d.rwExecContext(ctx, `
		UPDATE forge_external_agent_sessions SET workspace_id = ?, runtime_session_key = ?
		WHERE agent = ? AND session_id = ?`,
		workspaceID, key, agent, sessionID,
	)
	if err != nil {
		return fmt.Errorf("adopt external agent session: %w", err)
	}
	return nil
}

// MarkExternalAgentSessionHandedOff records that a Forge-run agent now holds
// the session, so later reports under its ID no longer come from outside Forge.
func (d *DB) MarkExternalAgentSessionHandedOff(ctx context.Context, agent, sessionID string, at time.Time) error {
	_, err := d.rwExecContext(ctx, `
		UPDATE forge_external_agent_sessions SET handed_off_at = ?
		WHERE agent = ? AND session_id = ?`,
		at.UTC(), agent, sessionID,
	)
	if err != nil {
		return fmt.Errorf("mark external agent session handed off: %w", err)
	}
	return nil
}

// DeleteEndedUnadoptedExternalAgentSessions forgets non-T3 Code sessions that
// ended before endedBefore without a workspace. T3 Code stops idle agent
// processes while still owning their threads, so their rows stay to keep Forge
// from resuming them into a second agent.
func (d *DB) DeleteEndedUnadoptedExternalAgentSessions(ctx context.Context, endedBefore time.Time) error {
	_, err := d.rwExecContext(ctx, `
		DELETE FROM forge_external_agent_sessions
		WHERE ended_at < ? AND workspace_id = '' AND t3code_thread_id = ''`, endedBefore.UTC())
	if err != nil {
		return fmt.Errorf("delete ended external agent sessions: %w", err)
	}
	return nil
}

// UnlinkT3CodeThread records that Forge stopped following a T3 Code thread.
// Repeated calls keep the first unlinked_at.
func (d *DB) UnlinkT3CodeThread(ctx context.Context, threadID string, at time.Time) error {
	if threadID == "" {
		return nil
	}
	if _, err := d.rwExecContext(ctx, `
		INSERT OR IGNORE INTO forge_unlinked_t3code_threads (t3code_thread_id, unlinked_at)
		VALUES (?, ?)`,
		threadID, at.UTC(),
	); err != nil {
		return fmt.Errorf("unlink t3code thread: %w", err)
	}
	return nil
}

// IsT3CodeThreadUnlinked reports whether Forge stopped following threadID.
func (d *DB) IsT3CodeThreadUnlinked(ctx context.Context, threadID string) (bool, error) {
	if threadID == "" {
		return false, nil
	}
	var exists int
	err := d.roQueryRowContext(ctx, `
		SELECT 1 FROM forge_unlinked_t3code_threads WHERE t3code_thread_id = ?`,
		threadID,
	).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check unlinked t3code thread: %w", err)
	}
	return true, nil
}
