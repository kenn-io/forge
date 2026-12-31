// Package tangled reads repositories, pull requests, and issues from Tangled
// through its public API, an AT Protocol XRPC service.
//
// Every read is anonymous. Writes need an AT Protocol session, which belongs
// to Tangled's own CLI, so this package writes through that.
package tangled

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"sync"
	"time"

	"go.kenn.io/forge/platform"
)

const (
	apiURL       = "https://api.tangled.org/xrpc/"
	pageSize     = 1000
	maxPages     = 100
	maxBodyBytes = 64 << 20
)

var (
	_ platform.Provider           = (*Client)(nil)
	_ platform.RepositoryReader   = (*Client)(nil)
	_ platform.MergeRequestReader = (*Client)(nil)
	_ platform.IssueReader        = (*Client)(nil)
	_ platform.LabelReader        = (*Client)(nil)

	_ platform.WriteLoginChecker          = (*Client)(nil)
	_ platform.CommentMutator             = (*Client)(nil)
	_ platform.StateMutator               = (*Client)(nil)
	_ platform.MergeRequestContentMutator = (*Client)(nil)
	_ platform.IssueContentMutator        = (*Client)(nil)
)

type Client struct {
	http *http.Client
	rate platform.RateObserver
	cli  CLI

	mu    sync.Mutex
	repos map[string]repoMemory
}

// repoMemory holds what the last open-item lists learned about a repository.
// Tangled's lists carry only a patch count and label keys, so without it every
// sync would read the patches of every open pull request again.
type repoMemory struct {
	labels  map[string]platform.Label
	patches map[int]patchState
}

func NewClient(host string, transport http.RoundTripper, rate platform.RateObserver, cli CLI) (*Client, error) {
	if host != platform.DefaultTangledHost {
		return nil, &platform.Error{Code: platform.ErrCodeInvalidArgument, Provider: platform.KindTangled, Field: "platform_host", Err: fmt.Errorf("tangled requires %s", platform.DefaultTangledHost)}
	}
	if transport == nil {
		return nil, &platform.Error{Code: platform.ErrCodeInvalidArgument, Provider: platform.KindTangled, Field: "transport"}
	}
	if cli == nil {
		return nil, &platform.Error{Code: platform.ErrCodeInvalidArgument, Provider: platform.KindTangled, Field: "cli"}
	}
	return &Client{
		http:  &http.Client{Timeout: 30 * time.Second, Transport: transport},
		rate:  rate,
		cli:   cli,
		repos: make(map[string]repoMemory),
	}, nil
}

func (*Client) Platform() platform.Kind { return platform.KindTangled }
func (*Client) Host() string            { return platform.DefaultTangledHost }

func (*Client) Capabilities() platform.Capabilities {
	return platform.Capabilities{
		ReadRepositories: true, ReadMergeRequests: true, ReadIssues: true,
		ReadComments: true, ReadLabels: true,
		CommentMutation: true, StateMutation: true,
	}
}

// query runs an XRPC query and decodes its response.
func query[T any](ctx context.Context, c *Client, nsid string, params map[string]string) (T, error) {
	values := make(url.Values, len(params))
	for name, value := range params {
		values.Set(name, value)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL+nsid+"?"+values.Encode(), nil)
	if err != nil {
		var zero T
		return zero, err
	}
	return send[T](c, req)
}

// A link asks Tangled to attach one payload to each reference it finds at
// targets in a response.
type link struct {
	Source  string   `json:"source"`
	Type    string   `json:"type"`
	Targets []string `json:"targets,omitempty"`
}

const (
	accountSource = "org.tangled.actor.profile:.repo"
	accountType   = "blue.microcosm.identity.resolveMiniDoc"
	patchSource   = "org.tangled.review.patch:subject"
	countType     = "org.tangled.query.enrichResponse#count"
	repoSource    = "org.tangled.repo.manifest:."
	repoType      = "org.tangled.repo.defs#repoViewBasic"
)

func accounts(targets ...string) link {
	return link{Source: accountSource, Type: accountType, Targets: targets}
}

// sidecar holds attached payloads by reference, link source, and type.
type sidecar map[string]map[string]map[string]jsontext.Value

// handle returns the account's handle, or its DID when Tangled could not
// verify a handle for it.
func (s sidecar) handle(did string) string {
	var account struct {
		Handle string `json:"handle"`
	}
	if raw := s[did][accountSource][accountType]; len(raw) != 0 && json.Unmarshal(raw, &account) == nil {
		return handleOr(account.Handle, did)
	}
	return did
}

func (s sidecar) handles(dids []string) []string {
	handles := make([]string, 0, len(dids))
	for _, did := range dids {
		handles = append(handles, s.handle(did))
	}
	return handles
}

func (s sidecar) patchCount(ticketURI string) (int, error) {
	raw := s[ticketURI][patchSource][countType]
	if len(raw) == 0 {
		return 0, nil
	}
	var count int
	if err := json.Unmarshal(raw, &count); err != nil {
		return 0, contract("patch count", err)
	}
	return count, nil
}

