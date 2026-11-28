package security

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.kenn.io/forge/platform"
)

// ProviderScannerSource exposes every provider-native security scanner from a
// live platform.Registry.
type ProviderScannerSource struct {
	registry func() *platform.Registry
}

// NewProviderScannerSource creates a ScannerSource backed by a dynamic
// platform.Registry accessor.
func NewProviderScannerSource(registry func() *platform.Registry) *ProviderScannerSource {
	return &ProviderScannerSource{registry: registry}
}

func (s *ProviderScannerSource) ScannersFor(target Target) []Scanner {
	if s == nil || s.registry == nil {
		return nil
	}
	reg := s.registry()
	if reg == nil {
		return nil
	}
	reader, err := reg.SecurityScannerReader(target.Repo.Platform, target.Repo.Host)
	if err != nil {
		return nil
	}
	descriptors := reader.SecurityScanners()
	if len(descriptors) == 0 {
		return nil
	}
	scanners := make([]Scanner, 0, len(descriptors))
	for _, desc := range descriptors {
		scanners = append(scanners, &providerScanner{
			descriptor: Descriptor{
				ID:     desc.ID,
				Name:   desc.Name,
				Kind:   desc.Kind,
				Source: SourceProvider,
			},
			reader: reader,
		})
	}
	return scanners
}

type providerScanner struct {
	descriptor Descriptor
	reader     platform.SecurityScannerReader
}

func (p *providerScanner) Descriptor() Descriptor {
	return p.descriptor
}

func (p *providerScanner) AppliesTo(_ Target) bool {
	return p.reader != nil
}

func (p *providerScanner) Scan(ctx context.Context, target Target) ScanResult {
	alerts, err := p.reader.ListOpenSecurityAlerts(ctx, target.Repo, p.descriptor.ID)
	scannedAt := time.Now().UTC()
	if err == nil {
		return ScanResult{
			Status:    StatusOK,
			Alerts:    alerts,
			ScannedAt: scannedAt,
		}
	}

	status, reason := classifyProviderScanError(target.Repo.Platform, p.descriptor, err)
	return ScanResult{
		Status:       status,
		StatusReason: reason,
		ScannedAt:    scannedAt,
		Err:          err,
	}
}

func classifyProviderScanError(
	kind platform.Kind,
	desc Descriptor,
	err error,
) (ScanStatus, string) {
	switch {
	case errors.Is(err, platform.ErrRepositoryFeatureDisabled):
		return StatusDisabled, fmt.Sprintf("%s alerts are disabled for this repository.", desc.Name)
	case errors.Is(err, platform.ErrPermissionDenied):
		if kind == platform.KindGitHub && desc.ID == "github_dependabot" {
			return StatusPermissionDenied, fmt.Sprintf(
				"%s access denied. Fine-grained tokens and GitHub Apps require Dependabot alerts: read permission (classic tokens require security_events).",
				desc.Name,
			)
		}
		return StatusPermissionDenied, fmt.Sprintf("%s access denied by provider credentials.", desc.Name)
	case errors.Is(err, platform.ErrUnsupportedCapability):
		return StatusUnsupported, fmt.Sprintf("%s is not supported by this provider.", desc.Name)
	case errors.Is(err, platform.ErrRateLimited):
		return StatusError, fmt.Sprintf("%s sync deferred by provider rate limit.", desc.Name)
	case errors.Is(err, platform.ErrNotFound):
		if kind == platform.KindGitHub && desc.ID == "github_dependabot" {
			return StatusPermissionDenied, fmt.Sprintf(
				"%s alerts endpoint was not accessible. Check repository access and Dependabot alerts: read permission.",
				desc.Name,
			)
		}
		return StatusError, fmt.Sprintf("%s alerts endpoint returned not found.", desc.Name)
	default:
		return StatusError, err.Error()
	}
}
