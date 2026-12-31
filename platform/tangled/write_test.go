package tangled_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/tangled"
)

const (
	ticketSeven = "at://" + repoDID + "/org.tangled.track.ticket/7"
	// This key and time are from a real comment, created 2026-12-31T16:01:09Z.
	commentURI   = "at://" + repoDID + "/org.tangled.feed.comment/3n5y2kvfyebmi"
	commentKeyID = 1798732869138759
)

// fakeCLI stands in for the tangled command. It records each run as its
// arguments and stdin, and calls apply so a test can change what the API says.
type fakeCLI struct {
	runs   []string
	stdout string
	err    error
	apply  func()
}

func (f *fakeCLI) run(_ context.Context, stdin string, args ...string) ([]byte, error) {
	f.runs = append(f.runs, strings.Join(args, " ")+" < "+stdin)
	if f.err == nil && f.apply != nil {
		f.apply()
	}
	return []byte(f.stdout), f.err
}

func writingClient(t *testing.T, api *fakeAPI, cli *fakeCLI) *tangled.Client {
	t.Helper()
	client, err := tangled.NewClient("tangled.org", api, nil, cli.run)
	require.NoError(t, err)
	return client
}

func commentList(uris ...string) string {
	items := make([]string, 0, len(uris))
	for _, uri := range uris {
		items = append(items, `{"uri":"`+uri+`","editor":"`+authorDID+`","body":{"text":"Looks good"},"createdAt":"2026-01-02T05:00:00Z"}`)
	}
	return `{"output":{"items":[` + strings.Join(items, ",") + `]},"data":{` + accountsData + `}}`
}

func ticketReplies(state, target string) map[string]string {
	return map[string]string{
		"org.tangled.track.getTicketView":         ticketView(state, target),
		"org.tangled.feed.listComments":           `{"total":0,"items":[]}`,
		"org.tangled.temp.track.listTicketEvents": stateEvents,
		"org.tangled.temp.review.listPatches":     patchList("1", headOne, "2026-01-02T04:00:00Z"),
		"org.tangled.bobbin.awaitRecord":          `{"status":"indexed"}`,
	}
}

func TestPostedCommentIsReturnedAsTangledStoredIt(t *testing.T) {
	api := &fakeAPI{replies: map[string]string{
		"org.tangled.feed.listComments":  commentList(commentURI),
		"org.tangled.bobbin.awaitRecord": `{"status":"indexed"}`,
	}}
	cli := &fakeCLI{stdout: `{"uri":"` + commentURI + `","cid":"c1"}`}

	event, err := writingClient(t, api, cli).CreateMergeRequestComment(t.Context(), repoRef(t), 7, "-Looks good\n")

	require.NoError(t, err)
	assert.Equal(t, []string{"comment create " + ticketSeven + " --body - --template json < -Looks good\n"}, cli.runs)
	assert.Equal(t, "author.example", event.Author)
	assert.Equal(t, "Looks good", event.Body)
	assert.Equal(t, commentURI, event.DedupeKey)
	assert.EqualValues(t, commentKeyID, event.PlatformID)
}

// Reporting a failure would invite the user to post the comment twice.
func TestPostedCommentSucceedsWhenTangledCannotShowItYet(t *testing.T) {
	cli := &fakeCLI{stdout: `{"uri":"` + commentURI + `","cid":"c1"}`}

	event, err := writingClient(t, &fakeAPI{}, cli).CreateIssueComment(t.Context(), repoRef(t), 7, "Looks good")

	require.NoError(t, err)
	assert.Equal(t, "Looks good", event.Body)
	assert.Equal(t, commentURI, event.DedupeKey)
	assert.EqualValues(t, commentKeyID, event.PlatformID)
}

func TestCommentEditsAndDeletesFindTheCommentByItsID(t *testing.T) {
	api := &fakeAPI{replies: map[string]string{"org.tangled.feed.listComments": commentList("at://c/1", commentURI)}}
	cli := &fakeCLI{stdout: `{"uri":"` + commentURI + `"}`}
	client := writingClient(t, api, cli)

	event, err := client.EditIssueComment(t.Context(), repoRef(t), 7, commentKeyID, "Fixed\n")
	require.NoError(t, err)
	assert.Equal(t, "Fixed", event.Body)
	assert.Equal(t, "author.example", event.Author)
	require.NoError(t, client.DeleteMergeRequestComment(t.Context(), repoRef(t), 7, commentKeyID))
	assert.Equal(t, []string{
		"comment edit " + commentURI + " --body - --template json < Fixed",
		"comment delete " + commentURI + " --template json < ",
	}, cli.runs)
}

