package security

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.kenn.io/forge/platform"
)

// Registry holds statically registered scanners and dynamic ScannerSources.
// Scanners run independently per repository so one scanner's failure or
// missing permission never hides another scanner's results.
type Registry struct {
	mu       sync.RWMutex
	scanners []Scanner
	byID     map[string]Scanner
	sources  []ScannerSource
	now      func() time.Time
}

// NewRegistry creates a Registry initialized with any static scanners.
func NewRegistry(scanners ...Scanner) (*Registry, error) {
	r := &Registry{
		byID: make(map[string]Scanner, len(scanners)),
		now:  time.Now,
	}
	for _, scanner := range scanners {
		if err := r.Register(scanner); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// SetClock overrides the clock used to stamp ScannedAt when a scanner omits it.
func (r *Registry) SetClock(now func() time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now == nil {
		r.now = time.Now
		return
	}
	r.now = now
}

// Register adds a static pluggable scanner to the registry.
func (r *Registry) Register(scanner Scanner) error {
	if scanner == nil {
		return errors.New("security scanner cannot be nil")
	}
	desc := normalizeDescriptor(scanner.Descriptor())
	if desc.ID == "" {
		return errors.New("security scanner ID is required")
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byID == nil {
		r.byID = make(map[string]Scanner)
	}
	if _, exists := r.byID[desc.ID]; exists {
		return fmt.Errorf("security scanner %q is already registered", desc.ID)
	}
	r.scanners = append(r.scanners, scanner)
	r.byID[desc.ID] = scanner
	return nil
}

// RegisterSource adds a dynamic scanner source (such as a provider registry).
func (r *Registry) RegisterSource(source ScannerSource) {
	if source == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sources = append(r.sources, source)
}

// ScannersFor returns every scanner applicable to target in deterministic
// order, deduplicated by scanner ID (dynamic sources first, then static
// scanners).
func (r *Registry) ScannersFor(target Target) []Scanner {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	sources := append([]ScannerSource(nil), r.sources...)
	static := append([]Scanner(nil), r.scanners...)
	r.mu.RUnlock()

	seen := make(map[string]struct{})
	var applicable []Scanner
	add := func(scanner Scanner) {
		if scanner == nil {
			return
		}
		desc := normalizeDescriptor(scanner.Descriptor())
		if desc.ID == "" {
			return
		}
		if _, dup := seen[desc.ID]; dup {
			return
		}
		if !scanner.AppliesTo(target) {
			return
		}
		seen[desc.ID] = struct{}{}
		applicable = append(applicable, scanner)
	}

	for _, source := range sources {
		for _, scanner := range source.ScannersFor(target) {
			add(scanner)
		}
	}
	for _, scanner := range static {
		add(scanner)
	}
	return applicable
}

// ScanRepository runs every applicable scanner for target and returns each
// scanner's normalized run outcome.
func (r *Registry) ScanRepository(ctx context.Context, target Target) []ScannerRun {
	if r == nil {
		return nil
	}
	scanners := r.ScannersFor(target)
	if len(scanners) == 0 {
		return nil
	}

	r.mu.RLock()
	nowFn := r.now
	r.mu.RUnlock()
	if nowFn == nil {
		nowFn = time.Now
	}

	runs := make([]ScannerRun, 0, len(scanners))
	for _, scanner := range scanners {
		if ctx.Err() != nil {
			break
		}
		desc := normalizeDescriptor(scanner.Descriptor())
		res := scanner.Scan(ctx, target)
		if res.ScannedAt.IsZero() {
			res.ScannedAt = nowFn().UTC()
		} else {
			res.ScannedAt = res.ScannedAt.UTC()
		}
		if res.Status == "" {
			if res.Err != nil {
				res.Status = StatusError
			} else {
				res.Status = StatusOK
			}
		}
		if res.Status == StatusOK {
			res.Alerts = normalizeAlerts(desc, target.Repo, res.Alerts)
		}
		runs = append(runs, ScannerRun{
			Descriptor: desc,
			Result:     res,
		})
	}
	return runs
}

func normalizeAlerts(
	desc Descriptor,
	ref platform.RepoRef,
	raw []platform.SecurityAlert,
) []platform.SecurityAlert {
	alerts := make([]platform.SecurityAlert, 0, len(raw))
	for _, alert := range raw {
		state := strings.ToLower(strings.TrimSpace(alert.State))
		if state != "" && state != "open" {
			continue
		}
		alert.State = "open"
		if alert.Repo.Platform == "" {
			alert.Repo = ref
		}
		if strings.TrimSpace(alert.ScannerID) == "" {
			alert.ScannerID = desc.ID
		}
		if alert.Kind == "" {
			alert.Kind = desc.Kind
		}
		alert.Severity = platform.NormalizeSecurityAlertSeverity(string(alert.Severity))
		alert.CVEID = strings.ToUpper(strings.TrimSpace(alert.CVEID))
		alert.PatchedVersion = strings.TrimSpace(alert.PatchedVersion)
		alert.FixAvailable = alert.FixAvailable || alert.PatchedVersion != ""
		if !alert.CreatedAt.IsZero() {
			alert.CreatedAt = alert.CreatedAt.UTC()
		}
		if !alert.UpdatedAt.IsZero() {
			alert.UpdatedAt = alert.UpdatedAt.UTC()
		}
		alerts = append(alerts, alert)
	}
	return alerts
}
