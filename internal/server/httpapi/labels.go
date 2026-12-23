package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
)

// LabelNames trims label names and drops blanks.
func LabelNames(names []string) []string {
	var out []string
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// ResolveLabelNames checks the full replacement for malformed names, but only
// checks requested additions against the catalog. Other labels came from the host.
func ResolveLabelNames(ctx context.Context, database *db.DB, syncer *ghclient.Syncer, repo db.Repo, names, checkCatalog []string) ([]string, error) {
	if names == nil {
		return nil, Validation("body.labels", "labels must be an array")
	}
	seen := make(map[string]struct{}, len(names))
	resolved := make([]string, 0, len(names))
	for _, raw := range names {
		label := strings.TrimSpace(raw)
		if label == "" {
			return nil, Validation("body.labels", "label names must not be empty")
		}
		if _, ok := seen[label]; ok {
			return nil, Validation("body.labels", fmt.Sprintf("duplicate label %q", label))
		}
		seen[label] = struct{}{}
		resolved = append(resolved, label)
	}

	requested := LabelNames(checkCatalog)
	if len(requested) == 0 {
		return resolved, nil
	}
	catalog, freshness, err := database.ListRepoLabelCatalog(ctx, repo.ID)
	if err != nil {
		return nil, Internal("list repo labels failed")
	}
	if syncer != nil && (freshness.CheckedAt == nil || freshness.CheckedAt.Before(time.Now().Add(-10*time.Minute))) {
		_ = syncer.RefreshRepoLabelCatalog(ctx, repo)
		catalog, _, err = database.ListRepoLabelCatalog(ctx, repo.ID)
		if err != nil {
			return nil, Internal("list repo labels failed")
		}
	}
	catalogByName := make(map[string]struct{}, len(catalog))
	for _, label := range catalog {
		catalogByName[label.Name] = struct{}{}
	}
	for _, label := range requested {
		if _, ok := catalogByName[label]; !ok {
			return nil, NewProblem(
				http.StatusBadRequest, CodeValidationError,
				fmt.Sprintf("label %q is not in the repository label catalog", label),
				map[string]any{"field": "body.labels", "label": label},
			)
		}
	}
	return resolved, nil
}
