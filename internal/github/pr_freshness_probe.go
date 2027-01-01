package github

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/forge/internal/tokenauth"
)

// prFreshnessBatchSize is how many items one probe request asks about.
// A complete drain probe of 25 PRs costs about 8 GraphQL points, measured live.
const prFreshnessBatchSize = 25

const conversationCommentFreshnessFields = `
  comments(first: 100, orderBy: {field: UPDATED_AT, direction: DESC}) {
    totalCount
    nodes { updatedAt isMinimized minimizedReason }
  }`

// prCommonFreshnessFields is shared by the watched and drain probes. Comments
// come most recently updated first, so an edit or a moderation on a recent
// comment is in the page. The base commit catches a base push that changes
// nothing else. Auto-merge catches external toggles that leave updatedAt
// unchanged. The check counts change as checks start and finish.
const prCommonFreshnessFields = `
  updatedAt
  state
  headRefOid
  baseRefOid
  mergeStateStatus
  autoMergeRequest { enabledAt enabledBy { login } }` + conversationCommentFreshnessFields + `
  reviews(last: 50) { totalCount nodes { updatedAt state } }
  commits(last: 1) {
    nodes {
      commit {
        oid
        statusCheckRollup {
          state
          contexts(first: 1) {
            totalCount
            checkRunCountsByState { state count }
            statusContextCountsByState { state count }
          }
        }
      }
    }
  }`

const prFreshnessFields = prCommonFreshnessFields + `
  reviewThreads(first: 100) { totalCount nodes { isResolved isOutdated } }`

const prCompleteFreshnessFields = prCommonFreshnessFields + `
  reviewDecision
  reviewThreads(first: 25) {
    totalCount
    nodes {
      isResolved isOutdated path line startLine originalLine originalStartLine diffSide startDiffSide
      comments(first: 100) {
        totalCount
        nodes { updatedAt isMinimized minimizedReason }
      }
    }
  }`

const issueFreshnessFields = `
  updatedAt
  state` + conversationCommentFreshnessFields

// PullRequestFreshnessRef names a pull request or issue for a freshness probe.
type PullRequestFreshnessRef struct {
	Owner   string
	Name    string
	Number  int
	IsIssue bool
}

// PullRequestFreshness is one probe answer. Fingerprint covers every probed
// field; equal fingerprints mean nothing a detail read refreshes has changed.
// It is empty while GitHub is still computing mergeability, which can resolve
// without any other field changing, so it never vouches then.
type PullRequestFreshness struct {
	Fingerprint string
	Overflow    bool
	UpdatedAt   time.Time
	State       string
	HeadSHA     string
	BaseSHA     string
	// CIState is the head commit's rollup in Forge's stored terms:
	// "success", "failure", "pending", or empty for no checks.
	CIState string
}

// FetchPullRequestFreshness probes each pull request, up to
// prFreshnessBatchSize per GraphQL request. A pull request is absent from
// the result when GitHub could not resolve it.
func (g *GraphQLFetcher) FetchPullRequestFreshness(
	ctx context.Context, refs []PullRequestFreshnessRef,
) (map[PullRequestFreshnessRef]PullRequestFreshness, error) {
	return g.fetchFreshness(ctx, refs, prFreshnessFields, false)
}

func (g *GraphQLFetcher) fetchFreshness(
	ctx context.Context, refs []PullRequestFreshnessRef, fields string, complete bool,
) (map[PullRequestFreshnessRef]PullRequestFreshness, error) {
	return g.fetchFreshnessBatches(ctx, refs, fields, complete, nil)
}

