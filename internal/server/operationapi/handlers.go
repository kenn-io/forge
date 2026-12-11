package operationapi

import (
	context "context"
	sync "sync"
	time "time"

	dbpkg "go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	httpapi "go.kenn.io/forge/internal/server/httpapi"
)

// Handlers holds the server state and cross-package calls this package's
// handlers use. The server package builds it in wireHandlers and shares
// mutable server fields by pointer.
type Handlers struct {
	// ProbeStop ends when server shutdown starts. Shared credential probes
	// run under it so no single request cancels them but shutdown does.
	ProbeStop                    context.Context
	Now                          *func() time.Time
	RepoResolver                 *httpapi.RepositoryResolver
	WriteCredProbeInFlight       *map[string]chan struct{}
	WriteCredProbeMu             *sync.Mutex
	WriteCredProbeGen            *uint64
	WriteCredProbes              *map[string]WriteCredentialProbe
	MergeRequestAuthoredByViewer func(ctx context.Context, repo dbpkg.Repo, mr dbpkg.MergeRequest) bool
	MutationRateLimitedReason    func(repo dbpkg.Repo, bucket ApiBucket) RateLimitAvailability
	OperationRateLimitBuckets    func(repo dbpkg.Repo, op OperationDescriptor) ([]ApiBucket, bool)
	ProviderHostOutage           func(repo dbpkg.Repo) (ghclient.ProviderHostOutage, bool)
	WriteCredentialGateForRepo   func(repo dbpkg.Repo) WriteCredentialGate
}
