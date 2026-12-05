package db

import "testing"

func TestRepoPath(t *testing.T) {
	if got := RepoPath("", "site"); got != "site" {
		t.Fatalf("local repo path = %q", got)
	}
	if got := RepoPath("acme", "site"); got != "acme/site" {
		t.Fatalf("provider repo path = %q", got)
	}
}