func TestCommentWritesRefuseAnIDThatNamesNoSingleComment(t *testing.T) {
	// The last two keys differ only in the bits that the ID leaves out.
	sameMoment := []string{commentURI, strings.TrimSuffix(commentURI, "i") + "j"}
	for name, test := range map[string]struct {
		comments []string
		id       int64
		code     platform.PlatformErrorCode
	}{
		"unknown":         {[]string{commentURI}, commentKeyID + 1, platform.ErrCodeNotFound},
		"key without ID":  {[]string{"at://c/1"}, 0, platform.ErrCodeNotFound},
		"two at one time": {sameMoment, commentKeyID, platform.ErrCodeConflict},
	} {
		t.Run(name, func(t *testing.T) {
			cli := &fakeCLI{}
			client := writingClient(t, &fakeAPI{replies: map[string]string{"org.tangled.feed.listComments": commentList(test.comments...)}}, cli)

			err := client.DeleteIssueComment(t.Context(), repoRef(t), 7, test.id)

			require.ErrorIs(t, err, &platform.Error{Code: test.code})
			assert.Empty(t, cli.runs)
		})
	}
}

func TestClosingReportsTheStateAndWhoClosedIt(t *testing.T) {
	api := &fakeAPI{replies: ticketReplies("open", "")}
	cli := &fakeCLI{stdout: `{"uri":"` + ticketSeven + `","cid":"c2"}`, apply: func() {
		api.replies["org.tangled.track.getTicketView"] = ticketView("closed", "")
	}}

	issue, err := writingClient(t, api, cli).SetIssueState(t.Context(), repoRef(t), 7, "closed")

	require.NoError(t, err)
	assert.Equal(t, []string{"issue close " + ticketSeven + " --template json < "}, cli.runs)
	assert.Equal(t, "closed", issue.State)
	assert.Equal(t, "did:plc:other", issue.ClosedBy)
}

func TestStateChangeSucceedsWhenTangledStillShowsTheOldState(t *testing.T) {
	cli := &fakeCLI{stdout: `{"uri":"` + ticketSeven + `","cid":"c2"}`}
	client := writingClient(t, &fakeAPI{replies: ticketReplies("open", "main")}, cli)

	mr, err := client.SetMergeRequestState(t.Context(), repoRef(t), 7, "closed")

	require.NoError(t, err)
	assert.Equal(t, []string{"pull close " + ticketSeven + " --template json < "}, cli.runs)
	assert.Equal(t, "closed", mr.State)
	assert.NotNil(t, mr.ClosedAt)
}

func TestAMergedPullRequestCannotBeClosedOrReopened(t *testing.T) {
	for _, state := range []string{"open", "closed"} {
		cli := &fakeCLI{}
		client := writingClient(t, &fakeAPI{replies: ticketReplies("completed", "main")}, cli)

		_, err := client.SetMergeRequestState(t.Context(), repoRef(t), 7, state)

		require.ErrorIs(t, err, &platform.Error{Code: platform.ErrCodeConflict}, state)
		assert.Empty(t, cli.runs, "Tangled itself would overwrite the merge")
	}
}

// Forge checks for a merge before it writes, but the CLI replaces any state.
// The caller disconnects during the write, which must not stop the repair.
func TestAMergeThatLandsDuringACloseIsRestored(t *testing.T) {
	event := func(at, state string) string {
		return `{"$type":"org.tangled.temp.track.listTicketEvents#eventStateChanged","actor":"` + authorDID + `","createdAt":"` + at + `","state":"` + state + `"}`
	}
	api := &fakeAPI{replies: ticketReplies("open", "main")}
	api.replies["org.tangled.temp.track.listTicketEvents"] = `{"output":{"events":[` +
		event("2026-01-04T00:00:00Z", "completed") + `,` + event("2026-01-04T00:00:01Z", "closed") + `]},"data":{}}`
	ctx, disconnect := context.WithCancel(t.Context())
	cli := &fakeCLI{stdout: `{"uri":"` + ticketSeven + `","cid":"c2"}`, apply: disconnect}

	_, err := writingClient(t, api, cli).SetMergeRequestState(ctx, repoRef(t), 7, "closed")

	require.ErrorIs(t, err, &platform.Error{Code: platform.ErrCodeConflict})
	assert.Equal(t, []string{
		"pull close " + ticketSeven + " --template json < ",
		"pull merge " + ticketSeven + " --manual --template json < ",
	}, cli.runs)
}

