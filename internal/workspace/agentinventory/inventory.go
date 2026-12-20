// Package agentinventory describes a passive observation of a single node.
// It deliberately excludes native conversation IDs and runtime configuration.
package agentinventory

import (
	"time"

	"go.kenn.io/forge/platform"
)

type Snapshot struct {
	ObservedAt time.Time
	Workspaces []Workspace
	Unknowns   []string
}

type Workspace struct {
	WorkspaceID  string
	Associations []Association
	Agents       []Agent
	Unknowns     []string
}

// Association identifies a visible source item or related pull request.
type Association struct {
	Type, Provider, PlatformHost              string
	RepoKey                                   platform.RepositoryKey
	Number                                    int
	DaemonID, ProjectUID, IssueUID, ProjectID string
}

type Agent struct {
	RuntimeSessionKey, TargetKey, Kind, Status, Origin string
	Agent, State                                       string
	LastActivityAt                                     *time.Time
	Unknowns                                           []string
}
