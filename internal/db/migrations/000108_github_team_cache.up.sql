-- Cached GitHub organization teams, team member rosters, and organization
-- member rosters used to evaluate @org/team and @org author filters locally
-- without repeating GitHub API lookups on every list query.
CREATE TABLE forge_github_org_team_syncs (
    platform_host TEXT NOT NULL,
    org TEXT NOT NULL,
    synced_at DATETIME NOT NULL,
    PRIMARY KEY (platform_host, org)
) WITHOUT ROWID;

CREATE TABLE forge_github_org_teams (
    platform_host TEXT NOT NULL,
    org TEXT NOT NULL,
    slug TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    members_synced_at DATETIME,
    PRIMARY KEY (platform_host, org, slug),
    FOREIGN KEY (platform_host, org)
        REFERENCES forge_github_org_team_syncs(platform_host, org)
        ON DELETE CASCADE
) WITHOUT ROWID;

CREATE TABLE forge_github_team_members (
    platform_host TEXT NOT NULL,
    org TEXT NOT NULL,
    slug TEXT NOT NULL,
    login_key TEXT NOT NULL,
    login TEXT NOT NULL,
    PRIMARY KEY (platform_host, org, slug, login_key),
    FOREIGN KEY (platform_host, org, slug)
        REFERENCES forge_github_org_teams(platform_host, org, slug)
        ON DELETE CASCADE
) WITHOUT ROWID;

CREATE TABLE forge_github_org_member_syncs (
    platform_host TEXT NOT NULL,
    org TEXT NOT NULL,
    synced_at DATETIME NOT NULL,
    PRIMARY KEY (platform_host, org)
) WITHOUT ROWID;

CREATE TABLE forge_github_org_members (
    platform_host TEXT NOT NULL,
    org TEXT NOT NULL,
    login_key TEXT NOT NULL,
    login TEXT NOT NULL,
    PRIMARY KEY (platform_host, org, login_key),
    FOREIGN KEY (platform_host, org)
        REFERENCES forge_github_org_member_syncs(platform_host, org)
        ON DELETE CASCADE
) WITHOUT ROWID;
