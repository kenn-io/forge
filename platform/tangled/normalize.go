package tangled

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/forge/platform"
)

const ticketCollection = "org.tangled.track.ticket"

type text struct {
	Text string `json:"text"`
}

type label struct {
	Key string `json:"key"`
}

// ticket is an org.tangled.track.ticket record. Tangled numbers issues and
// pull requests together, and a pull request is a ticket with a target branch.
type ticket struct {
	Title        text      `json:"title"`
	Body         text      `json:"body"`
	State        string    `json:"state"`
	Labels       []label   `json:"tangledLabels"`
	Assignees    []string  `json:"assignees"`
	TargetBranch string    `json:"targetBranch"`
	CreatedAt    time.Time `json:"createdAt"`
}

type ticketItem struct {
	URI          string `json:"uri"`
	Author       string `json:"author"`
	State        string `json:"state"`
	CommentCount int    `json:"commentCount"`
	Value        ticket `json:"value"`
}

type account struct {
	DID    string `json:"did"`
	Handle string `json:"handle"`
}

type ticketView struct {
	ticket
	Author account `json:"author"`
}

type manifest struct {
	Declaration struct {
		Owner string `json:"owner"`
		Name  string `json:"name"`
	} `json:"declaration"`
	Description string `json:"description"`
	Visibility  string `json:"visibility"`
	Source      struct {
		Type string `json:"$type"`
	} `json:"source"`
	CreatedAt time.Time `json:"createdAt"`
}

// repoRecord is a repository as lists and DID lookups return it. It lacks the
// default branch, so only a repoDetail converts to a platform.Repository.
type repoRecord struct {
	URI   string   `json:"uri"`
	Value manifest `json:"value"`
}

type repoDetail struct {
	repoRecord
	Git struct {
		DefaultBranch string `json:"defaultBranch"`
	} `json:"git"`
}

type repoView struct {
	Owner account `json:"owner"`
	Slug  string  `json:"slug"`
}

type patch struct {
	Value struct {
		Base struct {
			OID string `json:"oid"`
		} `json:"base"`
		Head struct {
			OID string `json:"oid"`
		} `json:"head"`
		Source *struct {
			Repo   string `json:"repo"`
			Branch string `json:"branch"`
		} `json:"source"`
		CreatedAt time.Time `json:"createdAt"`
	} `json:"value"`
}

// patchState is a pull request's latest patch. Patches are immutable, so a list
// treats an unchanged count as an unchanged patch. A moderator can delete one,
// and if another replaces it between lists, the next detail read corrects it.
type patchState struct {
	count        int
	baseSHA      string
	headSHA      string
	sourceBranch string
	// sourceRepo is the DID of the repository that holds sourceBranch, and
	// sourceCloneURL its address, empty when Tangled cannot name it.
	sourceRepo     string
	sourceCloneURL string
	createdAt      time.Time
	// listed records that a complete list or a detail read returned this patch.
	listed bool
}