func (g *GraphQLFetcher) fetchFreshnessBatches(
	ctx context.Context, refs []PullRequestFreshnessRef, fields string, complete bool,
	runBatch func(context.Context, []PullRequestFreshnessRef, func(context.Context) error) error,
) (map[PullRequestFreshnessRef]PullRequestFreshness, error) {
	if g == nil || g.httpClient == nil {
		return nil, errors.ErrUnsupported
	}
	// Credentials route by owner, so each request covers one owner.
	sorted := slices.Clone(refs)
	slices.SortStableFunc(sorted, func(a, b PullRequestFreshnessRef) int {
		return strings.Compare(strings.ToLower(a.Owner), strings.ToLower(b.Owner))
	})
	out := make(map[PullRequestFreshnessRef]PullRequestFreshness, len(refs))
	for start := 0; start < len(sorted); {
		owner := sorted[start].Owner
		end := start + 1
		for end < len(sorted) && end-start < prFreshnessBatchSize &&
			strings.EqualFold(sorted[end].Owner, owner) {
			end++
		}
		ownerCtx := tokenauth.WithGitHubOwner(ctx, owner)
		batch := sorted[start:end]
		fetch := func(ctx context.Context) error {
			return g.fetchPullRequestFreshnessBatch(ctx, batch, out, fields, complete)
		}
		var err error
		if runBatch != nil {
			err = runBatch(ownerCtx, batch, fetch)
		} else {
			err = fetch(ownerCtx)
		}
		if err != nil {
			return out, err
		}
		start = end
	}
	return out, nil
}

func (g *GraphQLFetcher) fetchPullRequestFreshnessBatch(
	ctx context.Context, batch []PullRequestFreshnessRef, out map[PullRequestFreshnessRef]PullRequestFreshness, fields string, complete bool,
) error {
	query, variables := prFreshnessQuery(batch, fields)
	decoded, err := g.fetchBatch(ctx, query, variables)
	if err != nil {
		return fmt.Errorf("probe pull request freshness: %w", err)
	}
	for _, gqlErr := range decoded.Errors {
		// NOT_FOUND fails only its own alias; anything else, such as a
		// rate limit or a schema the host rejects, fails the whole batch.
		if gqlErr.Type != "NOT_FOUND" {
			return fmt.Errorf("probe pull request freshness: %s", gqlErr.Message)
		}
	}
	for i, ref := range batch {
		if freshness, ok := decodePullRequestFreshness(decoded.Data["pr"+strconv.Itoa(i)], ref.IsIssue, complete); ok {
			out[ref] = freshness
		}
	}
	return nil
}

func prFreshnessQuery(batch []PullRequestFreshnessRef, fragment string) (string, map[string]any) {
	var params, fields strings.Builder
	hasPR, hasIssue := false, false
	variables := make(map[string]any, 3*len(batch))
	for i, ref := range batch {
		n := strconv.Itoa(i)
		if i > 0 {
			params.WriteString(", ")
		}
		fmt.Fprintf(&params, "$o%[1]s: String!, $n%[1]s: String!, $p%[1]s: Int!", n)
		kind, selection := "pullRequest", "Freshness"
		if ref.IsIssue {
			kind, selection = "issue", "IssueFreshness"
			hasIssue = true
		} else {
			hasPR = true
		}
		fmt.Fprintf(&fields,
			"  pr%[1]s: repository(owner: $o%[1]s, name: $n%[1]s) { %[2]s(number: $p%[1]s) { ...%[3]s } }\n", n, kind, selection)
		variables["o"+n] = ref.Owner
		variables["n"+n] = ref.Name
		variables["p"+n] = ref.Number
	}
	query := "query(" + params.String() + ") {\n" + fields.String() + "}\n"
	if hasPR {
		query += "fragment Freshness on PullRequest {" + fragment + "\n}\n"
	}
	if hasIssue {
		query += "fragment IssueFreshness on Issue {" + issueFreshnessFields + "\n}\n"
	}
	return query, variables
}

