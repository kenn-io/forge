// Package security provides a pluggable security scanner and detector
// framework for repositories. Provider-native feeds (such as GitHub Dependabot
// alerts or future code/secret scanning), local clone analyzers, and external
// detectors all implement Scanner and register in Registry so storage, sync,
// APIs, and UI stay scanner-agnostic.
package security

import (
	"context"
	"strings"
	"time"

	"go.kenn.io/forge/platform"
)

// ScanStatus classifies the outcome of one scanner execution for a repository.
type ScanStatus string

const (
	StatusOK               ScanStatus = "ok"
	StatusUnsupported      ScanStatus = "unsupported"
	StatusPermissionDenied ScanStatus = "permission_denied"
	StatusDisabled         ScanStatus = "disabled"
	StatusError            ScanStatus = "error"
)

// SourceKind identifies where a scanner runs.
const (
	SourceProvider = "provider"
	SourceLocal    = "local"
	SourceExternal = "external"
)

// Descriptor identifies one pluggable security scanner or detector.
type Descriptor struct {
	ID          string
	Name        string
	Kind        platform.SecurityAlertKind
	Source      string
	Description string
}

// Target describes the repository being scanned. ClonePath is populated when
// a local managed clone is available for clone-based detectors.
type Target struct {
	RepoID    int64
	Repo      platform.RepoRef
	ClonePath string
}

// ScanResult is the outcome of running one Scanner against a Target.
type ScanResult struct {
	Status       ScanStatus
	StatusReason string
	Alerts       []platform.SecurityAlert
	ScannedAt    time.Time
	// Err preserves the underlying error for callers that need typed inspection
	// (such as budget waits or cancellation) without parsing StatusReason.
	Err error
}

// ScannerRun pairs a scanner's descriptor with its execution result.
type ScannerRun struct {
	Descriptor Descriptor
	Result     ScanResult
}

// Scanner is implemented by every pluggable security scanner or detector.
type Scanner interface {
	Descriptor() Descriptor
	AppliesTo(target Target) bool
	Scan(ctx context.Context, target Target) ScanResult
}

// ScannerSource dynamically resolves scanners applicable to a target
// repository (for example, provider-native scanners from a platform.Registry).
type ScannerSource interface {
	ScannersFor(target Target) []Scanner
}

// FuncScanner adapts a plain function into a Scanner for lightweight custom
// detectors and tests.
type FuncScanner struct {
	Desc      Descriptor
	AppliesFn func(target Target) bool
	ScanFn    func(ctx context.Context, target Target) ScanResult
}

func (f FuncScanner) Descriptor() Descriptor {
	return f.Desc
}

func (f FuncScanner) AppliesTo(target Target) bool {
	if f.AppliesFn == nil {
		return true
	}
	return f.AppliesFn(target)
}

func (f FuncScanner) Scan(ctx context.Context, target Target) ScanResult {
	if f.ScanFn == nil {
		return ScanResult{Status: StatusError, StatusReason: "scanner has no scan function"}
	}
	return f.ScanFn(ctx, target)
}

func normalizeDescriptor(desc Descriptor) Descriptor {
	desc.ID = strings.TrimSpace(desc.ID)
	desc.Name = strings.TrimSpace(desc.Name)
	if desc.Name == "" {
		desc.Name = desc.ID
	}
	if desc.Kind == "" {
		desc.Kind = platform.SecurityAlertKindOther
	}
	if strings.TrimSpace(desc.Source) == "" {
		desc.Source = SourceExternal
	}
	return desc
}
