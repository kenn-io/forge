package db

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.kenn.io/forge/platform"
)

const (
	SecuritySummaryStatusAvailable        = "available"
	SecuritySummaryStatusPartial          = "partial"
	SecuritySummaryStatusStale            = "stale"
	SecuritySummaryStatusPermissionDenied = "permission_denied"
	SecuritySummaryStatusDisabled         = "disabled"
	SecuritySummaryStatusUnsupported      = "unsupported"
	SecuritySummaryStatusError            = "error"
	SecuritySummaryStatusNotSynced        = "not_synced"
)

// SaveRepoSecurityScan persists one scanner's run outcome and open alerts for
// a repository in a single transaction.
//
//   - Status "ok": replaces that scanner's open alerts (removing fixed and
//     dismissed alerts) and advances last_synced_at.
//   - Status "disabled", "permission_denied", or "unsupported": clears cached
//     alerts and last_synced_at for that scanner so unavailable data never
//     appears as stale findings or confirmed zero.
//   - Status "error": preserves previously cached alerts and last_synced_at
//     so callers can surface stale cached findings alongside the error.
func (d *DB) SaveRepoSecurityScan(
	ctx context.Context,
	repoID int64,
	scan RepoSecurityScan,
	alerts []RepoSecurityAlert,
) error {
	attemptedAt := scan.LastAttemptedAt.UTC()
	if attemptedAt.IsZero() {
		attemptedAt = time.Now().UTC()
	}

	tx, err := d.rw.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin security scan tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	switch scan.Status {
	case "ok":
		syncedAt := attemptedAt
		if scan.LastSyncedAt != nil && !scan.LastSyncedAt.IsZero() {
			syncedAt = scan.LastSyncedAt.UTC()
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO forge_repo_security_scans
			    (repo_id, scanner_id, scanner_name, scanner_kind, scanner_source,
			     status, status_reason, last_synced_at, last_attempted_at)
			VALUES (?, ?, ?, ?, ?, 'ok', '', ?, ?)
			ON CONFLICT(repo_id, scanner_id) DO UPDATE SET
			    scanner_name = excluded.scanner_name,
			    scanner_kind = excluded.scanner_kind,
			    scanner_source = excluded.scanner_source,
			    status = 'ok',
			    status_reason = '',
			    last_synced_at = excluded.last_synced_at,
			    last_attempted_at = excluded.last_attempted_at`,
			repoID,
			scan.ScannerID,
			scan.ScannerName,
			scan.ScannerKind,
			scan.ScannerSource,
			syncedAt,
			attemptedAt,
		); err != nil {
			return fmt.Errorf("upsert ok security scan: %w", err)
		}

		if _, err := tx.ExecContext(ctx,
			`DELETE FROM forge_repo_security_alerts WHERE repo_id = ? AND scanner_id = ?`,
			repoID, scan.ScannerID,
		); err != nil {
			return fmt.Errorf("clear previous security alerts: %w", err)
		}

		for _, alert := range alerts {
			if err := insertRepoSecurityAlertTx(ctx, tx, repoID, scan.ScannerID, alert); err != nil {
				return err
			}
		}

	case "disabled", "permission_denied", "unsupported":
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO forge_repo_security_scans
			    (repo_id, scanner_id, scanner_name, scanner_kind, scanner_source,
			     status, status_reason, last_synced_at, last_attempted_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, NULL, ?)
			ON CONFLICT(repo_id, scanner_id) DO UPDATE SET
			    scanner_name = excluded.scanner_name,
			    scanner_kind = excluded.scanner_kind,
			    scanner_source = excluded.scanner_source,
			    status = excluded.status,
			    status_reason = excluded.status_reason,
			    last_synced_at = NULL,
			    last_attempted_at = excluded.last_attempted_at`,
			repoID,
			scan.ScannerID,
			scan.ScannerName,
			scan.ScannerKind,
			scan.ScannerSource,
			scan.Status,
			scan.StatusReason,
			attemptedAt,
		); err != nil {
			return fmt.Errorf("upsert unavailable security scan: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM forge_repo_security_alerts WHERE repo_id = ? AND scanner_id = ?`,
			repoID, scan.ScannerID,
		); err != nil {
			return fmt.Errorf("clear unavailable security alerts: %w", err)
		}

	default:
		status := scan.Status
		if status == "" {
			status = "error"
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO forge_repo_security_scans
			    (repo_id, scanner_id, scanner_name, scanner_kind, scanner_source,
			     status, status_reason, last_synced_at, last_attempted_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, NULL, ?)
			ON CONFLICT(repo_id, scanner_id) DO UPDATE SET
			    scanner_name = excluded.scanner_name,
			    scanner_kind = excluded.scanner_kind,
			    scanner_source = excluded.scanner_source,
			    status = excluded.status,
			    status_reason = excluded.status_reason,
			    last_synced_at = forge_repo_security_scans.last_synced_at,
			    last_attempted_at = excluded.last_attempted_at`,
			repoID,
			scan.ScannerID,
			scan.ScannerName,
			scan.ScannerKind,
			scan.ScannerSource,
			status,
			scan.StatusReason,
			attemptedAt,
		); err != nil {
			return fmt.Errorf("upsert failed security scan: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit security scan tx: %w", err)
	}
	return nil
}

func insertRepoSecurityAlertTx(
	ctx context.Context,
	tx *sql.Tx,
	repoID int64,
	scannerID string,
	alert RepoSecurityAlert,
) error {
	identifiers := alert.Identifiers
	if identifiers == nil {
		identifiers = []platform.SecurityAlertIdentifier{}
	}
	identifiersJSON, err := json.Marshal(identifiers)
	if err != nil {
		return fmt.Errorf("marshal security alert identifiers: %w", err)
	}
	state := strings.ToLower(strings.TrimSpace(alert.State))
	if state == "" {
		state = "open"
	}
	severity := string(platform.NormalizeSecurityAlertSeverity(alert.Severity))
	cveID := strings.ToUpper(strings.TrimSpace(alert.CVEID))
	patchedVersion := strings.TrimSpace(alert.PatchedVersion)
	fixAvailable := alert.FixAvailable || patchedVersion != ""

	_, err = tx.ExecContext(ctx, `
		INSERT INTO forge_repo_security_alerts
		    (repo_id, scanner_id, external_id, kind, state, severity, title,
		     cve_id, advisory_id, identifiers_json, package_name, package_ecosystem,
		     manifest_path, vulnerable_version_range, patched_version, fix_available,
		     web_url, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(repo_id, scanner_id, external_id) DO UPDATE SET
		    kind = excluded.kind,
		    state = excluded.state,
		    severity = excluded.severity,
		    title = excluded.title,
		    cve_id = excluded.cve_id,
		    advisory_id = excluded.advisory_id,
		    identifiers_json = excluded.identifiers_json,
		    package_name = excluded.package_name,
		    package_ecosystem = excluded.package_ecosystem,
		    manifest_path = excluded.manifest_path,
		    vulnerable_version_range = excluded.vulnerable_version_range,
		    patched_version = excluded.patched_version,
		    fix_available = excluded.fix_available,
		    web_url = excluded.web_url,
		    created_at = excluded.created_at,
		    updated_at = excluded.updated_at`,
		repoID,
		scannerID,
		alert.ExternalID,
		alert.Kind,
		state,
		severity,
		alert.Title,
		cveID,
		alert.AdvisoryID,
		string(identifiersJSON),
		alert.PackageName,
		alert.PackageEcosystem,
		alert.ManifestPath,
		alert.VulnerableVersionRange,
		patchedVersion,
		fixAvailable,
		alert.WebURL,
		nullableTime(alert.CreatedAt),
		nullableTime(alert.UpdatedAt),
	)
	if err != nil {
		return fmt.Errorf("upsert security alert %s/%s: %w", scannerID, alert.ExternalID, err)
	}
	return nil
}

// ListRepoSecurityAlerts returns scanner status records and open security
// alerts for a single repository, ordered by severity (most urgent first).
func (d *DB) ListRepoSecurityAlerts(
	ctx context.Context,
	repoID int64,
) ([]RepoSecurityScan, []RepoSecurityAlert, error) {
	scans, err := d.listRepoSecurityScansForRepo(ctx, repoID)
	if err != nil {
		return nil, nil, err
	}
	scannerNames := make(map[string]string, len(scans))
	for _, scan := range scans {
		scannerNames[scan.ScannerID] = scan.ScannerName
	}

	rows, err := d.roQueryContext(ctx, `
		SELECT scanner_id, external_id, kind, state, severity, title,
		       cve_id, advisory_id, identifiers_json, package_name,
		       package_ecosystem, manifest_path, vulnerable_version_range,
		       patched_version, fix_available, web_url, created_at, updated_at
		FROM forge_repo_security_alerts
		WHERE repo_id = ? AND state = 'open'`,
		repoID,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("list repo security alerts: %w", err)
	}
	defer rows.Close()

	var alerts []RepoSecurityAlert
	for rows.Next() {
		var (
			alert           RepoSecurityAlert
			identifiersJSON string
			createdStr      sql.NullString
			updatedStr      sql.NullString
		)
		alert.RepoID = repoID
		if err := rows.Scan(
			&alert.ScannerID,
			&alert.ExternalID,
			&alert.Kind,
			&alert.State,
			&alert.Severity,
			&alert.Title,
			&alert.CVEID,
			&alert.AdvisoryID,
			&identifiersJSON,
			&alert.PackageName,
			&alert.PackageEcosystem,
			&alert.ManifestPath,
			&alert.VulnerableVersionRange,
			&alert.PatchedVersion,
			&alert.FixAvailable,
			&alert.WebURL,
			&createdStr,
			&updatedStr,
		); err != nil {
			return nil, nil, fmt.Errorf("scan repo security alert: %w", err)
		}
		if identifiersJSON != "" {
			if err := json.Unmarshal([]byte(identifiersJSON), &alert.Identifiers); err != nil {
				return nil, nil, fmt.Errorf("unmarshal security alert identifiers: %w", err)
			}
		}
		if createdStr.Valid {
			t, err := parseDBTime(createdStr.String)
			if err != nil {
				return nil, nil, fmt.Errorf("parse security alert created_at %q: %w", createdStr.String, err)
			}
			alert.CreatedAt = &t
		}
		if updatedStr.Valid {
			t, err := parseDBTime(updatedStr.String)
			if err != nil {
				return nil, nil, fmt.Errorf("parse security alert updated_at %q: %w", updatedStr.String, err)
			}
			alert.UpdatedAt = &t
		}
		alert.ScannerName = scannerNames[alert.ScannerID]
		if alert.ScannerName == "" {
			alert.ScannerName = alert.ScannerID
		}
		alerts = append(alerts, alert)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	sortSecurityAlerts(alerts)
	return scans, alerts, nil
}

func (d *DB) listRepoSecurityScansForRepo(ctx context.Context, repoID int64) ([]RepoSecurityScan, error) {
	rows, err := d.roQueryContext(ctx, `
		SELECT repo_id, scanner_id, scanner_name, scanner_kind, scanner_source,
		       status, status_reason, last_synced_at, last_attempted_at
		FROM forge_repo_security_scans
		WHERE repo_id = ?
		ORDER BY scanner_id ASC`,
		repoID,
	)
	if err != nil {
		return nil, fmt.Errorf("list repo security scans: %w", err)
	}
	defer rows.Close()

	return scanRepoSecurityScanRows(rows)
}

func scanRepoSecurityScanRows(rows *sql.Rows) ([]RepoSecurityScan, error) {
	var scans []RepoSecurityScan
	for rows.Next() {
		var (
			scan         RepoSecurityScan
			syncedStr    sql.NullString
			attemptedStr string
		)
		if err := rows.Scan(
			&scan.RepoID,
			&scan.ScannerID,
			&scan.ScannerName,
			&scan.ScannerKind,
			&scan.ScannerSource,
			&scan.Status,
			&scan.StatusReason,
			&syncedStr,
			&attemptedStr,
		); err != nil {
			return nil, fmt.Errorf("scan repo security scan: %w", err)
		}
		if syncedStr.Valid {
			t, err := parseDBTime(syncedStr.String)
			if err != nil {
				return nil, fmt.Errorf("parse security scan last_synced_at %q: %w", syncedStr.String, err)
			}
			scan.LastSyncedAt = &t
		}
		attempted, err := parseDBTime(attemptedStr)
		if err != nil {
			return nil, fmt.Errorf("parse security scan last_attempted_at %q: %w", attemptedStr, err)
		}
		scan.LastAttemptedAt = attempted
		scans = append(scans, scan)
	}
	return scans, rows.Err()
}

func sortSecurityAlerts(alerts []RepoSecurityAlert) {
	slices.SortFunc(alerts, func(a, b RepoSecurityAlert) int {
		rankDiff := platform.SecurityAlertSeverityRank(platform.SecurityAlertSeverity(b.Severity)) -
			platform.SecurityAlertSeverityRank(platform.SecurityAlertSeverity(a.Severity))
		if rankDiff != 0 {
			return rankDiff
		}
		if a.FixAvailable != b.FixAvailable {
			if a.FixAvailable {
				return -1
			}
			return 1
		}
		aUpdated := alertSortTime(a)
		bUpdated := alertSortTime(b)
		if !aUpdated.Equal(bUpdated) {
			if bUpdated.After(aUpdated) {
				return 1
			}
			return -1
		}
		if cmp := strings.Compare(a.ScannerID, b.ScannerID); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ExternalID, b.ExternalID)
	})
}

func alertSortTime(alert RepoSecurityAlert) time.Time {
	if alert.UpdatedAt != nil {
		return *alert.UpdatedAt
	}
	if alert.CreatedAt != nil {
		return *alert.CreatedAt
	}
	return time.Time{}
}

func (d *DB) loadRepoSummarySecurity(
	ctx context.Context,
	summaryByRepoID map[int64]*RepoSummary,
) error {
	if len(summaryByRepoID) == 0 {
		return nil
	}

	scanRows, err := d.roQueryContext(ctx, `
		SELECT repo_id, scanner_id, scanner_name, scanner_kind, scanner_source,
		       status, status_reason, last_synced_at, last_attempted_at
		FROM forge_repo_security_scans
		ORDER BY repo_id ASC, scanner_id ASC`,
	)
	if err != nil {
		return fmt.Errorf("list repo summary security scans: %w", err)
	}
	defer scanRows.Close()

	allScans, err := scanRepoSecurityScanRows(scanRows)
	if err != nil {
		return err
	}
	scansByRepo := make(map[int64][]RepoSecurityScan)
	for _, scan := range allScans {
		if summaryByRepoID[scan.RepoID] == nil {
			continue
		}
		scansByRepo[scan.RepoID] = append(scansByRepo[scan.RepoID], scan)
	}

	alertRows, err := d.roQueryContext(ctx, `
		SELECT repo_id, scanner_id, severity, cve_id, fix_available
		FROM forge_repo_security_alerts
		WHERE state = 'open'`,
	)
	if err != nil {
		return fmt.Errorf("list repo summary security alerts: %w", err)
	}
	defer alertRows.Close()

	alertsByRepo := make(map[int64][]RepoSecurityAlert)
	for alertRows.Next() {
		var alert RepoSecurityAlert
		if err := alertRows.Scan(
			&alert.RepoID,
			&alert.ScannerID,
			&alert.Severity,
			&alert.CVEID,
			&alert.FixAvailable,
		); err != nil {
			return fmt.Errorf("scan repo summary security alert: %w", err)
		}
		if summaryByRepoID[alert.RepoID] == nil {
			continue
		}
		alertsByRepo[alert.RepoID] = append(alertsByRepo[alert.RepoID], alert)
	}
	if err := alertRows.Err(); err != nil {
		return err
	}

	for repoID, summary := range summaryByRepoID {
		summary.Security = SummarizeRepoSecurity(scansByRepo[repoID], alertsByRepo[repoID], false)
	}
	return nil
}

// SummarizeRepoSecurity aggregates per-scanner status records and open alerts
// into a single repository-level security summary. providerSupported only
// affects repositories that have no recorded scanner runs yet: true maps them
// to "not_synced" and false maps them to "unsupported".
func SummarizeRepoSecurity(
	scans []RepoSecurityScan,
	alerts []RepoSecurityAlert,
	providerSupported bool,
) RepoSecuritySummary {
	out := RepoSecuritySummary{
		Scanners: make([]RepoSecurityScan, 0, len(scans)),
	}

	openByScanner := make(map[string]int, len(scans))
	distinctCVEs := make(map[string]struct{})
	highestRank := 0

	for _, alert := range alerts {
		openByScanner[alert.ScannerID]++
		out.OpenCount++

		sev := platform.NormalizeSecurityAlertSeverity(alert.Severity)
		switch sev {
		case platform.SecurityAlertSeverityCritical:
			out.CriticalCount++
		case platform.SecurityAlertSeverityHigh:
			out.HighCount++
		case platform.SecurityAlertSeverityMedium:
			out.MediumCount++
		case platform.SecurityAlertSeverityLow:
			out.LowCount++
		default:
			out.UnknownCount++
		}
		if rank := platform.SecurityAlertSeverityRank(sev); rank > highestRank {
			highestRank = rank
			out.HighestSeverity = string(sev)
		}
		if cve := strings.ToUpper(strings.TrimSpace(alert.CVEID)); cve != "" {
			distinctCVEs[cve] = struct{}{}
		}
		if alert.FixAvailable || strings.TrimSpace(alert.PatchedVersion) != "" {
			out.FixAvailableCount++
		}
	}
	out.DistinctCVECount = len(distinctCVEs)

	var (
		okCount          int
		staleErrorCount  int
		freshErrorCount  int
		deniedCount      int
		disabledCount    int
		unsupportedCount int
		firstDeniedMsg   string
		firstDisabledMsg string
		firstErrorMsg    string
		firstNonOKMsg    string
	)
	for _, scan := range scans {
		item := scan
		item.OpenCount = openByScanner[scan.ScannerID]
		out.Scanners = append(out.Scanners, item)

		if item.LastSyncedAt != nil && (out.LastSyncedAt == nil || item.LastSyncedAt.After(*out.LastSyncedAt)) {
			t := item.LastSyncedAt.UTC()
			out.LastSyncedAt = &t
		}
		switch item.Status {
		case "ok":
			okCount++
		case "permission_denied":
			deniedCount++
			if firstDeniedMsg == "" {
				firstDeniedMsg = item.StatusReason
			}
			if firstNonOKMsg == "" {
				firstNonOKMsg = item.StatusReason
			}
		case "disabled":
			disabledCount++
			if firstDisabledMsg == "" {
				firstDisabledMsg = item.StatusReason
			}
			if firstNonOKMsg == "" {
				firstNonOKMsg = item.StatusReason
			}
		case "unsupported":
			unsupportedCount++
			if firstNonOKMsg == "" {
				firstNonOKMsg = item.StatusReason
			}
		case "error":
			if item.LastSyncedAt != nil {
				staleErrorCount++
			} else {
				freshErrorCount++
			}
			if firstErrorMsg == "" {
				firstErrorMsg = item.StatusReason
			}
			if firstNonOKMsg == "" {
				firstNonOKMsg = item.StatusReason
			}
		}
	}

	if len(scans) == 0 {
		if providerSupported {
			out.Status = SecuritySummaryStatusNotSynced
		} else {
			out.Status = SecuritySummaryStatusUnsupported
		}
		return out
	}

	out.Stale = staleErrorCount > 0
	out.Partial = okCount > 0 && okCount < len(scans)

	switch {
	case okCount == len(scans):
		out.Status = SecuritySummaryStatusAvailable
	case okCount > 0:
		out.Status = SecuritySummaryStatusPartial
		out.StatusReason = firstNonOKMsg
	case staleErrorCount > 0:
		out.Status = SecuritySummaryStatusStale
		out.StatusReason = firstErrorMsg
	case deniedCount > 0:
		out.Status = SecuritySummaryStatusPermissionDenied
		out.StatusReason = firstDeniedMsg
	case disabledCount > 0 && freshErrorCount == 0:
		out.Status = SecuritySummaryStatusDisabled
		out.StatusReason = firstDisabledMsg
	case freshErrorCount > 0:
		out.Status = SecuritySummaryStatusError
		out.StatusReason = firstErrorMsg
	case unsupportedCount == len(scans):
		out.Status = SecuritySummaryStatusUnsupported
	default:
		out.Status = SecuritySummaryStatusNotSynced
	}
	return out
}
