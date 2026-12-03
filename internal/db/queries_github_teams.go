package db

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"
)

// GitHubOrgTeam is one cached GitHub team within an organization.
type GitHubOrgTeam struct {
	Slug            string
	Name            string
	MembersSyncedAt *time.Time
}

func normalizeGitHubTeamScope(platformHost, org string) (string, string) {
	return strings.ToLower(strings.TrimSpace(platformHost)), strings.ToLower(strings.TrimSpace(org))
}

func normalizeGitHubTeamSlug(slug string) string {
	return strings.ToLower(strings.TrimSpace(slug))
}

// GetGitHubOrgTeamsSyncTime returns when the organization's team list was last
// cached, or nil if it has never been synced.
func (d *DB) GetGitHubOrgTeamsSyncTime(ctx context.Context, platformHost, org string) (*time.Time, error) {
	host, orgKey := normalizeGitHubTeamScope(platformHost, org)
	if host == "" || orgKey == "" {
		return nil, nil
	}
	var syncedRaw string
	err := d.roQueryRowContext(ctx, `
		SELECT synced_at
		FROM forge_github_org_team_syncs
		WHERE platform_host = ? AND org = ?`, host, orgKey,
	).Scan(&syncedRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get github org teams sync time: %w", err)
	}
	syncedAt, err := parseDBTime(syncedRaw)
	if err != nil {
		return nil, fmt.Errorf("parse github org teams synced_at %q: %w", syncedRaw, err)
	}
	return &syncedAt, nil
}

