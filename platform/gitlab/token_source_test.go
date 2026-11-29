package gitlab

import (
	"context"

	"go.kenn.io/forge/internal/testutil/tokenauthtest"
)

var testTokenSource = tokenauthtest.Source

type mutableTestTokenSource struct {
	token string
}

func newMutableTestTokenSource(token string) *mutableTestTokenSource {
	return &mutableTestTokenSource{token: token}
}

func (s *mutableTestTokenSource) Token(context.Context) (string, error) {
	return s.token, nil
}

func (s *mutableTestTokenSource) Invalidate(string) {}
