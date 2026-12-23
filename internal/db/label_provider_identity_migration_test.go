package db

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// storedLabelRows returns every label row, assignment and ID counter as text.
func storedLabelRows(t *testing.T, raw *sql.DB) []string {
	t.Helper()
	rows, err := raw.QueryContext(t.Context(), `
		SELECT 'label ' || json_array(id, repo_id, platform_id, platform_external_id, name,
			description, color, is_default, updated_at, catalog_present, catalog_seen_at) FROM forge_labels
		UNION ALL SELECT 'issue ' || issue_id || ' ' || label_id FROM forge_issue_labels
		UNION ALL SELECT 'pull ' || merge_request_id || ' ' || label_id FROM forge_merge_request_labels
		UNION ALL SELECT 'next after ' || seq FROM sqlite_sequence WHERE name = 'forge_labels'
		ORDER BY 1`)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var row string
		require.NoError(t, rows.Scan(&row))
		out = append(out, row)
	}
	require.NoError(t, rows.Err())
	return out
}

func labelIndexes(t *testing.T, raw *sql.DB) []string {
	t.Helper()
	rows, err := raw.QueryContext(t.Context(), `
		SELECT m.name || ' ' || l."unique" || l.partial || ' ' || (SELECT group_concat(name) FROM pragma_index_info(l.name))
		FROM sqlite_master m JOIN pragma_index_list(m.tbl_name) l ON l.name = m.name
		WHERE m.type = 'index' AND m.tbl_name IN ('forge_labels', 'forge_issue_labels', 'forge_merge_request_labels')
		ORDER BY 1`)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var index string
		require.NoError(t, rows.Scan(&index))
		out = append(out, index)
	}
	require.NoError(t, rows.Err())
	return out
}

func seedLabelsBeforeProviderIdentity(t *testing.T, raw *sql.DB) {
	t.Helper()
	for _, query := range []string{
		`INSERT INTO forge_repos (id, platform, platform_host, platform_repo_id, owner, name, repo_path, owner_key, name_key, repo_path_key) VALUES
			(1, 'github', 'github.com', 1001, 'acme', 'widget', 'acme/widget', 'acme', 'widget', 'acme/widget'),
			(2, 'gitlab', 'gitlab.com', 1002, 'acme', 'tools', 'acme/tools', 'acme', 'tools', 'acme/tools')`,
		`INSERT INTO forge_issues (id, repo_id, platform_id, number, created_at, updated_at, last_activity_at) VALUES
			(21, 1, 1, 1, '2026-09-01 00:00:00', '2026-09-01 00:00:00', '2026-09-01 00:00:00'),
			(22, 2, 2, 2, '2026-09-01 00:00:00', '2026-09-01 00:00:00', '2026-09-01 00:00:00')`,
		`INSERT INTO forge_merge_requests (id, repo_id, platform_id, number, created_at, updated_at, last_activity_at) VALUES
			(31, 1, 1, 7, '2026-09-01 00:00:00', '2026-09-01 00:00:00', '2026-09-01 00:00:00')`,
		`INSERT INTO forge_labels (id, repo_id, platform_id, platform_external_id, name, description, color, is_default, updated_at, catalog_present, catalog_seen_at) VALUES
			(3, 1, 11, 'LA_11', 'bug', 'Broken', 'd73a4a', 1, '2026-09-01 00:00:00', 1, '2026-09-02 00:00:00'),
			(5, 1, NULL, 'LA_12', 'Bug', '', '', 0, '2026-09-01 00:00:00', 0, NULL),
			(6, 1, 13, '', 'docs', '', 'ffffff', 0, '2026-09-01 00:00:00', 0, '2026-08-01 00:00:00'),
			(7, 1, NULL, '', 'by name', '', '', 0, '2026-09-01 00:00:00', 0, NULL),
			(8, 2, NULL, '', 'by name', '', '', 0, '2026-09-01 00:00:00', 0, NULL),
			(40, 2, 99, '99', 'deleted later', '', '', 0, '2026-09-01 00:00:00', 0, NULL)`,
		`INSERT INTO forge_issue_labels (issue_id, label_id) VALUES (21, 3), (21, 5), (21, 7), (22, 8)`,
		`INSERT INTO forge_merge_request_labels (merge_request_id, label_id) VALUES (31, 3), (31, 6)`,
		`DELETE FROM forge_labels WHERE id = 40`,
	} {
		_, err := raw.ExecContext(t.Context(), query)
		require.NoError(t, err)
	}
}