// ReplaceGitHubOrgTeams replaces the cached team catalog for one GitHub
// organization while preserving existing member rosters for teams that remain.
func (d *DB) ReplaceGitHubOrgTeams(
	ctx context.Context,
	platformHost, org string,
	teams []GitHubOrgTeam,
	syncedAt time.Time,
) error {
	host, orgKey := normalizeGitHubTeamScope(platformHost, org)
	if host == "" || orgKey == "" {
		return errors.New("replace github org teams: platform_host and org are required")
	}
	syncedAt = canonicalUTCTime(syncedAt)
	if syncedAt.IsZero() {
		syncedAt = time.Now().UTC()
	}

	seen := make(map[string]struct{}, len(teams))
	slugs := make([]string, 0, len(teams))
	deduped := make([]GitHubOrgTeam, 0, len(teams))
	for _, team := range teams {
		slug := normalizeGitHubTeamSlug(team.Slug)
		if slug == "" {
			continue
		}
		if _, dup := seen[slug]; dup {
			continue
		}
		seen[slug] = struct{}{}
		slugs = append(slugs, slug)
		deduped = append(deduped, GitHubOrgTeam{Slug: slug, Name: strings.TrimSpace(team.Name)})
	}
	slugsJSON, err := json.Marshal(slugs)
	if err != nil {
		return fmt.Errorf("marshal github org team slugs: %w", err)
	}

	return d.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO forge_github_org_team_syncs (platform_host, org, synced_at)
			VALUES (?, ?, ?)
			ON CONFLICT (platform_host, org) DO UPDATE SET synced_at = excluded.synced_at`,
			host, orgKey, syncedAt,
		); err != nil {
			return fmt.Errorf("upsert github org team sync: %w", err)
		}
		for _, team := range deduped {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO forge_github_org_teams (platform_host, org, slug, name)
				VALUES (?, ?, ?, ?)
				ON CONFLICT (platform_host, org, slug) DO UPDATE SET name = excluded.name`,
				host, orgKey, team.Slug, team.Name,
			); err != nil {
				return fmt.Errorf("upsert github org team %s: %w", team.Slug, err)
			}
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM forge_github_org_teams
			WHERE platform_host = ? AND org = ?
			  AND slug NOT IN (SELECT value FROM json_each(?))`,
			host, orgKey, string(slugsJSON),
		); err != nil {
			return fmt.Errorf("delete stale github org teams: %w", err)
		}
		return nil
	})
}

// ListGitHubOrgTeams returns the cached teams for one GitHub organization.
func (d *DB) ListGitHubOrgTeams(ctx context.Context, platformHost, org string) ([]GitHubOrgTeam, error) {
	host, orgKey := normalizeGitHubTeamScope(platformHost, org)
	if host == "" || orgKey == "" {
		return nil, nil
	}
	rows, err := d.roQueryContext(ctx, `
		SELECT slug, name, members_synced_at
		FROM forge_github_org_teams
		WHERE platform_host = ? AND org = ?
		ORDER BY slug`, host, orgKey,
	)
	if err != nil {
		return nil, fmt.Errorf("list github org teams: %w", err)
	}
	defer rows.Close()

	var teams []GitHubOrgTeam
	for rows.Next() {
		var team GitHubOrgTeam
		var membersSyncedRaw sql.NullString
		if err := rows.Scan(&team.Slug, &team.Name, &membersSyncedRaw); err != nil {
			return nil, fmt.Errorf("scan github org team: %w", err)
		}
		if membersSyncedRaw.Valid {
			t, err := parseDBTime(membersSyncedRaw.String)
			if err != nil {
				return nil, fmt.Errorf("parse github team members_synced_at %q: %w", membersSyncedRaw.String, err)
			}
			team.MembersSyncedAt = &t
		}
		teams = append(teams, team)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list github org teams rows: %w", err)
	}
	return teams, nil
}

// GetGitHubOrgTeam looks up one cached team in a GitHub organization, returning
// nil when no matching team is cached.
func (d *DB) GetGitHubOrgTeam(ctx context.Context, platformHost, org, slug string) (*GitHubOrgTeam, error) {
	host, orgKey := normalizeGitHubTeamScope(platformHost, org)
	slugKey := normalizeGitHubTeamSlug(slug)
	if host == "" || orgKey == "" || slugKey == "" {
		return nil, nil
	}
	var team GitHubOrgTeam
	var membersSyncedRaw sql.NullString
	err := d.roQueryRowContext(ctx, `
		SELECT slug, name, members_synced_at
		FROM forge_github_org_teams
		WHERE platform_host = ? AND org = ? AND slug = ?`,
		host, orgKey, slugKey,
	).Scan(&team.Slug, &team.Name, &membersSyncedRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get github org team: %w", err)
	}
	if membersSyncedRaw.Valid {
		t, err := parseDBTime(membersSyncedRaw.String)
		if err != nil {
			return nil, fmt.Errorf("parse github team members_synced_at %q: %w", membersSyncedRaw.String, err)
		}
		team.MembersSyncedAt = &t
	}
	return &team, nil
}

// ReplaceGitHubTeamMembers replaces the cached member logins for one GitHub
// team and records when the roster was synced.
func (d *DB) ReplaceGitHubTeamMembers(
	ctx context.Context,
	platformHost, org, slug string,
	logins []string,
	syncedAt time.Time,
) error {
	host, orgKey := normalizeGitHubTeamScope(platformHost, org)
	slugKey := normalizeGitHubTeamSlug(slug)
	if host == "" || orgKey == "" || slugKey == "" {
		return errors.New("replace github team members: platform_host, org, and slug are required")
	}
	syncedAt = canonicalUTCTime(syncedAt)
	if syncedAt.IsZero() {
		syncedAt = time.Now().UTC()
	}

	seen := make(map[string]struct{}, len(logins))
	deduped := make([][2]string, 0, len(logins))
	for _, raw := range logins {
		login := strings.TrimSpace(raw)
		key := strings.ToLower(login)
		if key == "" {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		deduped = append(deduped, [2]string{key, login})
	}

	return d.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO forge_github_org_team_syncs (platform_host, org, synced_at)
			VALUES (?, ?, ?)`,
			host, orgKey, syncedAt,
		); err != nil {
			return fmt.Errorf("ensure github org team sync: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO forge_github_org_teams (platform_host, org, slug, members_synced_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT (platform_host, org, slug) DO UPDATE SET members_synced_at = excluded.members_synced_at`,
			host, orgKey, slugKey, syncedAt,
		); err != nil {
			return fmt.Errorf("upsert github org team member sync: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM forge_github_team_members
			WHERE platform_host = ? AND org = ? AND slug = ?`,
			host, orgKey, slugKey,
		); err != nil {
			return fmt.Errorf("clear github team members: %w", err)
		}
		for _, member := range deduped {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO forge_github_team_members (platform_host, org, slug, login_key, login)
				VALUES (?, ?, ?, ?, ?)`,
				host, orgKey, slugKey, member[0], member[1],
			); err != nil {
				return fmt.Errorf("insert github team member %s: %w", member[1], err)
			}
		}
		return nil
	})
}

