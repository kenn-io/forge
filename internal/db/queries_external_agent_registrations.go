package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
	"uuid"

	"go.kenn.io/forge/platform"
)

// ExternalAgentRegistration keeps a conversation outside Forge's control.
// Hook retention and repository lifecycle do not remove this preference.
type ExternalAgentRegistration struct {
	ID, Agent, SessionID string
	Repo                 platform.RepositoryIdentity
	RegisteredAt         time.Time
}

var ErrExternalRegistrationConflict = errors.New("conversation already registered for another repository")

const registrationColumns = `id, agent, session_id, platform, platform_host,
 platform_repo_id, bitbucket_repository_uuid, registered_at`

func scanExternalRegistration(row interface{ Scan(...any) error }) (ExternalAgentRegistration, error) {
	var r ExternalAgentRegistration
	id, repositoryUUID := repositoryKeyColumns(&r.Repo.Key)
	err := row.Scan(&r.ID, &r.Agent, &r.SessionID, &r.Repo.Provider, &r.Repo.PlatformHost, id, repositoryUUID, &r.RegisteredAt)
	r.RegisteredAt = r.RegisteredAt.UTC()
	return r, err
}

// RegisterExternalAgent returns the original receipt on retry. A native
// conversation can have only one repository because hooks carry no repo key.
func (d *DB) RegisterExternalAgent(ctx context.Context, agent, sessionID string, repo platform.RepositoryIdentity) (ExternalAgentRegistration, error) {
	repo = repo.Canonical()
	id, repositoryUUID := repositoryKeyArgs(repo.Key)
	r, err := scanExternalRegistration(d.rwQueryRowContext(ctx, `
 INSERT INTO forge_external_agent_registrations (`+registrationColumns+`)
 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
 ON CONFLICT (agent, session_id) DO UPDATE SET id = id
 RETURNING `+registrationColumns, uuid.NewV4().String(), agent, sessionID, repo.Provider, repo.PlatformHost, id, repositoryUUID, time.Now().UTC()))
	if err == nil && r.Repo != repo {
		return ExternalAgentRegistration{}, ErrExternalRegistrationConflict
	}
	return r, err
}

func (d *DB) GetExternalAgentRegistration(ctx context.Context, agent, sessionID string) (*ExternalAgentRegistration, error) {
	r, err := scanExternalRegistration(d.roQueryRowContext(ctx, `SELECT `+registrationColumns+`
 FROM forge_external_agent_registrations WHERE agent = ? AND session_id = ?`, agent, sessionID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (d *DB) ListExternalAgentRegistrations(ctx context.Context) ([]ExternalAgentRegistration, error) {
	rows, err := d.roQueryContext(ctx, `SELECT `+registrationColumns+`
 FROM forge_external_agent_registrations ORDER BY registered_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var registrations []ExternalAgentRegistration
	for rows.Next() {
		r, err := scanExternalRegistration(rows)
		if err != nil {
			return nil, err
		}
		registrations = append(registrations, r)
	}
	return registrations, rows.Err()
}

func (d *DB) DeleteExternalAgentRegistration(ctx context.Context, id string) error {
	_, err := d.rwExecContext(ctx, `DELETE FROM forge_external_agent_registrations WHERE id = ?`, id)
	return err
}

// MarkExternalThreadAmbiguous invalidates the verified association after
// conflicting direct reports. Keep the original thread ID protected even if
// its worktree moves. No new hook can replace it while registered.
func (d *DB) MarkExternalThreadAmbiguous(ctx context.Context, agent, sessionID string, repoID int64) error {
	_, err := d.rwExecContext(ctx, `
 UPDATE forge_external_agent_sessions SET hook_repo_id = NULL
 WHERE agent = ? AND session_id = ? AND hook_repo_id = ? AND t3code_thread_id != ''`, agent, sessionID, repoID)
	return err
}

// RegisteredExternalThread reports a direct hook link learned after
// registration. Thread inventory can create a workspace independently of
// ordinary external adoption, so it must honor this link as well.
func (d *DB) RegisteredExternalThread(ctx context.Context, threadID string) (bool, error) {
	var registered bool
	err := d.roQueryRowContext(ctx, `
  SELECT EXISTS (
   SELECT 1 FROM forge_external_agent_sessions s
   JOIN forge_external_agent_registrations r ON r.agent = s.agent AND r.session_id = s.session_id
   LEFT JOIN forge_repos repo ON repo.id = s.hook_repo_id
   WHERE s.t3code_thread_id = ? AND (repo.id IS NULL OR (
    repo.platform = r.platform AND repo.platform_host = r.platform_host
    AND repo.platform_repo_id = r.platform_repo_id
    AND repo.bitbucket_repository_uuid = r.bitbucket_repository_uuid))
  )`, threadID).Scan(&registered)
	return registered, err
}
