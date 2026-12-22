package gitealike

import (
	"context"
	"net/http"
	"strconv"

	"go.kenn.io/forge/platform"
)

// ReadCurrentStatusPage reads the newest report of each check on a commit,
// decoded into the SDK's status type. Only the server can choose the newest
// report: since 1.27.0 Gitea tracks same-named checks from different workflows
// separately and does not say so in the statuses it returns. Other servers merge
// them into one check. The SDKs cannot page this endpoint, and not every server
// version sends a Link header for it.
func ReadCurrentStatusPage[T any](
	ctx context.Context,
	client *http.Client,
	baseURL string,
	ref platform.RepoRef,
	sha string,
	opts PageOptions,
) ([]T, Page, error) {
	var combined struct {
		TotalCount int `json:"total_count"`
		Statuses   []T `json:"statuses"`
	}
	header, err := readRepositoryPage(
		ctx, client, baseURL, ref, opts, "commit status", &combined,
		"commits", sha, "status",
	)
	if err != nil {
		return nil, Page{}, err
	}
	// The server may return fewer items than requested on every page, so a
	// short page is not the last one. Without a total, read until a page is empty.
	total, totalErr := strconv.Atoi(header.Get("X-Total-Count"))
	// Forgejo 18 pages a list it does not sort. Its body counts the whole list,
	// while servers that page newest first count only the page.
	page := Page{Total: total, NewestFirst: combined.TotalCount <= len(combined.Statuses)}
	if count := len(combined.Statuses); count > 0 && (totalErr != nil || opts.Page*count < total) {
		page.Next = opts.Page + 1
	}
	return combined.Statuses, page, nil
}