// The API can still show the values from before the previous write.
func TestAWriteReachesTheCLIEvenWhenTheAPIAlreadyShowsItsValues(t *testing.T) {
	title, body, comment := "Add gears", "\n", "Looks good"
	replies := ticketReplies("open", "")
	cli := &fakeCLI{err: &tangled.CLIError{Message: ticketSeven + " already has these values, so the edit was not made"}}
	client := writingClient(t, &fakeAPI{replies: replies}, cli)

	issue, err := client.EditIssueContent(t.Context(), repoRef(t), 7, &title, &body)
	require.NoError(t, err)
	assert.Equal(t, title, issue.Title)
	assert.Empty(t, issue.Body)
	replies["org.tangled.feed.listComments"] = commentList(commentURI)
	_, err = client.EditIssueComment(t.Context(), repoRef(t), 7, commentKeyID, comment)
	require.NoError(t, err)
	replies["org.tangled.feed.listComments"] = `{"total":0,"items":[]}`
	cli.err = nil // an unchanged state is no error and prints nothing
	_, err = client.SetIssueState(t.Context(), repoRef(t), 7, "open")
	require.NoError(t, err)
	assert.Equal(t, []string{
		"issue edit " + ticketSeven + " --title=" + title + " --body - --template json < ",
		"comment edit " + commentURI + " --body - --template json < " + comment,
		"issue reopen " + ticketSeven + " --template json < ",
	}, cli.runs)
}

func TestAnEditOfADescriptionThatChangedIsRefused(t *testing.T) {
	expected, body := "An older description", "Mine"
	cli := &fakeCLI{}
	client := writingClient(t, &fakeAPI{replies: ticketReplies("open", "main")}, cli)

	current, err := client.EditMergeRequestContent(t.Context(), repoRef(t), 7, nil, &body, &expected)

	require.ErrorIs(t, err, platform.ErrStaleState)
	assert.Equal(t, 7, current.Number, "the editor shows the text that was read")
	assert.Empty(t, cli.runs)
}

func TestPullRequestEditKeepsTheLastActivity(t *testing.T) {
	title := "Add more gears"
	client := writingClient(t, &fakeAPI{replies: ticketReplies("open", "main")}, &fakeCLI{stdout: `{"uri":"` + ticketSeven + `"}`})

	mr, err := client.EditMergeRequestContent(t.Context(), repoRef(t), 7, &title, nil, nil)

	require.NoError(t, err)
	assert.Equal(t, title, mr.Title)
	assert.Equal(t, mr.LastActivityAt, mr.UpdatedAt)
}

func TestWriteLoginExplainsWhatTheUserHasToDo(t *testing.T) {
	status := func(status string, valid string) string {
		return `[{"current":false,"handle":"other.example","valid":true,"status":"valid"},
			{"current":true,"handle":"author.example","valid":` + valid + `,"status":"` + status + `"}]`
	}
	failed := &tangled.CLIError{Message: "The session expired"}
	for name, test := range map[string]struct {
		cli     fakeCLI
		missing bool
		says    string
	}{
		"logged in":             {cli: fakeCLI{stdout: status("valid", "true")}},
		"other login expired":   {cli: fakeCLI{stdout: status("valid", "true"), err: failed}},
		"current login expired": {cli: fakeCLI{stdout: status("expired", "false"), err: failed}, missing: true, says: "tangled auth login author.example"},
		"logged out":            {cli: fakeCLI{err: &tangled.CLIError{Message: "Not logged in"}}, missing: true, says: "Not logged in"},
		"not installed":         {cli: fakeCLI{err: tangled.ErrCLINotInstalled}, missing: true, says: "not installed"},
		"server unreachable":    {cli: fakeCLI{stdout: status("unreachable", "false")}, says: "could not check"},
	} {
		t.Run(name, func(t *testing.T) {
			err := writingClient(t, &fakeAPI{}, &test.cli).CheckWriteLogin(t.Context())
			if test.says == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, test.says)
			missing := &platform.Error{Code: platform.ErrCodeMissingToken}
			if test.missing {
				require.ErrorIs(t, err, missing)
			} else {
				require.NotErrorIs(t, err, missing)
			}
		})
	}
}
