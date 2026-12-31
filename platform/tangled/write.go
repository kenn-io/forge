package tangled

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"go.kenn.io/forge/platform"
)

// CLI runs Tangled's official `tangled` command with args and stdin, and
// returns what it printed, also when it fails. It owns the user's login, so
// Forge never holds a Tangled credential.
//
// It returns ErrCLINotInstalled when there is no such command, and a CLIError
// when the command ran and refused.
type CLI func(ctx context.Context, stdin string, args ...string) ([]byte, error)

var ErrCLINotInstalled = errors.New("the tangled CLI is not installed")

// CLIError is a failure that the CLI explained.
type CLIError struct{ Message string }

func (e *CLIError) Error() string          { return "tangled CLI: " + e.Message }
func (e *CLIError) ProviderReason() string { return e.Message }

const (
	// writeTimeout leaves room for the CLI's own retries and rollback.
	writeTimeout = 90 * time.Second
	installHint  = "Install the tangled CLI where Forge runs, then run `tangled auth login <handle>`."
)

// tidAlphabet orders AT Protocol's timestamp record keys.
const tidAlphabet = "234567abcdefghijklmnopqrstuvwxyz"

// commentID returns the creation time in microseconds that a comment's record
// key encodes. It fits the 53 bits a browser keeps exact, which the whole key
// does not. A key in another format returns 0, which names no comment.
func commentID(uri string) int64 {
	key := uri[strings.LastIndex(uri, "/")+1:]
	if len(key) != 13 || strings.IndexByte(tidAlphabet, key[0]) >= 16 {
		return 0
	}
	var value int64
	for i := range len(key) {
		digit := strings.IndexByte(tidAlphabet, key[i])
		if digit < 0 {
			return 0
		}
		value = value<<5 | int64(digit)
	}
	return value >> 10
}

func missingLogin(err error) error {
	return &platform.Error{
		Code: platform.ErrCodeMissingToken, Provider: platform.KindTangled, PlatformHost: platform.DefaultTangledHost,
		Hint: installHint, Err: err,
	}
}

// CheckWriteLogin reports why the CLI cannot write as the user right now.
func (c *Client) CheckWriteLogin(ctx context.Context) error {
	out, err := c.cli(ctx, "", "auth", "status", "--template", "json")
	if errors.Is(err, ErrCLINotInstalled) {
		return missingLogin(err)
	}
	// The command also fails when a login other than the current one expired.
	var logins []struct {
		Current bool   `json:"current"`
		Handle  string `json:"handle"`
		Valid   bool   `json:"valid"`
		Status  string `json:"status"`
	}
	if json.Unmarshal(out, &logins) == nil {
		for _, login := range logins {
			switch {
			case !login.Current:
			case login.Valid:
				return nil
			case login.Status == "unreachable" || login.Status == "unknown":
				return fmt.Errorf("the tangled CLI could not check the login of %s", login.Handle)
			default:
				return missingLogin(&CLIError{Message: "The login of " + login.Handle + " is " + login.Status +
					"; run `tangled auth login " + login.Handle + "`"})
			}
		}
	}
	if refusal, ok := errors.AsType[*CLIError](err); ok {
		return missingLogin(refusal)
	}
	if err == nil {
		err = contract("tangled CLI login", errors.New("no current login in its status"))
	}
	return err
}

// written names the record that the CLI wrote. It is empty when the record
// already had the requested values.
type written struct {
	URI string `json:"uri"`
	CID string `json:"cid"`
}

