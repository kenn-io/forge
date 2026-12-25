// Package externalcontext executes configured PR context commands.
package externalcontext

import (
	"errors"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/forge/platform"
)

// PullRequest is the pull request an external context command reads. Its
// JSON encoding, sent to adapters, is PullRequestJSON.
type PullRequest struct {
	Provider     string                 `json:"provider"`
	PlatformHost string                 `json:"platform_host"`
	RepoKey      platform.RepositoryKey `json:"-" repokey:"platform_repo_id,bitbucket_repository_uuid,tangled_repository_did"`
	RepoPath     string                 `json:"repo_path"`
	Number       int                    `json:"number"`
	URL          string                 `json:"url"`
	State        string                 `json:"state"`
	HeadSHA      string                 `json:"head_sha"`
	BaseSHA      string                 `json:"base_sha"`
}

func (r PullRequest) MarshalJSON() ([]byte, error) {
	type plain PullRequest
	return platform.MarshalKeyedJSON(plain(r))
}

func (r *PullRequest) UnmarshalJSON(data []byte) error {
	type plain PullRequest
	return platform.UnmarshalKeyedJSON(data, (*plain)(r))
}

type ExternalContextSourceInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type ExternalContextResult struct {
	Card *ExternalContextCard `json:"card"`
}

// ExternalContextRecommendation is advisory text, independent of card actions.
type ExternalContextRecommendation struct {
	Verdict string `json:"verdict" enum:"Merge,Hold"`
	Reason  string `json:"reason" minLength:"1" maxLength:"512"`
}

type ExternalContextCard struct {
	Recommendation      *ExternalContextRecommendation `json:"recommendation,omitzero"`
	Status              string                         `json:"status" enum:"neutral,pending,success,warning,error"`
	Summary             string                         `json:"summary"`
	Markdown            string                         `json:"markdown,omitempty"`
	ResultHeadSHA       string                         `json:"result_head_sha,omitempty"`
	Actions             []ExternalContextAction        `json:"actions,omitempty"`
	RefreshAfterSeconds int                            `json:"refresh_after_seconds,omitempty"`
}

// A source returns null when it does not apply to the pull request.
func (*ExternalContextCard) TransformSchema(_ huma.Registry, schema *huma.Schema) *huma.Schema {
	schema.Nullable = true
	return schema
}

type ExternalContextAction struct {
	ID             string                      `json:"id"`
	Label          string                      `json:"label"`
	DisabledReason string                      `json:"disabled_reason,omitempty"`
	Input          *ExternalContextActionInput `json:"input,omitzero"`
}

// ExternalContextActionInput asks the user for text before submitting the action.
type ExternalContextActionInput struct {
	Placeholder string `json:"placeholder,omitempty"`
	MaxLength   int    `json:"max_length,omitzero" minimum:"1" maximum:"16384"`
}

var (
	ErrUnknownSource   = errors.New("external context source not found")
	ErrTimeout         = errors.New("external context command timed out")
	ErrOutputLimit     = errors.New("external context command exceeded its output limit")
	ErrInvalidResponse = errors.New("external context command returned an invalid response")
	ErrInvocation      = errors.New("external context command failed")
	ErrClosed          = errors.New("external context runner is closed")
)
