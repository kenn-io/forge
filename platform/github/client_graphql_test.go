package github

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGraphQLFailureReason(t *testing.T) {
	for _, typ := range []string{"", "INTERNAL", "FORBIDDEN", "NOT_FOUND", "UNPROCESSABLE", "RATE_LIMITED", "STALE_DATA"} {
		err := joinGraphQLErrorMessages([]graphQLError{{Type: "FORBIDDEN", Message: "locked"}, {Type: typ, Message: "detail"}})
		assert.Equal(t, "locked; detail", err.Error())
		if typ == "" || typ == "INTERNAL" {
			assert.Empty(t, err.ProviderReason(), typ)
		} else {
			assert.Equal(t, "locked; detail", err.ProviderReason(), typ)
		}
	}
}