func (c *Client) write(ctx context.Context, stdin string, args ...string) (written, error) {
	// A closed browser tab must not stop the CLI between writing a record and
	// signing it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	out, err := c.cli(ctx, stdin, append(args, "--template", "json")...)
	switch {
	case errors.Is(err, ErrCLINotInstalled):
		return written{}, missingLogin(err)
	case ctx.Err() != nil:
		return written{}, &platform.Error{
			Code: platform.ErrCodeTransient, Provider: platform.KindTangled, PlatformHost: platform.DefaultTangledHost,
			Hint: "The tangled CLI did not finish. Check Tangled before you try again.", Err: ctx.Err(),
		}
	case err != nil:
		// The CLI compares with the stored record, which the API can lag
		// behind, so it alone decides whether an edit changes anything.
		if refused, ok := errors.AsType[*CLIError](err); ok && strings.Contains(refused.Message, "already has these values") {
			return written{}, nil
		}
		return written{}, err
	case len(strings.TrimSpace(string(out))) == 0:
		return written{}, nil
	}
	var record written
	if err := json.Unmarshal(out, &record); err != nil || record.URI == "" {
		return written{}, contract("tangled CLI result", errors.Join(errors.New("it names no record"), err))
	}
	return record, nil
}

// settle waits until Tangled's API, which Forge reads from, has seen a write.
// The write is done either way, so a failure only means that a read may still
// return the old record.
func (c *Client) settle(ctx context.Context, record written) bool {
	if record.URI == "" {
		return true
	}
	params := map[string]string{"uri": record.URI}
	if record.CID != "" {
		params["cid"] = record.CID
	}
	result, err := query[struct {
		Status string `json:"status"`
	}](ctx, c, "org.tangled.bobbin.awaitRecord", params)
	if err != nil || result.Status == "rejected" {
		slog.Warn("tangled has not shown a write yet", "uri", record.URI, "status", result.Status, "err", err)
		return false
	}
	return true
}

func (c *Client) createComment(ctx context.Context, ref platform.RepoRef, number int, body string) (timelineEvent, error) {
	repoDID, err := c.repositoryDID(ctx, ref)
	if err != nil {
		return timelineEvent{}, err
	}
	record, err := c.write(ctx, body, "comment", "create", ticketURI(repoDID, number), "--body", "-")
	if err != nil {
		return timelineEvent{}, err
	}
	if record.URI == "" {
		return timelineEvent{}, contract("tangled CLI result", errors.New("it names no comment"))
	}
	if c.settle(ctx, record) {
		comments, err := c.comments(ctx, ticketURI(repoDID, number))
		if err != nil {
			slog.Warn("tangled comment posted but not read back", "uri", record.URI, "err", err)
		}
		for _, event := range comments {
			if event.externalID == record.URI {
				return event, nil
			}
		}
	}
	// The next sync fills in the author under the same key.
	return timelineEvent{
		externalID: record.URI, eventType: "issue_comment", body: body,
		threadID: record.URI, createdAt: time.Now().UTC(),
	}, nil
}

// findComment returns the comment of a ticket that id names.
func (c *Client) findComment(ctx context.Context, ref platform.RepoRef, number int, id int64) (timelineEvent, error) {
	repoDID, err := c.repositoryDID(ctx, ref)
	if err != nil {
		return timelineEvent{}, err
	}
	comments, err := c.comments(ctx, ticketURI(repoDID, number))
	if err != nil {
		return timelineEvent{}, err
	}
	var found []timelineEvent
	for _, event := range comments {
		if id != 0 && commentID(event.externalID) == id {
			found = append(found, event)
		}
	}
	switch len(found) {
	case 0:
		return timelineEvent{}, notFound("no such comment")
	case 1:
		return found[0], nil
	default:
		return timelineEvent{}, conflict("Two comments were created at the same moment; change this one on Tangled")
	}
}

func (c *Client) editComment(ctx context.Context, ref platform.RepoRef, number int, id int64, body string) (timelineEvent, error) {
	event, err := c.findComment(ctx, ref, number, id)
	if err != nil {
		return timelineEvent{}, err
	}
	body = trimEnd(body)
	record, err := c.write(ctx, body, "comment", "edit", event.externalID, "--body", "-")
	if err != nil {
		return timelineEvent{}, err
	}
	c.settle(ctx, record)
	event.body = body
	return event, nil
}

func (c *Client) deleteComment(ctx context.Context, ref platform.RepoRef, number int, id int64) error {
	event, err := c.findComment(ctx, ref, number, id)
	if err != nil {
		return err
	}
	record, err := c.write(ctx, "", "comment", "delete", event.externalID)
	if err != nil {
		return err
	}
	c.settle(ctx, record)
	return nil
}

