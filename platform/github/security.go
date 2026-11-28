package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v93/github"
	"go.kenn.io/forge/platform"
)

const (
	// ScannerIDDependabot identifies GitHub's native Dependabot alerts scanner.
	ScannerIDDependabot   = "github_dependabot"
	ScannerNameDependabot = "GitHub Dependabot"

	maxDependabotAlertPages = 50
)

// DependabotAlertAPI is the optional GitHub client surface for listing open
// Dependabot vulnerability alerts.
type DependabotAlertAPI interface {
	ListOpenDependabotAlerts(ctx context.Context, owner, repo string) ([]*gh.DependabotAlert, error)
}

// ListOpenDependabotAlerts fetches all open Dependabot alerts for a repository
// using GitHub's cursor-based pagination.
func (c *Client) ListOpenDependabotAlerts(
	ctx context.Context, owner, repo string,
) ([]*gh.DependabotAlert, error) {
	openState := "open"
	opts := &gh.ListAlertsOptions{
		State: &openState,
		ListCursorOptions: gh.ListCursorOptions{
			PerPage: 100,
		},
	}

	var all []*gh.DependabotAlert
	seenCursors := make(map[string]struct{})
	for pageNum := 1; pageNum <= maxDependabotAlertPages; pageNum++ {
		alerts, resp, err := c.gh.Dependabot.ListRepoAlerts(ctx, owner, repo, opts)
		c.trackRate(resp)
		if err != nil {
			return nil, mapGitHubDependabotError(c.platformHost, c.now, err)
		}
		all = append(all, alerts...)
		if resp == nil {
			break
		}
		if resp.After != "" {
			if _, repeated := seenCursors[resp.After]; repeated {
				return nil, platform.ProviderContract(
					platform.KindGitHub,
					c.platformHost,
					"dependabot_alerts_cursor",
					fmt.Errorf("dependabot alerts pagination repeated cursor %q", resp.After),
				)
			}
			seenCursors[resp.After] = struct{}{}
			opts.After = resp.After
			opts.ListOptions.Page = 0
			continue
		}
		if resp.NextPage > 0 && resp.NextPage > opts.ListOptions.Page {
			opts.ListOptions.Page = resp.NextPage
			opts.After = ""
			continue
		}
		return all, nil
	}

	return nil, &platform.Error{
		Code:         platform.ErrCodePageLimit,
		Provider:     platform.KindGitHub,
		PlatformHost: c.platformHost,
		Capability:   ScannerIDDependabot,
		Err:          fmt.Errorf("dependabot alerts for %s/%s exceeded %d pages", owner, repo, maxDependabotAlertPages),
	}
}

func mapGitHubDependabotError(host string, now func() time.Time, err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if now == nil {
		now = time.Now
	}
	if isDependabotDisabledError(err) {
		return platform.RepositoryFeatureDisabled(
			platform.KindGitHub,
			host,
			ScannerIDDependabot,
			err,
		)
	}
	mapped := mapGitHubReadError(host, now, "", err)
	if _, ok := errors.AsType[*platform.Error](mapped); ok {
		return mapped
	}
	if StatusCode(err) == http.StatusNotFound {
		return &platform.Error{
			Code:         platform.ErrCodeNotFound,
			Provider:     platform.KindGitHub,
			PlatformHost: host,
			Capability:   ScannerIDDependabot,
			Err:          err,
		}
	}
	return mapped
}

func isDependabotDisabledError(err error) bool {
	ghErr, ok := errors.AsType[*gh.ErrorResponse](err)
	if !ok || ghErr == nil || ghErr.Response == nil {
		return false
	}
	if ghErr.Response.StatusCode != http.StatusForbidden {
		return false
	}
	if ghErr.Response.Header.Get("X-RateLimit-Remaining") == "0" {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(ghErr.Message))
	if !strings.Contains(msg, "disabled") {
		return false
	}
	return strings.Contains(msg, "dependabot") || strings.Contains(msg, "vulnerability")
}

// SecurityScanners reports the security alert scanners this GitHub provider
// instance supports. Additional GitHub scanners (such as code scanning or
// secret scanning) plug in here without changing callers.
func (p *Provider) SecurityScanners() []platform.SecurityScannerDescriptor {
	if _, ok := p.client.(DependabotAlertAPI); !ok {
		return nil
	}
	return []platform.SecurityScannerDescriptor{
		{
			ID:   ScannerIDDependabot,
			Name: ScannerNameDependabot,
			Kind: platform.SecurityAlertKindDependency,
		},
	}
}

// ListOpenSecurityAlerts fetches open alerts from one GitHub security scanner.
func (p *Provider) ListOpenSecurityAlerts(
	ctx context.Context,
	ref platform.RepoRef,
	scannerID string,
) ([]platform.SecurityAlert, error) {
	switch scannerID {
	case ScannerIDDependabot:
		client, ok := p.client.(DependabotAlertAPI)
		if !ok {
			return nil, platform.UnsupportedCapability(platform.KindGitHub, p.host, "read_security_alerts")
		}
		rawAlerts, err := client.ListOpenDependabotAlerts(ctx, ref.Owner, ref.Name)
		if err != nil {
			return nil, mapGitHubDependabotError(p.host, p.now, err)
		}
		return NormalizeDependabotAlerts(ref, rawAlerts), nil
	default:
		return nil, platform.UnsupportedCapability(platform.KindGitHub, p.host, scannerID)
	}
}

