package platform

import (
	"strings"
	"time"
)

// SecurityAlertKind classifies the source family of a security alert so
// dependency vulnerabilities, code scanning alerts, secret scanning alerts,
// and custom detectors remain distinguishable in storage and UI.
type SecurityAlertKind string

const (
	SecurityAlertKindDependency     SecurityAlertKind = "dependency"
	SecurityAlertKindCodeScanning   SecurityAlertKind = "code_scanning"
	SecurityAlertKindSecretScanning SecurityAlertKind = "secret_scanning"
	SecurityAlertKindOther          SecurityAlertKind = "other"
)

// SecurityAlertSeverity is the normalized severity level of a security alert.
type SecurityAlertSeverity string

const (
	SecurityAlertSeverityCritical SecurityAlertSeverity = "critical"
	SecurityAlertSeverityHigh     SecurityAlertSeverity = "high"
	SecurityAlertSeverityMedium   SecurityAlertSeverity = "medium"
	SecurityAlertSeverityLow      SecurityAlertSeverity = "low"
	SecurityAlertSeverityUnknown  SecurityAlertSeverity = "unknown"
)

// NormalizeSecurityAlertSeverity maps provider-specific severity labels (such
// as GitHub advisory "moderate") onto the canonical severity scale.
func NormalizeSecurityAlertSeverity(raw string) SecurityAlertSeverity {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "critical":
		return SecurityAlertSeverityCritical
	case "high":
		return SecurityAlertSeverityHigh
	case "medium", "moderate":
		return SecurityAlertSeverityMedium
	case "low":
		return SecurityAlertSeverityLow
	default:
		return SecurityAlertSeverityUnknown
	}
}

// SecurityAlertSeverityRank returns a numeric sort rank where higher values
// represent more urgent severities.
func SecurityAlertSeverityRank(severity SecurityAlertSeverity) int {
	switch NormalizeSecurityAlertSeverity(string(severity)) {
	case SecurityAlertSeverityCritical:
		return 4
	case SecurityAlertSeverityHigh:
		return 3
	case SecurityAlertSeverityMedium:
		return 2
	case SecurityAlertSeverityLow:
		return 1
	default:
		return 0
	}
}

// SecurityAlertIdentifier records one advisory or rule identifier attached to
// a security alert (for example CVE or GHSA).
type SecurityAlertIdentifier struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

// SecurityScannerDescriptor describes a single provider-native security
// scanner exposed through SecurityScannerReader.
type SecurityScannerDescriptor struct {
	ID   string
	Name string
	Kind SecurityAlertKind
}

// SecurityAlert is a provider- and scanner-neutral open security finding for a
// repository.
type SecurityAlert struct {
	Repo                   RepoRef
	ScannerID              string
	ExternalID             string
	Kind                   SecurityAlertKind
	State                  string
	Severity               SecurityAlertSeverity
	Title                  string
	CVEID                  string
	AdvisoryID             string
	Identifiers            []SecurityAlertIdentifier
	PackageName            string
	PackageEcosystem       string
	ManifestPath           string
	VulnerableVersionRange string
	PatchedVersion         string
	FixAvailable           bool
	WebURL                 string
	CreatedAt              time.Time
	UpdatedAt              time.Time
}
