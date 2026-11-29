package itemapi

import (
	"context"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/server/httpapi"
)

type SecurityAlertIdentifierResponse struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

type RepoSecurityAlertResponse struct {
	ScannerID              string                            `json:"scanner_id"`
	ScannerName            string                            `json:"scanner_name"`
	Kind                   string                            `json:"kind"`
	ExternalID             string                            `json:"external_id"`
	State                  string                            `json:"state"`
	Severity               string                            `json:"severity"`
	Title                  string                            `json:"title"`
	CVEID                  string                            `json:"cve_id,omitempty"`
	AdvisoryID             string                            `json:"advisory_id,omitempty"`
	Identifiers            []SecurityAlertIdentifierResponse `json:"identifiers"`
	PackageName            string                            `json:"package_name,omitempty"`
	PackageEcosystem       string                            `json:"package_ecosystem,omitempty"`
	ManifestPath           string                            `json:"manifest_path,omitempty"`
	VulnerableVersionRange string                            `json:"vulnerable_version_range,omitempty"`
	PatchedVersion         string                            `json:"patched_version,omitempty"`
	FixAvailable           bool                              `json:"fix_available"`
	WebURL                 string                            `json:"web_url,omitempty"`
	CreatedAt              string                            `json:"created_at,omitempty"`
	UpdatedAt              string                            `json:"updated_at,omitempty"`
}

type RepoSecurityAlertsResponse struct {
	Summary RepoSecuritySummaryResponse `json:"summary"`
	Alerts  []RepoSecurityAlertResponse `json:"alerts"`
}

type ListRepoSecurityAlertsOutput = httpapi.BodyOutput[RepoSecurityAlertsResponse]

// RepoSecuritySummaryFromDB projects stored security summary data into the
// API response shape.
func RepoSecuritySummaryFromDB(summary db.RepoSecuritySummary) RepoSecuritySummaryResponse {
	resp := RepoSecuritySummaryResponse{
		Status:            summary.Status,
		StatusReason:      summary.StatusReason,
		Stale:             summary.Stale,
		Partial:           summary.Partial,
		OpenCount:         summary.OpenCount,
		CriticalCount:     summary.CriticalCount,
		HighCount:         summary.HighCount,
		MediumCount:       summary.MediumCount,
		LowCount:          summary.LowCount,
		UnknownCount:      summary.UnknownCount,
		HighestSeverity:   summary.HighestSeverity,
		DistinctCVECount:  summary.DistinctCVECount,
		FixAvailableCount: summary.FixAvailableCount,
		LastSyncedAt:      optionalTimeString(summary.LastSyncedAt),
		Scanners:          make([]RepoSecurityScannerStatusResponse, 0, len(summary.Scanners)),
	}
	for _, scan := range summary.Scanners {
		scannerResp := RepoSecurityScannerStatusResponse{
			ScannerID:    scan.ScannerID,
			ScannerName:  scan.ScannerName,
			Kind:         scan.ScannerKind,
			Source:       scan.ScannerSource,
			Status:       scan.Status,
			StatusReason: scan.StatusReason,
			OpenCount:    scan.OpenCount,
			LastSyncedAt: optionalTimeString(scan.LastSyncedAt),
		}
		if !scan.LastAttemptedAt.IsZero() {
			scannerResp.LastAttemptedAt = FormatUTCRFC3339(scan.LastAttemptedAt)
		}
		resp.Scanners = append(resp.Scanners, scannerResp)
	}
	return resp
}

func (s *Handlers) ListRepoSecurityAlerts(
	ctx context.Context,
	input *GetRepoInput,
) (*ListRepoSecurityAlertsOutput, error) {
	repo, err := s.RepoResolver.LookupRoute(
		ctx, input.Provider, input.PlatformHost, input.Owner, input.Name,
	)
	if err != nil {
		return nil, httpapi.ProviderRouteLookupError(err)
	}

	scans, alerts, err := s.Db.ListRepoSecurityAlerts(ctx, repo.ID)
	if err != nil {
		return nil, httpapi.Internal("list repo security alerts failed")
	}
	providerSupported := s.RepoResolver.HasSecurityAlertCapability(repo.Repo)
	summary := db.SummarizeRepoSecurity(scans, alerts, providerSupported)

	alertResponses := make([]RepoSecurityAlertResponse, 0, len(alerts))
	for _, alert := range alerts {
		idents := make([]SecurityAlertIdentifierResponse, 0, len(alert.Identifiers))
		for _, ident := range alert.Identifiers {
			idents = append(idents, SecurityAlertIdentifierResponse{
				Type:  ident.Type,
				Value: ident.Value,
			})
		}
		alertResponses = append(alertResponses, RepoSecurityAlertResponse{
			ScannerID:              alert.ScannerID,
			ScannerName:            alert.ScannerName,
			Kind:                   alert.Kind,
			ExternalID:             alert.ExternalID,
			State:                  alert.State,
			Severity:               alert.Severity,
			Title:                  alert.Title,
			CVEID:                  alert.CVEID,
			AdvisoryID:             alert.AdvisoryID,
			Identifiers:            idents,
			PackageName:            alert.PackageName,
			PackageEcosystem:       alert.PackageEcosystem,
			ManifestPath:           alert.ManifestPath,
			VulnerableVersionRange: alert.VulnerableVersionRange,
			PatchedVersion:         alert.PatchedVersion,
			FixAvailable:           alert.FixAvailable,
			WebURL:                 alert.WebURL,
			CreatedAt:              optionalTimeString(alert.CreatedAt),
			UpdatedAt:              optionalTimeString(alert.UpdatedAt),
		})
	}

	return &ListRepoSecurityAlertsOutput{
		Body: RepoSecurityAlertsResponse{
			Summary: RepoSecuritySummaryFromDB(summary),
			Alerts:  alertResponses,
		},
	}, nil
}
