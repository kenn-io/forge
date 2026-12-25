package fleettunnel

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDialErrorDropsSplitCharacter(t *testing.T) {
	t.Parallel()
	response := &http.Response{Body: io.NopCloser(strings.NewReader("接続\xe6\x8b"))}
	err := dialError(errors.New("refused"), response)
	assert.EqualError(t, err, "refused: 接続")
}
