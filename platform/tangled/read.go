package tangled

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"time"

	"go.kenn.io/forge/platform"
	"golang.org/x/sync/errgroup"
)

// resolveActor resolves a handle or a DID to its account.
func (c *Client) resolveActor(ctx context.Context, identifier string) (account, error) {
	response, err := query[struct {
		Actor account `json:"actor"`
	}](ctx, c, "org.tangled.temp.identity.resolveActor", map[string]string{"identifier": identifier})
	if errors.Is(err, platform.ErrInvalidArgument) {
		// Tangled answers a malformed handle with 400; no account has it.
		return account{}, notFound("no account " + identifier)
	}
	if err != nil {
		return account{}, err
	}
	if response.Actor.DID == "" {
		return account{}, contract("actor", errors.New("resolved account has no DID"))
	}
	return response.Actor, nil
}

func validateRef(ref platform.RepoRef) error {
	if ref.Platform != platform.KindTangled || ref.Host != platform.DefaultTangledHost {
		return &platform.Error{Code: platform.ErrCodeInvalidRepoRef, Provider: platform.KindTangled, PlatformHost: platform.DefaultTangledHost}
	}
	return nil
}

func (c *Client) GetRepository(ctx context.Context, ref platform.RepoRef) (platform.Repository, error) {
	if err := validateRef(ref); err != nil {
		return platform.Repository{}, err
	}
	ownerID, name := ref.Owner, ref.Name
	did, known := ref.Key.DID()
	if known {
		record, err := query[repoRecord](ctx, c, "org.tangled.repo.getRepoByRepoDid", map[string]string{"repoDid": did})
		if err != nil {
			return platform.Repository{}, err
		}
		ownerID, name = record.Value.Declaration.Owner, record.Value.Declaration.Name
	}
	owner, err := c.resolveActor(ctx, ownerID)
	if err != nil {
		return platform.Repository{}, err
	}
	return c.readRepository(ctx, owner, name, did)
}

// readRepository reads a repository from the one method that documents its
// default branch. A non-empty did rejects another repository under that name.
func (c *Client) readRepository(ctx context.Context, owner account, name, did string) (platform.Repository, error) {
	detail, err := query[repoDetail](ctx, c, "org.tangled.temp.repo.getRepoByName", map[string]string{
		"owner": owner.DID, "name": strings.ToLower(name),
	})
	if err != nil {
		return platform.Repository{}, err
	}
	if did != "" && detail.did() != did {
		return platform.Repository{}, contract("repository identity", fmt.Errorf("%s/%s is %s, not %s", owner.DID, name, detail.did(), did))
	}
	return detail.normalize(handleOr(owner.Handle, owner.DID))
}