// trimEnd drops what the CLI drops from a body.
func trimEnd(body string) string { return strings.TrimRight(body, " \t\r\n") }

func conflict(message string) error {
	return &platform.Error{
		Code: platform.ErrCodeConflict, Provider: platform.KindTangled, PlatformHost: platform.DefaultTangledHost,
		Err: &CLIError{Message: message},
	}
}

func (c *Client) CreateMergeRequestComment(ctx context.Context, ref platform.RepoRef, number int, body string) (platform.MergeRequestEvent, error) {
	event, err := c.createComment(ctx, ref, number, body)
	if err != nil {
		return platform.MergeRequestEvent{}, err
	}
	return event.mergeRequest(ref, number), nil
}

func (c *Client) EditMergeRequestComment(ctx context.Context, ref platform.RepoRef, number int, commentID int64, body string) (platform.MergeRequestEvent, error) {
	event, err := c.editComment(ctx, ref, number, commentID, body)
	if err != nil {
		return platform.MergeRequestEvent{}, err
	}
	return event.mergeRequest(ref, number), nil
}

func (c *Client) DeleteMergeRequestComment(ctx context.Context, ref platform.RepoRef, number int, commentID int64) error {
	return c.deleteComment(ctx, ref, number, commentID)
}

func (c *Client) CreateIssueComment(ctx context.Context, ref platform.RepoRef, number int, body string) (platform.IssueEvent, error) {
	event, err := c.createComment(ctx, ref, number, body)
	if err != nil {
		return platform.IssueEvent{}, err
	}
	return event.issue(ref, number), nil
}

func (c *Client) EditIssueComment(ctx context.Context, ref platform.RepoRef, number int, commentID int64, body string) (platform.IssueEvent, error) {
	event, err := c.editComment(ctx, ref, number, commentID, body)
	if err != nil {
		return platform.IssueEvent{}, err
	}
	return event.issue(ref, number), nil
}

func (c *Client) DeleteIssueComment(ctx context.Context, ref platform.RepoRef, number int, commentID int64) error {
	return c.deleteComment(ctx, ref, number, commentID)
}

func stateCommand(state string) (string, error) {
	switch state {
	case "open":
		return "reopen", nil
	case "closed":
		return "close", nil
	}
	return "", &platform.Error{
		Code: platform.ErrCodeInvalidArgument, Provider: platform.KindTangled, PlatformHost: platform.DefaultTangledHost,
		Field: "state", Err: fmt.Errorf("unknown state %q", state),
	}
}

func (c *Client) SetMergeRequestState(ctx context.Context, ref platform.RepoRef, number int, state string) (platform.MergeRequest, error) {
	command, err := stateCommand(state)
	if err != nil {
		return platform.MergeRequest{}, err
	}
	mr, err := c.GetMergeRequest(ctx, ref, number)
	if err != nil {
		return platform.MergeRequest{}, err
	}
	if mr.State == "merged" {
		// Tangled would let this overwrite the merged state.
		return platform.MergeRequest{}, conflict("The pull request is already merged")
	}
	record, err := c.writeTicket(ctx, ref, number, "", "pull", command)
	if err != nil {
		return platform.MergeRequest{}, err
	}
	// The CLI finished even if the caller has gone, and so must this.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if c.settle(ctx, record) {
		if record.URI != "" {
			if err := c.restoreMerge(ctx, record.URI); err != nil {
				return platform.MergeRequest{}, err
			}
		}
		if updated, err := c.GetMergeRequest(ctx, ref, number); err == nil && updated.State == state {
			return updated, nil
		}
	}
	mr.State, mr.ClosedAt = state, nil
	if state == "closed" {
		mr.ClosedAt = new(time.Now().UTC())
	}
	return mr, nil
}