// NormalizeDependabotAlerts converts GitHub Dependabot alerts into neutral
// open platform.SecurityAlert values, excluding fixed or dismissed alerts.
func NormalizeDependabotAlerts(ref platform.RepoRef, raw []*gh.DependabotAlert) []platform.SecurityAlert {
	alerts := make([]platform.SecurityAlert, 0, len(raw))
	for _, item := range raw {
		normalized, ok := NormalizeDependabotAlert(ref, item)
		if !ok {
			continue
		}
		alerts = append(alerts, normalized)
	}
	return alerts
}

// NormalizeDependabotAlert converts one GitHub Dependabot alert into a neutral
// SecurityAlert. Non-open or nil alerts return ok=false.
func NormalizeDependabotAlert(ref platform.RepoRef, alert *gh.DependabotAlert) (platform.SecurityAlert, bool) {
	if alert == nil {
		return platform.SecurityAlert{}, false
	}
	state := strings.ToLower(strings.TrimSpace(alert.GetState()))
	if state != "" && state != "open" {
		return platform.SecurityAlert{}, false
	}
	if state == "" {
		state = "open"
	}

	number := alert.GetNumber()
	externalID := ""
	if number > 0 {
		externalID = strconv.Itoa(number)
	}

	advisory := alert.GetSecurityAdvisory()
	vuln := alert.GetSecurityVulnerability()
	dep := alert.GetDependency()

	severityRaw := ""
	if vuln != nil && strings.TrimSpace(vuln.GetSeverity()) != "" {
		severityRaw = vuln.GetSeverity()
	} else if advisory != nil {
		severityRaw = advisory.GetSeverity()
	}
	severity := platform.NormalizeSecurityAlertSeverity(severityRaw)

	pkg := (*gh.VulnerabilityPackage)(nil)
	if dep != nil && dep.GetPackage() != nil {
		pkg = dep.GetPackage()
	} else if vuln != nil {
		pkg = vuln.GetPackage()
	}
	packageName := ""
	packageEcosystem := ""
	if pkg != nil {
		packageName = strings.TrimSpace(pkg.GetName())
		packageEcosystem = strings.TrimSpace(pkg.GetEcosystem())
	}

	manifestPath := ""
	if dep != nil {
		manifestPath = strings.TrimSpace(dep.GetManifestPath())
	}

	title := ""
	if advisory != nil {
		title = strings.TrimSpace(advisory.GetSummary())
	}
	if title == "" {
		switch {
		case packageName != "" && number > 0:
			title = fmt.Sprintf("Vulnerability in %s (#%d)", packageName, number)
		case packageName != "":
			title = fmt.Sprintf("Vulnerability in %s", packageName)
		case number > 0:
			title = fmt.Sprintf("Dependabot alert #%d", number)
		default:
			title = "Dependabot alert"
		}
	}

	cveID, advisoryID, identifiers := normalizeDependabotIdentifiers(advisory)
	if externalID == "" {
		if advisoryID != "" {
			externalID = advisoryID
		} else if cveID != "" {
			externalID = cveID
		} else {
			return platform.SecurityAlert{}, false
		}
	}

	vulnRange := ""
	patchedVersion := ""
	if vuln != nil {
		vulnRange = strings.TrimSpace(vuln.GetVulnerableVersionRange())
		if fpv := vuln.GetFirstPatchedVersion(); fpv != nil {
			patchedVersion = strings.TrimSpace(fpv.GetIdentifier())
		}
		if patchedVersion == "" {
			patchedVersion = strings.TrimSpace(vuln.GetPatchedVersions())
		}
	}

	var createdAt, updatedAt time.Time
	if ts := alert.GetCreatedAt().Time; !ts.IsZero() {
		createdAt = ts.UTC()
	}
	if ts := alert.GetUpdatedAt().Time; !ts.IsZero() {
		updatedAt = ts.UTC()
	}

	return platform.SecurityAlert{
		Repo:                   ref,
		ScannerID:              ScannerIDDependabot,
		ExternalID:             externalID,
		Kind:                   platform.SecurityAlertKindDependency,
		State:                  state,
		Severity:               severity,
		Title:                  title,
		CVEID:                  cveID,
		AdvisoryID:             advisoryID,
		Identifiers:            identifiers,
		PackageName:            packageName,
		PackageEcosystem:       packageEcosystem,
		ManifestPath:           manifestPath,
		VulnerableVersionRange: vulnRange,
		PatchedVersion:         patchedVersion,
		FixAvailable:           patchedVersion != "",
		WebURL:                 strings.TrimSpace(alert.GetHTMLURL()),
		CreatedAt:              createdAt,
		UpdatedAt:              updatedAt,
	}, true
}

func normalizeDependabotIdentifiers(
	advisory *gh.DependabotSecurityAdvisory,
) (cveID, advisoryID string, identifiers []platform.SecurityAlertIdentifier) {
	if advisory == nil {
		return "", "", nil
	}
	seen := make(map[string]struct{})
	add := func(idType, val string) {
		idType = strings.ToUpper(strings.TrimSpace(idType))
		val = strings.TrimSpace(val)
		if val == "" {
			return
		}
		if idType == "CVE" {
			val = strings.ToUpper(val)
			if cveID == "" {
				cveID = val
			}
		} else if idType == "GHSA" && advisoryID == "" {
			advisoryID = val
		}
		key := idType + ":" + strings.ToUpper(val)
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		identifiers = append(identifiers, platform.SecurityAlertIdentifier{
			Type:  idType,
			Value: val,
		})
	}

	add("CVE", advisory.GetCVEID())
	add("GHSA", advisory.GetGHSAID())
	for _, ident := range advisory.GetIdentifiers() {
		if ident == nil {
			continue
		}
		add(ident.GetType(), ident.GetValue())
	}
	return cveID, advisoryID, identifiers
}