func (c *Client) ListRepositories(ctx context.Context, owner string, opts platform.RepositoryListOptions) ([]platform.Repository, error) {
	actor, err := c.resolveActor(ctx, owner)
	if err != nil {
		return nil, err
	}
	records, _, err := enrichComplete[repoRecord](ctx, c, "org.tangled.repo.listRepos", map[string]any{"subject": actor.DID})
	if err != nil {
		return nil, err
	}
	records = records[min(max(opts.Offset, 0), len(records)):]
	if opts.Limit > 0 {
		records = records[:min(opts.Limit, len(records))]
	}
	repos := make([]platform.Repository, len(records))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for i, record := range records {
		group.Go(func() (err error) {
			repos[i], err = c.readRepository(groupCtx, actor, record.Value.Declaration.Name, record.did())
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	return repos, nil
}

// repositoryDID returns the DID that Tangled files the repository's tickets
// under.
func (c *Client) repositoryDID(ctx context.Context, ref platform.RepoRef) (string, error) {
	if err := validateRef(ref); err != nil {
		return "", err
	}
	if did, ok := ref.Key.DID(); ok {
		return did, nil
	}
	repo, err := c.GetRepository(ctx, ref)
	if err != nil {
		return "", err
	}
	did, _ := repo.Ref.Key.DID()
	return did, nil
}

func (c *Client) memory(repoDID string) repoMemory {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.repos[repoDID]
}

func (c *Client) remember(repoDID string, update func(*repoMemory)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	memory := c.repos[repoDID]
	update(&memory)
	c.repos[repoDID] = memory
}

// readLabels returns the labels by key and as a list. An error with labels
// means that the list is incomplete and that remembered labels fill the map.
func (c *Client) readLabels(ctx context.Context, ref platform.RepoRef, repoDID string) (map[string]platform.Label, []platform.Label, error) {
	type definition struct {
		URI   string `json:"uri"`
		Value struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Color       string `json:"color"`
		} `json:"value"`
	}
	rows, _, err := enrichComplete[definition](ctx, c, "org.tangled.label.listDefinitions", map[string]any{"subject": repoDID})
	if err != nil && len(rows) == 0 {
		return nil, nil, err
	}
	byKey := make(map[string]platform.Label, 2*len(rows))
	if err != nil {
		maps.Copy(byKey, c.memory(repoDID).labels)
	}
	labels := make([]platform.Label, 0, len(rows))
	for _, row := range rows {
		key := row.URI[strings.LastIndex(row.URI, "/")+1:]
		label := platform.Label{
			Repo: ref, PlatformExternalID: key, Name: row.Value.Name,
			Description: row.Value.Description, Color: strings.TrimPrefix(row.Value.Color, "#"),
		}
		labels = append(labels, label)
		byKey[key] = label
	}
	// Some tickets store a label's name where the schema asks for its key.
	for _, label := range labels {
		if _, taken := byKey[label.Name]; !taken {
			byKey[label.Name] = label
		}
	}
	c.remember(repoDID, func(memory *repoMemory) { memory.labels = byKey })
	return byKey, labels, err
}

// listLabels returns the labels that items refer to by key. A failed read falls
// back to the last known labels, because labels are optional and must not stop
// pull requests and issues from syncing.
func (c *Client) listLabels(ctx context.Context, ref platform.RepoRef, repoDID string) map[string]platform.Label {
	labels, _, err := c.readLabels(ctx, ref, repoDID)
	if err != nil {
		slog.Warn("tangled labels incomplete; using the last known ones", "repo", ref.RepoPath, "err", err)
	}
	if labels == nil {
		return c.memory(repoDID).labels
	}
	return labels
}

// labelsForItem reuses the labels the last list read, so an item read costs
// no extra request.
func (c *Client) labelsForItem(ctx context.Context, ref platform.RepoRef, repoDID string, keys []label) []platform.Label {
	known := c.memory(repoDID).labels
	if known == nil && len(keys) != 0 {
		known = c.listLabels(ctx, ref, repoDID)
	}
	return ticketLabels(ref, keys, known)
}

func (c *Client) ListLabels(ctx context.Context, ref platform.RepoRef) (platform.LabelCatalog, error) {
	repoDID, err := c.repositoryDID(ctx, ref)
	if err != nil {
		return platform.LabelCatalog{}, err
	}
	_, labels, err := c.readLabels(ctx, ref, repoDID)
	return platform.LabelCatalog{Labels: labels}, err
}

// errPatchUnavailable reports a patch that exists but that Tangled could not
// load whole. Read as no patch, it would erase the pull request's stored head.
var errPatchUnavailable = errors.New("tangled could not load the latest patch")

// latestPatch returns the zero patchState for a pull request without patches,
// which some old ones are, open ones included.
func (c *Client) latestPatch(ctx context.Context, uri string) (patchState, error) {
	patches, data, err := enrich[page[patch]](ctx, c, "org.tangled.temp.review.listPatches",
		map[string]any{"ticket": uri, "order": "desc", "limit": 1},
		link{Source: repoSource, Type: repoType, Targets: []string{"items[].value.source.repo"}},
	)
	if err != nil {
		return patchState{}, err
	}
	if len(patches.Items) == 0 {
		if patches.Total > 0 {
			return patchState{}, errPatchUnavailable
		}
		return patchState{}, nil
	}
	value := patches.Items[0].Value
	latest := patchState{count: patches.Total, createdAt: value.CreatedAt.UTC()}
	// These reach Git as arguments.
	if !platform.IsFullCommitID(value.Base.OID) || !platform.IsFullCommitID(value.Head.OID) {
		return patchState{}, fmt.Errorf("%w: base %q or head %q is no commit ID", errPatchUnavailable, value.Base.OID, value.Head.OID)
	}
	latest.baseSHA, latest.headSHA = value.Base.OID, value.Head.OID
	// A patch can name no source, but a source always names both parts.
	if value.Source != nil {
		if value.Source.Repo == "" || value.Source.Branch == "" {
			return patchState{}, fmt.Errorf("%w: its source lacks a repository or a branch", errPatchUnavailable)
		}
		latest.sourceBranch, latest.sourceRepo = value.Source.Branch, value.Source.Repo
		if view, ok := data.repository(value.Source.Repo); ok {
			latest.sourceCloneURL = webURL(handleOr(view.Owner.Handle, view.Owner.DID), view.Slug)
		}
	}
	return latest, nil
}

func (c *Client) ListOpenMergeRequests(ctx context.Context, ref platform.RepoRef) ([]platform.MergeRequest, error) {
	repoDID, err := c.repositoryDID(ctx, ref)
	if err != nil {
		return nil, err
	}
	rows, data, _, err := enrichAll[ticketItem](ctx, c, "org.tangled.repo.listPulls",
		map[string]any{"subject": repoDID, "status": "open"},
		accounts("items[].author", "items[].value.assignees[]"),
		link{Source: patchSource, Type: countType},
	)
	if err != nil {
		return nil, err
	}
	labels := c.listLabels(ctx, ref, repoDID)
	known := c.memory(repoDID).patches
	current := make(map[int]patchState, len(rows))
	// An interrupted list keeps the patches it read, so the next one continues
	// from there instead of spending its request budget on them again.
	progress := maps.Clone(known)
	if progress == nil {
		progress = make(map[int]patchState, len(rows))
	}
	defer func() {
		c.remember(repoDID, func(memory *repoMemory) {
			for number, latest := range memory.patches {
				if latest != known[number] {
					progress[number] = latest // a detail read found it meanwhile
				}
			}
			memory.patches = progress
		})
	}()
	result := make([]platform.MergeRequest, 0, len(rows))
	for _, row := range rows {
		number, err := ticketNumber(row.URI)
		if err != nil {
			return nil, err
		}
		count, err := data.patchCount(row.URI)
		if err != nil {
			return nil, err
		}
		latest := known[number]
		if latest.count != count {
			latest, err = c.latestPatch(ctx, row.URI)
			if errors.Is(err, errPatchUnavailable) {
				// Leave out this pull request alone. If it is stored, sync reads
				// it by itself, and that read fails without changing it. A new
				// one appears once Tangled can load its patch.
				slog.Warn("tangled pull request skipped", "repo", ref.RepoPath, "number", number, "err", err)
				continue
			}
			if err != nil {
				return nil, err
			}
			progress[number] = latest
		}
		listed := latest
		listed.listed = true
		current[number] = listed
		if latest.listed {
			// The patch cannot change, but its source repository can be renamed.
			// Leave the address unknown so sync keeps the one it stored.
			latest.sourceCloneURL = ""
		}
		row.Value.State = row.State
		mr, err := row.Value.mergeRequest(ref, repoDID, number, data.handle(row.Author), data.handles(row.Value.Assignees),
			ticketLabels(ref, row.Value.Labels, labels), latest)
		if err != nil {
			return nil, err
		}
		mr.CommentCount = row.CommentCount
		result = append(result, mr)
	}
	progress = current
	return result, nil
}

func (c *Client) ListOpenIssues(ctx context.Context, ref platform.RepoRef) ([]platform.Issue, error) {
	repoDID, err := c.repositoryDID(ctx, ref)
	if err != nil {
		return nil, err
	}
	rows, data, _, err := enrichAll[ticketItem](ctx, c, "org.tangled.repo.listIssues",
		map[string]any{"subject": repoDID, "state": "open"},
		accounts("items[].author", "items[].value.assignees[]"),
	)
	if err != nil {
		return nil, err
	}
	labels := c.listLabels(ctx, ref, repoDID)
	result := make([]platform.Issue, 0, len(rows))
	for _, row := range rows {
		number, err := ticketNumber(row.URI)
		if err != nil {
			return nil, err
		}
		row.Value.State = row.State
		issue, err := row.Value.issue(ref, number, data.handle(row.Author), data.handles(row.Value.Assignees),
			ticketLabels(ref, row.Value.Labels, labels))
		if err != nil {
			return nil, err
		}
		issue.CommentCount = row.CommentCount
		result = append(result, issue)
	}
	return result, nil
}

// ticketDetail is what a single-item read learns beyond the ticket itself.
type ticketDetail struct {
	uri, repoDID   string
	view           ticketView
	author         string
	assignees      []string
	labels         []platform.Label
	commentCount   int
	lastCommentAt  time.Time
	stateChangedAt *time.Time
	stateChangedBy string
}

func (c *Client) readTicket(ctx context.Context, ref platform.RepoRef, number int, pull bool) (ticketDetail, error) {
	repoDID, err := c.repositoryDID(ctx, ref)
	if err != nil {
		return ticketDetail{}, err
	}
	detail := ticketDetail{uri: ticketURI(repoDID, number), repoDID: repoDID}
	view, data, err := enrich[ticketView](ctx, c, "org.tangled.track.getTicketView",
		map[string]any{"uri": detail.uri}, accounts("assignees[]"))
	if err != nil {
		return ticketDetail{}, err
	}
	if pull != (view.TargetBranch != "") {
		return ticketDetail{}, notFound("ticket is the other kind of item")
	}
	detail.view = view
	detail.author = handleOr(view.Author.Handle, view.Author.DID)
	detail.assignees = data.handles(view.Assignees)
	detail.labels = c.labelsForItem(ctx, ref, repoDID, view.Labels)
	comments, err := query[page[comment]](ctx, c, "org.tangled.feed.listComments", map[string]string{
		"subject": detail.uri, "order": "desc", "limit": "1",
	})
	if err != nil {
		return ticketDetail{}, err
	}
	detail.commentCount = comments.Total
	if len(comments.Items) == 0 && comments.Total > 0 {
		return ticketDetail{}, fmt.Errorf("tangled could not load the newest comment of ticket %d", number)
	}
	if len(comments.Items) != 0 {
		detail.lastCommentAt = comments.Items[0].CreatedAt.UTC()
	}
	// An open ticket needs its history too: a reopen is activity.
	events, eventData, err := c.ticketEvents(ctx, detail.uri)
	if err != nil {
		return ticketDetail{}, err
	}
	for _, event := range events {
		if event.Type == eventStateChanged && event.State == view.State &&
			(detail.stateChangedAt == nil || event.CreatedAt.After(*detail.stateChangedAt)) {
			detail.stateChangedAt = new(event.CreatedAt.UTC())
			detail.stateChangedBy = eventData.handle(event.Actor)
		}
	}
	if view.State != "open" && detail.stateChangedAt == nil {
		// Tangled answers a failed history read with an empty history. Storing
		// that would record a merge or close without its time or actor, and
		// list sync does not read a closed item again.
		return ticketDetail{}, fmt.Errorf("tangled returned no state change for %s ticket %d", view.State, number)
	}
	return detail, nil
}

// lastActivity returns the newest of the item's update, last comment, and
// state change.
func (d ticketDetail) lastActivity(updated time.Time) time.Time {
	if d.lastCommentAt.After(updated) {
		updated = d.lastCommentAt
	}
	if d.stateChangedAt != nil && d.stateChangedAt.After(updated) {
		updated = *d.stateChangedAt
	}
	return updated
}

func (c *Client) GetMergeRequest(ctx context.Context, ref platform.RepoRef, number int) (platform.MergeRequest, error) {
	detail, err := c.readTicket(ctx, ref, number, true)
	if err != nil {
		return platform.MergeRequest{}, err
	}
	latest, err := c.latestPatch(ctx, detail.uri)
	if err != nil {
		return platform.MergeRequest{}, err
	}
	// The next list must not bring back a patch that this read found replaced.
	c.remember(detail.repoDID, func(memory *repoMemory) {
		patches := maps.Clone(memory.patches)
		if patches == nil {
			patches = make(map[int]patchState, 1)
		}
		remembered := latest
		remembered.listed = true
		patches[number] = remembered
		memory.patches = patches
	})
	mr, err := detail.view.mergeRequest(ref, detail.repoDID, number, detail.author, detail.assignees, detail.labels, latest)
	if err != nil {
		return platform.MergeRequest{}, err
	}
	mr.CommentCount = detail.commentCount
	mr.LastActivityAt = detail.lastActivity(mr.UpdatedAt)
	switch mr.State {
	case "merged":
		mr.MergedAt, mr.MergedBy = detail.stateChangedAt, detail.stateChangedBy
		mr.ClosedAt = detail.stateChangedAt
	case "closed":
		mr.ClosedAt = detail.stateChangedAt
	}
	return mr, nil
}

func (c *Client) GetIssue(ctx context.Context, ref platform.RepoRef, number int) (platform.Issue, error) {
	detail, err := c.readTicket(ctx, ref, number, false)
	if err != nil {
		return platform.Issue{}, err
	}
	issue, err := detail.view.issue(ref, number, detail.author, detail.assignees, detail.labels)
	if err != nil {
		return platform.Issue{}, err
	}
	issue.CommentCount = detail.commentCount
	issue.LastActivityAt = detail.lastActivity(issue.UpdatedAt)
	if issue.State == "closed" {
		issue.ClosedAt, issue.ClosedBy = detail.stateChangedAt, detail.stateChangedBy
	}
	return issue, nil
}

func (c *Client) ticketEvents(ctx context.Context, uri string) ([]ticketEvent, sidecar, error) {
	type eventPage struct {
		Events []ticketEvent `json:"events"`
		Cursor string        `json:"cursor"`
	}
	params := map[string]any{"ticket": uri, "limit": pageSize}
	var events []ticketEvent
	merged := sidecar{}
	for range maxPages {
		next, data, err := enrich[eventPage](ctx, c, "org.tangled.temp.track.listTicketEvents", params, accounts("events[].actor"))
		if err != nil {
			return nil, nil, err
		}
		events = append(events, next.Events...)
		maps.Copy(merged, data)
		if next.Cursor == "" {
			return events, merged, nil
		}
		if next.Cursor == params["cursor"] {
			return nil, nil, contract("cursor", errors.New("history repeated its cursor"))
		}
		params["cursor"] = next.Cursor
	}
	return nil, nil, &platform.Error{Code: platform.ErrCodePageLimit, Provider: platform.KindTangled, PlatformHost: platform.DefaultTangledHost}
}

func (c *Client) timeline(ctx context.Context, ref platform.RepoRef, number int, pull bool) ([]timelineEvent, error) {
	repoDID, err := c.repositoryDID(ctx, ref)
	if err != nil {
		return nil, err
	}
	uri := ticketURI(repoDID, number)
	comments, data, err := enrichComplete[comment](ctx, c, "org.tangled.feed.listComments",
		map[string]any{"subject": uri, "order": "asc"}, accounts("items[].uri", "items[].editor"))
	if err != nil {
		return nil, err
	}
	byURI := make(map[string]comment, len(comments))
	for _, row := range comments {
		byURI[row.URI] = row
	}
	timeline := make([]timelineEvent, 0, len(comments))
	for _, row := range comments {
		timeline = append(timeline, timelineEvent{
			externalID: row.URI, eventType: "issue_comment", author: data.handle(row.author()),
			body: row.Body.Text, threadID: threadRoot(row, byURI), createdAt: row.CreatedAt.UTC(),
		})
	}
	events, data, err := c.ticketEvents(ctx, uri)
	if err != nil {
		return nil, err
	}
	for _, event := range events {
		if normalized, ok := event.normalize(uri, data.handle(event.Actor), pull); ok {
			timeline = append(timeline, normalized)
		}
	}
	return timeline, nil
}

func (c *Client) ListMergeRequestEvents(ctx context.Context, ref platform.RepoRef, number int) ([]platform.MergeRequestEvent, error) {
	timeline, err := c.timeline(ctx, ref, number, true)
	if err != nil {
		return nil, err
	}
	events := make([]platform.MergeRequestEvent, 0, len(timeline))
	for _, event := range timeline {
		if event.eventType == "merged" {
			// Sync records the merge from MergedAt and MergedBy.
			continue
		}
		events = append(events, platform.MergeRequestEvent{
			Repo: ref, PlatformExternalID: event.externalID, MergeRequestNumber: number,
			EventType: event.eventType, Author: event.author, Summary: event.summary, Body: event.body,
			MetadataJSON: event.metadata, CreatedAt: event.createdAt, DedupeKey: event.externalID, ThreadID: event.threadID,
		})
	}
	return events, nil
}

func (c *Client) ListIssueEvents(ctx context.Context, ref platform.RepoRef, number int) ([]platform.IssueEvent, error) {
	timeline, err := c.timeline(ctx, ref, number, false)
	if err != nil {
		return nil, err
	}
	events := make([]platform.IssueEvent, 0, len(timeline))
	for _, event := range timeline {
		dedupeKey := event.externalID
		if event.eventType == "closed" {
			// Sync records a closure under this key when it notices one.
			dedupeKey = "closed:" + event.createdAt.Format(time.RFC3339Nano)
		}
		events = append(events, platform.IssueEvent{
			Repo: ref, PlatformExternalID: event.externalID, IssueNumber: number,
			EventType: event.eventType, Author: event.author, Summary: event.summary, Body: event.body,
			MetadataJSON: event.metadata, CreatedAt: event.createdAt, DedupeKey: dedupeKey, ThreadID: event.threadID,
		})
	}
	return events, nil
}