// restoreMerge undoes a state change that replaced a merge. The CLI cannot be
// told which state to expect, so a merge can land between Forge's check and
// the CLI's write. The ticket's history shows it.
func (c *Client) restoreMerge(ctx context.Context, uri string) error {
	events, _, err := c.ticketEvents(ctx, uri)
	if err != nil {
		slog.Warn("tangled state change not checked for a lost merge", "uri", uri, "err", err)
		return nil
	}
	states := slices.DeleteFunc(events, func(event ticketEvent) bool { return event.Type != eventStateChanged })
	slices.SortStableFunc(states, func(a, b ticketEvent) int { return a.CreatedAt.Compare(b.CreatedAt) })
	if len(states) < 2 || states[len(states)-1].State == "completed" || states[len(states)-2].State != "completed" {
		return nil
	}
	record, err := c.write(ctx, "", "pull", "merge", uri, "--manual")
	if err != nil {
		slog.Error("tangled pull request lost its merged state", "uri", uri, "err", err)
		return conflict("The pull request was merged at the same moment, and Forge couldn't mark it as merged again. Run `tangled pull merge " + uri + " --manual`")
	}
	c.settle(ctx, record)
	return conflict("The pull request is already merged")
}

func (c *Client) SetIssueState(ctx context.Context, ref platform.RepoRef, number int, state string) (platform.Issue, error) {
	command, err := stateCommand(state)
	if err != nil {
		return platform.Issue{}, err
	}
	issue, err := c.GetIssue(ctx, ref, number)
	if err != nil {
		return platform.Issue{}, err
	}
	record, err := c.writeTicket(ctx, ref, number, "", "issue", command)
	if err != nil {
		return platform.Issue{}, err
	}
	if c.settle(ctx, record) {
		if updated, err := c.GetIssue(ctx, ref, number); err == nil && updated.State == state {
			return updated, nil
		}
	}
	issue.State, issue.ClosedAt, issue.ClosedBy = state, nil, ""
	if state == "closed" {
		issue.ClosedAt = new(time.Now().UTC())
	}
	return issue, nil
}

func (c *Client) writeTicket(ctx context.Context, ref platform.RepoRef, number int, stdin, kind, command string, flags ...string) (written, error) {
	repoDID, err := c.repositoryDID(ctx, ref)
	if err != nil {
		return written{}, err
	}
	return c.write(ctx, stdin, append([]string{kind, command, ticketURI(repoDID, number)}, flags...)...)
}

// editTicket writes the given fields and updates the current ones in place.
func (c *Client) editTicket(ctx context.Context, ref platform.RepoRef, number int, kind string, currentTitle, currentBody, title, body *string) error {
	var stdin string
	var flags []string
	if title != nil {
		flags = append(flags, "--title="+*title)
		*currentTitle = *title
	}
	if body != nil {
		flags = append(flags, "--body", "-")
		stdin = trimEnd(*body)
		*currentBody = stdin
	}
	record, err := c.writeTicket(ctx, ref, number, stdin, kind, "edit", flags...)
	if err != nil {
		return err
	}
	c.settle(ctx, record)
	return nil
}

func (c *Client) EditMergeRequestContent(ctx context.Context, ref platform.RepoRef, number int, title, body, expectedBody *string) (platform.MergeRequest, error) {
	mr, err := c.GetMergeRequest(ctx, ref, number)
	if err != nil {
		return platform.MergeRequest{}, err
	}
	if body != nil && expectedBody != nil && mr.Body != *expectedBody {
		return mr, &platform.Error{Code: platform.ErrCodeStaleState, Provider: platform.KindTangled, PlatformHost: platform.DefaultTangledHost}
	}
	if err := c.editTicket(ctx, ref, number, "pull", &mr.Title, &mr.Body, title, body); err != nil {
		return platform.MergeRequest{}, err
	}
	// Storing an edit sets the last activity to this time, and the newest
	// patch is often older than the newest comment.
	mr.UpdatedAt = mr.LastActivityAt
	return mr, nil
}

func (c *Client) EditIssueContent(ctx context.Context, ref platform.RepoRef, number int, title, body *string) (platform.Issue, error) {
	issue, err := c.GetIssue(ctx, ref, number)
	if err != nil {
		return platform.Issue{}, err
	}
	if err := c.editTicket(ctx, ref, number, "issue", &issue.Title, &issue.Body, title, body); err != nil {
		return platform.Issue{}, err
	}
	return issue, nil
}