func (s sidecar) repository(did string) (repoView, bool) {
	raw := s[did][repoSource][repoType]
	var view repoView
	if len(raw) == 0 || json.Unmarshal(raw, &view) != nil || view.Slug == "" || view.Owner.DID == "" {
		return repoView{}, false
	}
	return view, true
}

// enrich runs an XRPC query and has Tangled attach the linked payloads, which
// saves one request per author.
func enrich[T any](ctx context.Context, c *Client, nsid string, params map[string]any, links ...link) (T, sidecar, error) {
	var zero T
	body, err := json.Marshal(struct {
		XRPC   string         `json:"xrpc"`
		Params map[string]any `json:"params"`
		Enrich []link         `json:"enrich"`
	}{nsid, params, links})
	if err != nil {
		return zero, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL+"org.tangled.query.enrichResponse", bytes.NewReader(body))
	if err != nil {
		return zero, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := send[struct {
		Output T       `json:"output"`
		Data   sidecar `json:"data"`
	}](c, req)
	return response.Output, response.Data, err
}

type page[T any] struct {
	Items  []T    `json:"items"`
	Cursor string `json:"cursor"`
	Total  int    `json:"total"`
}

// enrichAll drains a paged list and merges the payloads of every page. Tangled
// leaves out records it cannot load and still answers 200, so a list can be
// shorter than the total, which it also returns.
func enrichAll[T any](ctx context.Context, c *Client, nsid string, params map[string]any, links ...link) ([]T, sidecar, int, error) {
	params["limit"] = pageSize
	var items []T
	merged := sidecar{}
	total := 0
	for range maxPages {
		next, data, err := enrich[page[T]](ctx, c, nsid, params, links...)
		if err != nil {
			return nil, nil, 0, err
		}
		if params["cursor"] == nil {
			total = next.Total
		}
		items = append(items, next.Items...)
		maps.Copy(merged, data)
		if next.Cursor == "" {
			return items, merged, total, nil
		}
		if next.Cursor == params["cursor"] {
			return nil, nil, 0, contract("cursor", errors.New("list repeated its cursor"))
		}
		params["cursor"] = next.Cursor
	}
	return nil, nil, 0, &platform.Error{Code: platform.ErrCodePageLimit, Provider: platform.KindTangled, PlatformHost: platform.DefaultTangledHost}
}

// enrichComplete drains a list whose missing records sync would treat as
// deleted. When Tangled left any out it returns an error with the rest.
func enrichComplete[T any](ctx context.Context, c *Client, nsid string, params map[string]any, links ...link) ([]T, sidecar, error) {
	items, data, total, err := enrichAll[T](ctx, c, nsid, params, links...)
	if err != nil {
		return nil, nil, err
	}
	if len(items) < total {
		return items, data, fmt.Errorf("tangled returned %d of %d records for %s", len(items), total, nsid)
	}
	return items, data, nil
}

func send[T any](c *Client, req *http.Request) (T, error) {
	var out T
	resp, err := c.http.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	c.observeRate(resp.StatusCode)
	if resp.StatusCode != http.StatusOK {
		return out, responseError(resp)
	}
	if err := json.UnmarshalRead(io.LimitReader(resp.Body, maxBodyBytes), &out); err != nil {
		return out, contract("response", err)
	}
	return out, nil
}

func responseError(resp *http.Response) error {
	var failure struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = json.Unmarshal(body, &failure)
	err := fmt.Errorf("tangled returned %d %s: %s", resp.StatusCode, failure.Error, failure.Message)
	var code platform.PlatformErrorCode
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		code = platform.ErrCodeInvalidArgument
	case http.StatusUnauthorized, http.StatusForbidden:
		code = platform.ErrCodePermissionDenied
	case http.StatusNotFound:
		code = platform.ErrCodeNotFound
	case http.StatusTooManyRequests:
		code = platform.ErrCodeRateLimited
	default:
		return err
	}
	return &platform.Error{Code: code, Provider: platform.KindTangled, PlatformHost: platform.DefaultTangledHost, Err: err}
}

// observeRate treats a 429 as exhaustion and a success as recovery. Tangled
// documents no rate-limit headers, so no quota is inferred.
func (c *Client) observeRate(status int) {
	if c.rate == nil {
		return
	}
	c.rate.RecordRequest()
	switch status {
	case http.StatusTooManyRequests:
		c.rate.UpdateFromRate(platform.Rate{Remaining: 0, Limit: -1})
	case http.StatusOK:
		c.rate.UpdateFromRate(platform.Rate{Remaining: -1, Limit: -1})
	}
}

func contract(field string, err error) error {
	return platform.ProviderContract(platform.KindTangled, platform.DefaultTangledHost, field, err)
}

func notFound(what string) error {
	return &platform.Error{Code: platform.ErrCodeNotFound, Provider: platform.KindTangled, PlatformHost: platform.DefaultTangledHost, Err: errors.New(what)}
}