// decodePullRequestFreshness reads one alias's pull request or issue. The
// fingerprint hashes it in canonical JSON, so the same state always hashes
// the same.
func decodePullRequestFreshness(alias jsontext.Value, isIssue, complete bool) (PullRequestFreshness, bool) {
	var repository struct {
		PullRequest jsontext.Value `json:"pullRequest"`
		Issue       jsontext.Value `json:"issue"`
	}
	if len(alias) == 0 || json.Unmarshal(alias, &repository) != nil {
		return PullRequestFreshness{}, false
	}
	item := repository.PullRequest
	if isIssue {
		item = repository.Issue
	}
	if len(item) == 0 || string(item) == "null" {
		return PullRequestFreshness{}, false
	}
	var pr struct {
		UpdatedAt        time.Time `json:"updatedAt"`
		State            string    `json:"state"`
		HeadRefOid       string    `json:"headRefOid"`
		BaseRefOid       string    `json:"baseRefOid"`
		MergeStateStatus string    `json:"mergeStateStatus"`
		Comments         struct {
			TotalCount int `json:"totalCount"`
		} `json:"comments"`
		ReviewThreads struct {
			TotalCount int `json:"totalCount"`
			Nodes      []struct {
				Comments struct {
					TotalCount int `json:"totalCount"`
				} `json:"comments"`
			} `json:"nodes"`
		} `json:"reviewThreads"`
		Commits struct {
			Nodes []struct {
				Commit struct {
					StatusCheckRollup *struct {
						State string `json:"state"`
					} `json:"statusCheckRollup"`
				} `json:"commit"`
			} `json:"nodes"`
		} `json:"commits"`
	}
	if json.Unmarshal(item, &pr) != nil {
		return PullRequestFreshness{}, false
	}
	freshness := PullRequestFreshness{
		UpdatedAt: pr.UpdatedAt,
		State:     pr.State,
		HeadSHA:   pr.HeadRefOid,
		BaseSHA:   pr.BaseRefOid,
	}
	for _, node := range pr.Commits.Nodes {
		if rollup := node.Commit.StatusCheckRollup; rollup != nil {
			freshness.CIState = rollupCIState(rollup.State)
		}
	}
	if complete || isIssue {
		if pr.Comments.TotalCount > 100 || pr.ReviewThreads.TotalCount > 25 {
			freshness.Overflow = true
			return freshness, true
		}
		for _, thread := range pr.ReviewThreads.Nodes {
			if thread.Comments.TotalCount > 100 {
				freshness.Overflow = true
				return freshness, true
			}
		}
	}
	if !isIssue && (pr.MergeStateStatus == "" || pr.MergeStateStatus == "UNKNOWN") {
		return freshness, true
	}
	canonical := item.Clone()
	if canonical.Canonicalize() != nil {
		return freshness, true
	}
	sum := sha256.Sum256(canonical)
	freshness.Fingerprint = hex.EncodeToString(sum[:])
	return freshness, true
}

func rollupCIState(state string) string {
	switch state {
	case "SUCCESS":
		return "success"
	case "FAILURE", "ERROR":
		return "failure"
	case "PENDING", "EXPECTED":
		return "pending"
	default:
		return ""
	}
}

type graphQLBatch struct {
	Data   map[string]jsontext.Value `json:"data"`
	Errors []struct {
		Type    string `json:"type"`
		Message string `json:"message"`
		Path    []any  `json:"path"`
	} `json:"errors"`
}

func (g *GraphQLFetcher) fetchBatch(ctx context.Context, query string, variables map[string]any) (graphQLBatch, error) {
	var decoded graphQLBatch
	if g.httpClient == nil {
		return decoded, errors.ErrUnsupported
	}
	payload, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return decoded, fmt.Errorf("encode GraphQL batch query: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.endpoint, bytes.NewReader(payload))
	if err != nil {
		return decoded, fmt.Errorf("build GraphQL batch request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.httpClient.Do(req)
	if err != nil {
		return decoded, fmt.Errorf("probe GraphQL batch: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return decoded, fmt.Errorf("read GraphQL batch response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return decoded, fmt.Errorf("probe GraphQL batch: HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return decoded, fmt.Errorf("decode GraphQL batch response: %w", err)
	}
	return decoded, nil
}
