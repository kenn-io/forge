package generated_test

import (
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/apiclient/generated"
)

func TestBulkAddReposRequestBody(t *testing.T) {
	owner, name := "acme", "widget"
	request, err := generated.NewBulkAddReposRequest(t.Context(), "http://forge.test", &generated.BulkAddReposRequestOptions{
		Body: &generated.BulkAddReposRequest{Repos: []generated.BulkAddRepoRequest{{Provider: "github", Owner: &owner, Name: &name}}},
	})
	require.NoError(t, err)
	body, err := io.ReadAll(request.Body)
	require.NoError(t, err)
	assert.JSONEq(t, `{"repos":[{"provider":"github","owner":"acme","name":"widget"}]}`, string(body))
}
