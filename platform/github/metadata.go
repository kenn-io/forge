package github

import (
	"encoding/json/v2"

	"go.kenn.io/forge/platform"
)

func WithCommitOrderMetadata(metadataJSON string, listOrder int, stableOrder int) string {
	metadata := map[string]any{}
	if metadataJSON != "" {
		var existing map[string]any
		if err := json.Unmarshal([]byte(metadataJSON), &existing); err == nil && existing != nil {
			metadata = existing
		}
	}
	metadata["commit_order"] = listOrder
	metadata["commit_order_key"] = stableOrder
	encoded, err := json.Marshal(metadata, json.Deterministic(true))
	if err != nil {
		return metadataJSON
	}
	return string(encoded)
}

func NormalizeCommentVisibilityMetadata(visibility CommentVisibility) string {
	if !visibility.Hidden {
		return ""
	}
	metadata := map[string]any{"provider_hidden": true}
	if visibility.Reason != "" {
		metadata["provider_hidden_reason"] = visibility.Reason
	}
	return platform.EventMetadataJSON(metadata)
}

// CommentVisibility carries GitHub GraphQL-only moderation state alongside
// the REST-shaped comment objects used by the existing sync pipeline.
type CommentVisibility struct {
	Hidden bool
	Reason string
}

func WithActorAccountType(metadataJSON, account string) string {
	kind := accountType(account)
	if kind == "" || kind == "unknown" {
		return metadataJSON
	}
	metadata := map[string]any{}
	if metadataJSON != "" {
		if err := json.Unmarshal([]byte(metadataJSON), &metadata); err != nil {
			return metadataJSON
		}
	}
	if metadata == nil {
		metadata = map[string]any{}
	}
	metadata["actor_account_type"] = string(kind)
	encoded, err := json.Marshal(metadata, json.Deterministic(true))
	if err != nil {
		return metadataJSON
	}
	return string(encoded)
}

func WithProviderOutdated(metadataJSON string, outdated bool) string {
	if !outdated {
		return metadataJSON
	}
	metadata := map[string]any{}
	if metadataJSON != "" {
		if err := json.Unmarshal([]byte(metadataJSON), &metadata); err != nil {
			return metadataJSON
		}
	}
	if metadata == nil {
		metadata = map[string]any{}
	}
	metadata["provider_outdated"] = true
	encoded, err := json.Marshal(metadata, json.Deterministic(true))
	if err != nil {
		return metadataJSON
	}
	return string(encoded)
}