type comment struct {
	URI       string    `json:"uri"`
	Editor    string    `json:"editor"`
	Body      text      `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
	ReplyTo   *struct {
		URI string `json:"uri"`
	} `json:"replyTo"`
}

// author returns the DID of the comment's writer. A comment without an editor
// lives in its writer's own repository, which its URI names.
func (c comment) author() string {
	if c.Editor != "" {
		return c.Editor
	}
	did, _, _ := strings.Cut(strings.TrimPrefix(c.URI, "at://"), "/")
	return did
}

type ticketEvent struct {
	Type      string    `json:"$type"`
	Actor     string    `json:"actor"`
	CreatedAt time.Time `json:"createdAt"`
	State     string    `json:"state"`
	From      text      `json:"from"`
	To        text      `json:"to"`
}

// forkSource marks a repository forked from another one on Tangled. An
// imported repository names an external source instead.
const forkSource = "org.tangled.repo.defs#sourceTangled"

const (
	eventStateChanged = "org.tangled.temp.track.listTicketEvents#eventStateChanged"
	eventTitleChanged = "org.tangled.temp.track.listTicketEvents#eventTitleChanged"
)

func handleOr(handle, did string) string {
	if handle == "" || handle == "handle.invalid" {
		return did
	}
	return strings.ToLower(handle)
}

func ticketURI(repoDID string, number int) string {
	return "at://" + repoDID + "/" + ticketCollection + "/" + strconv.Itoa(number)
}

func ticketNumber(uri string) (int, error) {
	_, key, ok := strings.Cut(uri, "/"+ticketCollection+"/")
	number, err := strconv.Atoi(key)
	if !ok || err != nil || number <= 0 {
		return 0, contract("ticket number", fmt.Errorf("ticket %q has no number", uri))
	}
	return number, nil
}

func webURL(owner, name string) string {
	return "https://" + platform.DefaultTangledHost + "/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

func itemURL(ref platform.RepoRef, kind string, number int) string {
	return webURL(ref.Owner, ref.Name) + "/" + kind + "/" + strconv.Itoa(number)
}

func (r repoRecord) did() string {
	did, _, _ := strings.Cut(strings.TrimPrefix(r.URI, "at://"), "/")
	return did
}

func (r repoDetail) normalize(ownerHandle string) (platform.Repository, error) {
	key, err := platform.ParseRepositoryDID(r.did())
	if err != nil || key.IsZero() {
		return platform.Repository{}, contract("repository identity", fmt.Errorf("repository %q has no DID", r.URI))
	}
	// Tangled's address for a repository is its lowercase name.
	name := strings.ToLower(r.Value.Declaration.Name)
	if name == "" || ownerHandle == "" {
		return platform.Repository{}, contract("repository name", errors.New("repository names no owner or name"))
	}
	// Tangled names a default branch even for an empty repository.
	if r.Git.DefaultBranch == "" {
		return platform.Repository{}, contract("default branch", fmt.Errorf("repository %q names no default branch", r.URI))
	}
	address := webURL(ownerHandle, name)
	return platform.Repository{
		Ref: platform.RepoRef{
			Platform: platform.KindTangled, Host: platform.DefaultTangledHost,
			Owner: ownerHandle, Name: name, RepoPath: ownerHandle + "/" + name, Key: key,
			WebURL: address, CloneURL: address, DefaultBranch: r.Git.DefaultBranch,
		},
		Description: r.Value.Description, Private: new(r.Value.Visibility == "private"),
		Fork: r.Value.Source.Type == forkSource, DefaultBranch: r.Git.DefaultBranch,
		WebURL: address, CloneURL: address,
		CreatedAt: r.Value.CreatedAt.UTC(), UpdatedAt: r.Value.CreatedAt.UTC(),
		Features: platform.RepositoryFeatures{IssuesEnabled: new(true), MergeRequestsEnabled: new(true)},
	}, nil
}

// mergeRequest leaves CommentCount, LastActivityAt, and state times to the
// caller, because only some reads report them.
//
// UpdatedAt is the newest patch, not the newest state change: open lists omit
// when a pull request was reopened, and a time that went backwards would make
// sync reject the reopened row as stale.
func (t ticket) mergeRequest(ref platform.RepoRef, repoDID string, number int, author string, assignees []string, labels []platform.Label, latest patchState) (platform.MergeRequest, error) {
	state := t.State
	switch state {
	case "open", "closed":
	case "completed":
		state = "merged"
	default:
		return platform.MergeRequest{}, contract("pull request state", fmt.Errorf("unknown state %q", t.State))
	}
	updated := t.CreatedAt.UTC()
	if latest.createdAt.After(updated) {
		updated = latest.createdAt.UTC()
	}
	mr := platform.MergeRequest{
		Repo: ref, PlatformID: int64(number), PlatformExternalID: strconv.Itoa(number), Number: number,
		URL: itemURL(ref, "pulls", number), Title: t.Title.Text, Body: t.Body.Text, State: state,
		Author: author, Assignees: assignees, Labels: labels, BaseBranch: t.TargetBranch,
		HeadBranch: latest.sourceBranch, HeadSHA: latest.headSHA, BaseSHA: latest.baseSHA,
		CreatedAt: t.CreatedAt.UTC(), UpdatedAt: updated, UpdatedAtCanRegress: true,
	}
	if latest.sourceRepo == repoDID {
		mr.HeadRepoCloneURL = webURL(ref.Owner, ref.Name)
	} else {
		mr.HeadRepoCloneURL = latest.sourceCloneURL
	}
	mr.HeadRepoCloneURLUnknown = mr.HeadRepoCloneURL == ""
	return mr, nil
}

func (t ticket) issue(ref platform.RepoRef, number int, author string, assignees []string, labels []platform.Label) (platform.Issue, error) {
	state := t.State
	switch state {
	case "open", "closed":
	case "completed":
		state = "closed"
	default:
		return platform.Issue{}, contract("issue state", fmt.Errorf("unknown state %q", t.State))
	}
	return platform.Issue{
		Repo: ref, PlatformID: int64(number), PlatformExternalID: strconv.Itoa(number), Number: number,
		URL: itemURL(ref, "issues", number), Title: t.Title.Text, Body: t.Body.Text, State: state,
		Author: author, Assignees: assignees, Labels: labels,
		CreatedAt: t.CreatedAt.UTC(), UpdatedAt: t.CreatedAt.UTC(),
	}, nil
}

func ticketLabels(ref platform.RepoRef, keys []label, known map[string]platform.Label) []platform.Label {
	labels := make([]platform.Label, 0, len(keys))
	for _, key := range keys {
		found, ok := known[key.Key]
		if !ok {
			found = platform.Label{Repo: ref, PlatformExternalID: key.Key, Name: key.Key}
		}
		labels = append(labels, found)
	}
	return labels
}

// threadRoot follows replies to the comment that opened the conversation. A
// deleted parent ends the walk at the last URI it can name.
func threadRoot(start comment, byURI map[string]comment) string {
	seen := []string{start.URI}
	current := start
	for current.ReplyTo != nil && !slices.Contains(seen, current.ReplyTo.URI) {
		parent, ok := byURI[current.ReplyTo.URI]
		if !ok {
			return current.ReplyTo.URI
		}
		seen = append(seen, parent.URI)
		current = parent
	}
	return current.URI
}

// timelineEvent is one entry of a ticket's history, before it is attached to
// a pull request or an issue.
type timelineEvent struct {
	externalID, eventType, author, summary, body, metadata, threadID string
	createdAt                                                        time.Time
}

// platformID identifies a comment to Forge's edit and delete routes. Ticket
// history has no ID.
func (e timelineEvent) platformID() int64 {
	if e.eventType != "issue_comment" {
		return 0
	}
	return commentID(e.externalID)
}

func (e timelineEvent) mergeRequest(ref platform.RepoRef, number int) platform.MergeRequestEvent {
	return platform.MergeRequestEvent{
		Repo: ref, PlatformID: e.platformID(), PlatformExternalID: e.externalID, MergeRequestNumber: number,
		EventType: e.eventType, Author: e.author, Summary: e.summary, Body: e.body,
		MetadataJSON: e.metadata, CreatedAt: e.createdAt, DedupeKey: e.externalID, ThreadID: e.threadID,
	}
}

func (e timelineEvent) issue(ref platform.RepoRef, number int) platform.IssueEvent {
	dedupeKey := e.externalID
	if e.eventType == "closed" {
		// Sync records a closure under this key when it notices one.
		dedupeKey = "closed:" + e.createdAt.Format(time.RFC3339Nano)
	}
	return platform.IssueEvent{
		Repo: ref, PlatformID: e.platformID(), PlatformExternalID: e.externalID, IssueNumber: number,
		EventType: e.eventType, Author: e.author, Summary: e.summary, Body: e.body,
		MetadataJSON: e.metadata, CreatedAt: e.createdAt, DedupeKey: dedupeKey, ThreadID: e.threadID,
	}
}

func (e ticketEvent) normalize(uri, actor string, pull bool) (timelineEvent, bool) {
	out := timelineEvent{author: actor, createdAt: e.CreatedAt.UTC()}
	switch e.Type {
	case eventStateChanged:
		switch {
		case e.State == "open":
			out.eventType = "reopened"
		case e.State == "completed" && pull:
			out.eventType = "merged"
		default:
			out.eventType = "closed"
		}
	case eventTitleChanged:
		out.eventType = "renamed_title"
		out.summary = fmt.Sprintf("%q -> %q", e.From.Text, e.To.Text)
		out.metadata = platform.EventMetadataJSON(struct {
			PreviousTitle string `json:"previous_title"`
			CurrentTitle  string `json:"current_title"`
		}{e.From.Text, e.To.Text})
	default:
		return timelineEvent{}, false
	}
	// Events carry no ID. Their time, kind, and ticket identify them.
	out.externalID = uri + "#" + out.eventType + "@" + e.CreatedAt.UTC().Format(time.RFC3339Nano)
	return out, true
}
