package platform

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"regexp"
	"strings"
)

type Metadata struct {
	Kind               Kind
	Label              string
	DefaultHost        string
	AllowNestedOwner   bool
	LowercaseRepoNames bool
}

var validKindRe = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

var builtInMetadata = map[Kind]Metadata{
	KindBitbucket: {Kind: KindBitbucket, Label: "Bitbucket", DefaultHost: DefaultBitbucketHost},
	KindGitHub: {
		Kind:               KindGitHub,
		Label:              "GitHub",
		DefaultHost:        DefaultGitHubHost,
		AllowNestedOwner:   false,
		LowercaseRepoNames: true,
	},
	KindGitLab: {
		Kind:             KindGitLab,
		Label:            "GitLab",
		DefaultHost:      DefaultGitLabHost,
		AllowNestedOwner: true,
	},
	KindForgejo: {
		Kind:             KindForgejo,
		Label:            "Forgejo",
		DefaultHost:      DefaultForgejoHost,
		AllowNestedOwner: false,
	},
	KindGitea: {
		Kind:             KindGitea,
		Label:            "Gitea",
		DefaultHost:      DefaultGiteaHost,
		AllowNestedOwner: false,
	},
	KindTangled: {
		Kind:               KindTangled,
		Label:              "Tangled",
		DefaultHost:        DefaultTangledHost,
		LowercaseRepoNames: true,
	},
}

func NormalizeKind(raw string) (Kind, error) {
	kind := Kind(strings.ToLower(strings.TrimSpace(raw)))
	if kind == "" {
		return KindGitHub, nil
	}
	switch kind {
	case "gh":
		return KindGitHub, nil
	case "gl":
		return KindGitLab, nil
	case "fj":
		return KindForgejo, nil
	case "tea":
		return KindGitea, nil
	case KindGitHub, KindGitLab, KindForgejo, KindGitea, KindBitbucket, KindTangled:
		return kind, nil
	}
	if !validKindRe.MatchString(string(kind)) {
		return "", fmt.Errorf("unsupported platform %q", raw)
	}
	return kind, nil
}

func MetadataFor(kind Kind) (Metadata, bool) {
	kind, err := NormalizeKind(string(kind))
	if err != nil {
		return Metadata{}, false
	}
	meta, ok := builtInMetadata[kind]
	return meta, ok
}

func DefaultHost(kind Kind) (string, bool) {
	meta, ok := MetadataFor(kind)
	if !ok || meta.DefaultHost == "" {
		return "", false
	}
	return meta.DefaultHost, true
}

func HostOrDefault(kind Kind, host string) (string, bool) {
	host = strings.TrimSpace(host)
	if host != "" {
		return host, true
	}
	return DefaultHost(kind)
}

func AllowsNestedOwner(kind Kind) bool {
	meta, ok := MetadataFor(kind)
	if !ok {
		return true
	}
	return meta.AllowNestedOwner
}

func LowercaseRepoNames(kind Kind) bool {
	meta, ok := MetadataFor(kind)
	return ok && meta.LowercaseRepoNames
}

var fullCommitID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// IsFullCommitID reports whether value is a whole lowercase commit ID.
func IsFullCommitID(value string) bool {
	return fullCommitID.MatchString(value)
}

// FetchesHeadByCommit reports whether Git fetches a pull request's head from
// its base repository by commit ID. Such a head needs no source branch, which
// may have moved, be gone, or never have been named.
func FetchesHeadByCommit(kind Kind) bool {
	normalized, err := NormalizeKind(string(kind))
	return err == nil && normalized == KindTangled
}

// EventMetadataJSON encodes the metadata of a timeline event. The metadata must
// hold only strings, numbers, booleans, and lists, maps, or structs of them, so
// encoding cannot fail: text that is not valid UTF-8 gets replacement characters
// instead of losing the metadata. It panics on any other type.
func EventMetadataJSON(metadata any) string {
	encoded, err := json.Marshal(metadata, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
	if err != nil {
		panic(fmt.Sprintf("encode event metadata %T: %v", metadata, err))
	}
	return string(encoded)
}

// MergeRequestHeadRef returns the ref used to store a merge request's
// head commit on the given platform: GitLab serves
// refs/merge-requests/<n>/head, while GitHub, Forgejo, and Gitea serve
// refs/pull/<n>/head. Bitbucket uses a local ref populated from the source branch.
// Tangled serves no pull refs, so Forge fetches the head commit into its own ref.
// Unknown platforms fall back to the refs/pull form.
func MergeRequestHeadRef(kind Kind, number int) string {
	normalized, err := NormalizeKind(string(kind))
	if err == nil && normalized == KindGitLab {
		return fmt.Sprintf("refs/merge-requests/%d/head", number)
	}
	if err == nil && normalized == KindBitbucket {
		return fmt.Sprintf("refs/pull-requests/%d/from", number)
	}
	if err == nil && normalized == KindTangled {
		return fmt.Sprintf("refs/tangled/pulls/%d/head", number)
	}
	return fmt.Sprintf("refs/pull/%d/head", number)
}