func TestMigration117KeepsLabelsAndAssignments(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	dbPath := filepath.Join(t.TempDir(), "forge.db")
	var before []string
	openAtVersionForTest(t, dbPath, 116, func(raw *sql.DB) {
		seedLabelsBeforeProviderIdentity(t, raw)
		before = storedLabelRows(t, raw)
	})
	require.Len(before, 12)
	require.Contains(before, "next after 40")

	raw := migrateToVersionForTest(t, dbPath, 117)
	t.Cleanup(func() { raw.Close() })

	assert.Equal(before, storedLabelRows(t, raw))
	assertDatabaseIntegrityForTest(t, raw)
	assert.Equal([]string{
		"idx_issue_labels_label_id 00 label_id",
		"idx_labels_repo_catalog_name 00 repo_id,catalog_present,name",
		"idx_labels_repo_name 00 repo_id,name",
		"idx_labels_repo_name_without_provider_id 11 repo_id,name",
		"idx_labels_repo_platform_external_id 11 repo_id,platform_external_id",
		"idx_labels_repo_platform_id 01 repo_id,platform_id",
		"idx_merge_request_labels_label_id 00 label_id",
		"sqlite_autoindex_forge_issue_labels_1 10 issue_id,label_id",
		"sqlite_autoindex_forge_labels_1 10 repo_id,platform_id",
		"sqlite_autoindex_forge_merge_request_labels_1 10 merge_request_id,label_id",
	}, labelIndexes(t, raw))

	insert := func(platformID any, externalID, name string) error {
		_, err := raw.ExecContext(t.Context(), `
			INSERT INTO forge_labels (repo_id, platform_id, platform_external_id, name, updated_at)
			VALUES (1, ?, ?, ?, '2026-09-03 00:00:00')`, platformID, externalID, name)
		return err
	}
	require.NoError(insert(14, "LA_14", "bug"))
	var id int64
	require.NoError(raw.QueryRowContext(t.Context(), `SELECT id FROM forge_labels WHERE platform_id = 14`).Scan(&id))
	assert.Equal(int64(41), id, "the ID of a deleted label is not used again")
	require.ErrorContains(insert(nil, "", "by name"), "UNIQUE")
	require.ErrorContains(insert(11, "", "other"), "UNIQUE")
	require.ErrorContains(insert(nil, "LA_11", "other"), "UNIQUE")

	// The assignment tables still follow their label and item.
	_, err := raw.ExecContext(t.Context(), `DELETE FROM forge_labels WHERE id = 3`)
	require.NoError(err)
	_, err = raw.ExecContext(t.Context(), `DELETE FROM forge_issues WHERE id = 22`)
	require.NoError(err)
	var assignments int
	require.NoError(raw.QueryRowContext(t.Context(), `
		SELECT (SELECT COUNT(*) FROM forge_issue_labels) + (SELECT COUNT(*) FROM forge_merge_request_labels)`).Scan(&assignments))
	assert.Equal(3, assignments)
}

func TestMigration117DownKeepsOneLabelPerName(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	dbPath := filepath.Join(t.TempDir(), "forge.db")
	var before, indexes []string
	openAtVersionForTest(t, dbPath, 116, func(raw *sql.DB) {
		seedLabelsBeforeProviderIdentity(t, raw)
		before, indexes = storedLabelRows(t, raw), labelIndexes(t, raw)
	})
	raw := migrateToVersionForTest(t, dbPath, 117)
	// Row 41 shares its name with the listed row 3; issue 21 has both.
	for _, query := range []string{
		`INSERT INTO forge_labels (id, repo_id, platform_id, platform_external_id, name, updated_at) VALUES (41, 1, 14, 'LA_14', 'bug', '2026-09-03 00:00:00')`,
		`INSERT INTO forge_issues (id, repo_id, platform_id, number, created_at, updated_at, last_activity_at) VALUES (23, 1, 3, 3, '2026-09-01 00:00:00', '2026-09-01 00:00:00', '2026-09-01 00:00:00')`,
		`INSERT INTO forge_issue_labels (issue_id, label_id) VALUES (21, 41), (23, 41)`,
	} {
		_, err := raw.ExecContext(t.Context(), query)
		require.NoError(err)
	}
	require.NoError(raw.Close())

	raw = migrateToVersionForTest(t, dbPath, 116)
	t.Cleanup(func() { raw.Close() })

	want := []string{"issue 23 3", "next after 41"}
	for _, row := range before {
		if row != "next after 40" {
			want = append(want, row)
		}
	}
	assert.ElementsMatch(want, storedLabelRows(t, raw))
	assert.Equal(indexes, labelIndexes(t, raw))
	assertDatabaseIntegrityForTest(t, raw)
}