// ListGitHubTeamMembers returns the cached member logins for one GitHub team.
func (d *DB) ListGitHubTeamMembers(ctx context.Context, platformHost, org, slug string) ([]string, error) {
	host, orgKey := normalizeGitHubTeamScope(platformHost, org)
	slugKey := normalizeGitHubTeamSlug(slug)
	if host == "" || orgKey == "" || slugKey == "" {
		return nil, nil
	}
	rows, err := d.roQueryContext(ctx, `
		SELECT login
		FROM forge_github_team_members
		WHERE platform_host = ? AND org = ? AND slug = ?
		ORDER BY login_key`,
		host, orgKey, slugKey,
	)
	if err != nil {
		return nil, fmt.Errorf("list github team members: %w", err)
	}
	defer rows.Close()

	members := make([]string, 0)
	for rows.Next() {
		var login string
		if err := rows.Scan(&login); err != nil {
			return nil, fmt.Errorf("scan github team member: %w", err)
		}
		members = append(members, login)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list github team members rows: %w", err)
	}
	return members, nil
}

// GetGitHubOrgMembersSyncTime returns when the organization's member roster
// was last cached, or nil if it has never been synced.
func (d *DB) GetGitHubOrgMembersSyncTime(ctx context.Context, platformHost, org string) (*time.Time, error) {
	host, orgKey := normalizeGitHubTeamScope(platformHost, org)
	if host == "" || orgKey == "" {
		return nil, nil
	}
	var syncedRaw string
	err := d.roQueryRowContext(ctx, `
		SELECT synced_at
		FROM forge_github_org_member_syncs
		WHERE platform_host = ? AND org = ?`, host, orgKey,
	).Scan(&syncedRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get github org members sync time: %w", err)
	}
	syncedAt, err := parseDBTime(syncedRaw)
	if err != nil {
		return nil, fmt.Errorf("parse github org members synced_at %q: %w", syncedRaw, err)
	}
	return &syncedAt, nil
}

// ReplaceGitHubOrgMembers replaces the cached member logins for one GitHub
// organization and records when the roster was synced.
func (d *DB) ReplaceGitHubOrgMembers(
	ctx context.Context,
	platformHost, org string,
	logins []string,
	syncedAt time.Time,
) error {
	host, orgKey := normalizeGitHubTeamScope(platformHost, org)
	if host == "" || orgKey == "" {
		return errors.New("replace github org members: platform_host and org are required")
	}
	syncedAt = canonicalUTCTime(syncedAt)
	if syncedAt.IsZero() {
		syncedAt = time.Now().UTC()
	}

	seen := make(map[string]struct{}, len(logins))
	deduped := make([][2]string, 0, len(logins))
	for _, raw := range logins {
		login := strings.TrimSpace(raw)
		key := strings.ToLower(login)
		if key == "" {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		deduped = append(deduped, [2]string{key, login})
	}

	return d.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO forge_github_org_member_syncs (platform_host, org, synced_at)
			VALUES (?, ?, ?)
			ON CONFLICT (platform_host, org) DO UPDATE SET synced_at = excluded.synced_at`,
			host, orgKey, syncedAt,
		); err != nil {
			return fmt.Errorf("upsert github org member sync: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM forge_github_org_members
			WHERE platform_host = ? AND org = ?`,
			host, orgKey,
		); err != nil {
			return fmt.Errorf("clear github org members: %w", err)
		}
		for _, member := range deduped {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO forge_github_org_members (platform_host, org, login_key, login)
				VALUES (?, ?, ?, ?)`,
				host, orgKey, member[0], member[1],
			); err != nil {
				return fmt.Errorf("insert github org member %s: %w", member[1], err)
			}
		}
		return nil
	})
}

// ListGitHubOrgMembers returns the cached member logins for one GitHub organization.
func (d *DB) ListGitHubOrgMembers(ctx context.Context, platformHost, org string) ([]string, error) {
	host, orgKey := normalizeGitHubTeamScope(platformHost, org)
	if host == "" || orgKey == "" {
		return nil, nil
	}
	rows, err := d.roQueryContext(ctx, `
		SELECT login
		FROM forge_github_org_members
		WHERE platform_host = ? AND org = ?
		ORDER BY login_key`,
		host, orgKey,
	)
	if err != nil {
		return nil, fmt.Errorf("list github org members: %w", err)
	}
	defer rows.Close()

	members := make([]string, 0)
	for rows.Next() {
		var login string
		if err := rows.Scan(&login); err != nil {
			return nil, fmt.Errorf("scan github org member: %w", err)
		}
		members = append(members, login)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list github org members rows: %w", err)
	}
	return members, nil
}
