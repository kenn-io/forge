package issueapi

import (
	"time"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
)

type IssueResponse struct {
	db.Issue
	AuthorAccountID         string                     `json:"AuthorAccountID,omitempty"`
	Repo                    httpapi.RepoRefResponse    `json:"repo"`
	PlatformHost            string                     `json:"platform_host"`
	RepoOwner               string                     `json:"repo_owner"`
	RepoName                string                     `json:"repo_name"`
	Workspace               *workspaceapi.WorkspaceRef `json:"workspace,omitempty"`
	LastWorkspaceActivityAt string                     `json:"last_workspace_activity_at,omitempty" format:"date-time"`
	DetailLoaded            bool                       `json:"detail_loaded"`
	DetailFetchedAt         string                     `json:"detail_fetched_at,omitempty"`
	SearchScore             *float32                   `json:"search_score,omitempty" doc:"Similarity to q when semantic is set; compare only within one response."`
	// WorkspaceRecencyAt is the workspace activity this server's list ordered
	// the row by, or zero when it counted none. It never leaves this server.
	WorkspaceRecencyAt time.Time `json:"-"`
}

type IssueDetailResponse struct {
	Issue           *db.Issue                  `json:"issue"`
	Events          []db.IssueEvent            `json:"events"`
	Repo            httpapi.RepoRefResponse    `json:"repo"`
	PlatformHost    string                     `json:"platform_host"`
	RepoOwner       string                     `json:"repo_owner"`
	RepoName        string                     `json:"repo_name"`
	DetailLoaded    bool                       `json:"detail_loaded"`
	DetailFetchedAt string                     `json:"detail_fetched_at,omitempty"`
	Workspace       *workspaceapi.WorkspaceRef `json:"workspace,omitempty"`
}

type listIssuesInput struct {
	Numbers        []int64 `query:"numbers" doc:"Item numbers in every repo unless repo is set; before pagination."`
	Repo           string  `query:"repo" doc:"Repository filter. Accepts provider|platform_host/repo_path, with comma-separated values for multiple repositories."`
	State          string  `query:"state"`
	Starred        bool    `query:"starred"`
	InvolvesMe     bool    `query:"involves_me" doc:"Only include issues involving the authenticated viewer."`
	Unassigned     bool    `query:"unassigned" doc:"Only include issues with no assignees."`
	ReferencedByPR bool    `query:"referenced_by_pr" doc:"Only include issues referenced by a pull request."`
	Q              string  `query:"q"`
	TitleContains  string  `query:"title_contains" doc:"Only include issues whose titles contain this text, ignoring case."`
	Semantic       bool    `query:"semantic" doc:"Rank titles, descriptions, and comments by meaning. Requires q and semantic search on the Forge that syncs providers."`
	Assignee       string  `query:"assignee"`
	Limit          int     `query:"limit"`
	Offset         int     `query:"offset"`
	// The opposites of involves_me, unassigned, and referenced_by_pr.
	NotInvolvesMe     bool     `query:"not_involves_me" doc:"Only include issues that do not involve the authenticated viewer. With involves_me, neither filter applies."`
	Assigned          bool     `query:"assigned" doc:"Drop issues with no assignees. With unassigned, neither filter applies."`
	NotReferencedByPR bool     `query:"not_referenced_by_pr" doc:"Only include issues no pull request references. With referenced_by_pr, neither filter applies."`
	Labels            []string `query:"labels,explode" doc:"Only include issues carrying every named label. Names match without case across repositories; applied before pagination."`
	ExcludeLabels     []string `query:"exclude_labels,explode" doc:"Drop issues carrying any named label. Names match without case across repositories; applied before pagination."`
	HideBots          bool     `query:"hide_bots" doc:"Drop issues a bot account opened: a -bot login suffix on any provider, [bot] on GitHub, and project or group access token users on GitLab."`
	HasWorkspace      bool     `query:"has_workspace" doc:"Only include issues with their own workspace on this server. With no_workspace, neither filter applies."`
	NoWorkspace       bool     `query:"no_workspace" doc:"Only include issues without their own workspace on this server. With has_workspace, neither filter applies."`
}

type listIssuesOutput = httpapi.BodyOutput[[]IssueResponse]

type issueRepoNumberInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
}

type issueRepoNumberHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
}

type getIssueOutput = httpapi.BodyOutput[IssueDetailResponse]

type createIssueInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Body         struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
}

type createIssueHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Body         struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
}

type createIssueOutput = httpapi.CreatedOutput[IssueResponse]

type editIssueContentInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         struct {
		Title        *string `json:"title,omitempty"`
		Body         *string `json:"body,omitempty"`
		ExpectedBody *string `json:"expected_body,omitempty"`
	}
}

type editIssueContentHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         struct {
		Title        *string `json:"title,omitempty"`
		Body         *string `json:"body,omitempty"`
		ExpectedBody *string `json:"expected_body,omitempty"`
	}
}

type editIssueContentOutput = httpapi.BodyOutput[IssueDetailResponse]

type postIssueCommentInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         struct {
		Body string `json:"body"`
	}
}

type postIssueCommentHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         struct {
		Body string `json:"body"`
	}
}

type editIssueCommentInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	CommentID    int64  `path:"comment_id"`
	Body         struct {
		Body string `json:"body"`
	}
}

type editIssueCommentHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	CommentID    int64  `path:"comment_id"`
	Body         struct {
		Body string `json:"body"`
	}
}

type (
	postIssueCommentOutput = httpapi.CreatedOutput[db.IssueEvent]
	editIssueCommentOutput = httpapi.BodyOutput[db.IssueEvent]
)

type reactCommentInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	CommentID    int64  `path:"comment_id"`
	Body         httpapi.CommentReactionRequest
}
type reactCommentHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	CommentID    int64  `path:"comment_id"`
	Body         httpapi.CommentReactionRequest
}
type reactCommentOutput struct {
	Status int `status:"204"`
}

type deleteIssueCommentInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	CommentID    int64  `path:"comment_id"`
}

type deleteIssueCommentHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	CommentID    int64  `path:"comment_id"`
}

type deleteIssueCommentOutput struct {
	Status int `status:"204"`
}

type setIssueLabelsInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         httpapi.SetLabelsRequest
}

type setIssueLabelsHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         httpapi.SetLabelsRequest
}

type setLabelsOutput = httpapi.BodyOutput[httpapi.ItemLabelsResponse]

type setIssueAssigneesInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         httpapi.SetAssigneesRequest
}

type setIssueAssigneesHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         httpapi.SetAssigneesRequest
}

type setAssigneesOutput = httpapi.BodyOutput[httpapi.ItemAssigneesResponse]

type githubStateInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         struct {
		State string `json:"state"`
	}
}

type githubStateHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         struct {
		State string `json:"state"`
	}
}

type githubStateOutput = httpapi.BodyOutput[httpapi.GithubStateOutputBody]
