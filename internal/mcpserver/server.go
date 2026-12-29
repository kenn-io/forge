package mcpserver

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"go.kenn.io/forge/internal/workspace/agenthandoff"
)

const defaultDiffCacheBytes int64 = 128 << 20

type Options struct {
	Backend        Backend
	Version        string
	DiffCacheBytes int64
}

type Server struct {
	backend                  Backend
	kataToolMu               sync.Mutex
	kataToolEnabled          bool
	mcp                      *mcp.Server
	readOnly                 *mcp.Server
	agentHandoffPollInterval time.Duration
	diffCacheBytes           int64
	diffMu                   sync.Mutex
	diffs                    *diffFileStore
}

func New(opts Options) (*Server, error) {
	if opts.Backend == nil {
		return nil, errors.New("MCP backend is required")
	}
	diffCacheBytes := opts.DiffCacheBytes
	if diffCacheBytes <= 0 {
		diffCacheBytes = defaultDiffCacheBytes
	}
	s := &Server{
		backend:                  opts.Backend,
		agentHandoffPollInterval: agenthandoff.DefaultPollInterval,
		diffCacheBytes:           diffCacheBytes,
	}
	s.mcp = newMCP(opts.Version, serverInstructions, &mcp.ServerCapabilities{
		Prompts:   &mcp.PromptCapabilities{},
		Resources: &mcp.ResourceCapabilities{},
		Tools:     &mcp.ToolCapabilities{},
	})
	s.registerTools()
	s.readOnly = newMCP(opts.Version, readInstructions, &mcp.ServerCapabilities{
		Tools: &mcp.ToolCapabilities{},
	})
	s.registerProviderReadTools(s.readOnly)
	s.registerDiffSummaryTool(s.readOnly)
	return s, nil
}

func newMCP(version, instructions string, capabilities *mcp.ServerCapabilities) *mcp.Server {
	server := mcp.NewServer(
		&mcp.Implementation{Name: "kenn-forge", Version: version},
		&mcp.ServerOptions{Instructions: instructions, Capabilities: capabilities},
	)
	server.AddReceivingMiddleware(omitErrorStructuredContent, reportIgnoredArguments)
	return server
}

type readOnlyKey struct{}

// WithReadOnly limits an MCP request to the tools that read cached pull
// requests and issues. The guard that accepts a read-only credential sets it.
func WithReadOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, readOnlyKey{}, true)
}

// omitErrorStructuredContent drops the zero-valued output the SDK attaches
// to every failed typed tool call. Clients that read structuredContent
// would otherwise take it for a real, empty result; the error lives in the
// text content and io.kenn.forge/error metadata.
func omitErrorStructuredContent(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		result, err := next(ctx, method, req)
		if res, ok := result.(*mcp.CallToolResult); ok && res != nil && res.IsError {
			res.StructuredContent = nil
		}
		return result, err
	}
}

func (s *Server) registerTools() {
	s.registerProviderReadTools(s.mcp)
	s.registerDiffTools()
	s.registerWorklistTools()
	if !s.backend.WorkspacesDisabled() {
		s.registerAgentTools()
		s.registerWorkspaceTargetTools()
		s.syncKataTargetTool()
	}
	s.registerGuidance()
	s.registerAppTools()
	s.registerMediaTools()
}

// registerProviderReadTools adds the tools that also serve read-only clients.
// They must not change provider, worklist or workspace state, or act on agents.
// Forge may still fill its own cache to answer them.
func (s *Server) registerProviderReadTools(server *mcp.Server) {
	s.registerReadTools(server)
	s.registerCandidateTools(server)
	s.registerItemTools(server)
	s.registerStackTools(server)
}

// HTTPHandler serves the single stateless Streamable HTTP MCP endpoint.
func (s *Server) HTTPHandler() http.Handler {
	return s.httpHandler(&mcp.StreamableHTTPOptions{Stateless: true})
}

// TailnetHTTPHandler serves the MCP endpoint behind Tailscale Serve. Serve
// reaches the loopback listener with the public Host, which the SDK's
// localhost DNS-rebinding guard rejects. The caller must validate Host
// against the configured public authority before dispatching here.
func (s *Server) TailnetHTTPHandler() http.Handler {
	return s.httpHandler(&mcp.StreamableHTTPOptions{
		Stateless: true, DisableLocalhostProtection: true,
	})
}

func (s *Server) httpHandler(options *mcp.StreamableHTTPOptions) http.Handler {
	stream := mcp.NewStreamableHTTPHandler(
		func(r *http.Request) *mcp.Server {
			if r.Context().Value(readOnlyKey{}) != nil {
				return s.readOnly
			}
			return s.mcp
		},
		options,
	)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		s.syncKataTargetTool()
		ctx := context.WithValue(r.Context(), workspaceScopeKey{}, r.Header.Get("X-Kenn-Forge-Workspace-ID"))
		stream.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) Close() error {
	s.diffMu.Lock()
	defer s.diffMu.Unlock()
	if s.diffs != nil {
		return s.diffs.Close()
	}
	return nil
}
