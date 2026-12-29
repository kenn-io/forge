package mcpserver_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/gitclone"
	mcpserver "go.kenn.io/forge/internal/mcpserver"
	"go.kenn.io/forge/internal/server/mcpapi"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
)

// cloneDiffBackend serves pull diffs straight from a clone.
type cloneDiffBackend struct {
	mcpserver.Backend
	clones     *gitclone.Manager
	base, head string
}

func (b cloneDiffBackend) GetPullDiff(
	ctx context.Context, _ mcpserver.ItemIdentity, _ bool,
) (mcpserver.Diff, error) {
	result, err := b.clones.Diff(ctx, "github", "github.com", "acme", "widget", b.base, b.head, false)
	if err != nil {
		return mcpserver.Diff{}, err
	}
	return mcpserver.Diff{Files: mcpapi.McpDiffFiles(result.Files, true)}, nil
}

func (cloneDiffBackend) WorkspacesDisabled() bool { return false }

func (cloneDiffBackend) KataTargetsAvailable() bool { return false }

type emittedDiff struct {
	Files []struct {
		IsBinary bool `json:"is_binary"`
	} `json:"files"`
	DiffFile struct {
		Path string `json:"path"`
	} `json:"diff_file"`
}

type treeFile struct{ mode, path, content string }

func TestEmittedDiffAppliesLikeGit(t *testing.T) {
	t.Parallel()
	const text = "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten\n"
	tests := []struct {
		name       string
		base, head []treeFile
		binary     bool
	}{
		{"new executable", nil, []treeFile{{"100755", "build.sh", "echo hi\n"}}, false},
		{"new empty executable", nil, []treeFile{{"100755", "build.sh", ""}}, false},
		{"new empty file", nil, []treeFile{{"100644", "empty file", ""}}, false},
		{"new symlink", nil, []treeFile{{"120000", "link", "target"}}, false},
		{"deleted executable", []treeFile{{"100755", "build.sh", "echo hi\n"}}, nil, false},
		{"deleted empty executable", []treeFile{{"100755", "build.sh", ""}}, nil, false},
		{"mode only", []treeFile{{"100644", "run me.sh", text}}, []treeFile{{"100755", "run me.sh", text}}, false},
		{"mode and edit", []treeFile{{"100755", "run.sh", text}}, []treeFile{{"100644", "run.sh", text + "x\n"}}, false},
		{
			"edited copy",
			[]treeFile{{"100644", "source.txt", text}},
			[]treeFile{{"100644", "source.txt", text + "original\n"}, {"100644", "target.txt", text + "extra\n"}},
			false,
		},
		{
			"exact copy",
			[]treeFile{{"100644", "source.txt", text}},
			[]treeFile{{"100644", "source.txt", text + "original\n"}, {"100755", "a target.txt", text}},
			false,
		},
		{"pure rename", []treeFile{{"100644", "old name", text}}, []treeFile{{"100644", "new name", text}}, false},
		{"rename mode", []treeFile{{"100644", "old", text}}, []treeFile{{"100755", "new", text}}, false},
		{"rename mode edit", []treeFile{{"100644", "old", text}}, []treeFile{{"100755", "new", text + "x\n"}}, false},
		{"crlf to lf", []treeFile{{"100644", "a.txt", "keep\r\nfixed\r\nlast\r\n"}}, []treeFile{{"100644", "a.txt", "keep\r\nfixed\nlast\r\n"}}, false},
		{"crlf edit", []treeFile{{"100644", "a.txt", "keep\r\nold\r\n\r\n"}}, []treeFile{{"100644", "a.txt", "keep\r\nnew\r\n\r\n"}}, false},
		{"crlf missing newline", []treeFile{{"100644", "a.txt", "keep\r\nold\r"}}, []treeFile{{"100644", "a.txt", "keep\r\nnew\r"}}, false},
		{"lose newline", []treeFile{{"100644", "a.txt", "keep\nold\n"}}, []treeFile{{"100644", "a.txt", "keep\nold"}}, false},
		{"gain newline", []treeFile{{"100644", "a.txt", "keep\nold"}}, []treeFile{{"100644", "a.txt", "keep\nold\n"}}, false},
		{"no newline context", []treeFile{{"100644", "a.txt", "a\nold"}}, []treeFile{{"100644", "a.txt", "b\nold"}}, false},
		{"no newline append", []treeFile{{"100644", "a.txt", "a\nold"}}, []treeFile{{"100644", "a.txt", "a\nold\nnew"}}, false},
		{"no newline cut", []treeFile{{"100644", "a.txt", "a\nold\nnew"}}, []treeFile{{"100644", "a.txt", "a\nold"}}, false},
		{"binary edit", []treeFile{{"100644", "i.bin", "a\x00b"}}, []treeFile{{"100644", "i.bin", "a\x00c"}}, true},
		{"binary add", nil, []treeFile{{"100755", "i.bin", "a\x00c"}}, true},
		{"binary delete", []treeFile{{"100755", "i.bin", "a\x00c"}}, nil, true},
		{"binary mode", []treeFile{{"100644", "i.bin", "a\x00c"}}, []treeFile{{"100755", "i.bin", "a\x00c"}}, true},
		{"binary mode edit", []treeFile{{"100644", "i.bin", "a\x00c"}}, []treeFile{{"100755", "i.bin", "a\x00d"}}, true},
		{"binary rename", []treeFile{{"100644", "i.bin", "\x00" + text}}, []treeFile{{"100644", "j.bin", "\x00" + text}}, true},
		{"binary rename edit", []treeFile{{"100644", "i.bin", "\x00" + text}}, []treeFile{{"100644", "j.bin", "\x00" + text + "x"}}, true},
		{"binary rename mode edit", []treeFile{{"100644", "i.bin", "\x00" + text}}, []treeFile{{"100755", "j.bin", "\x00" + text + "x"}}, true},
		{"binary copy edit", []treeFile{{"100644", "i.bin", "\x00" + text}}, []treeFile{{"100644", "i.bin", "\x00" + text + "y"}, {"100644", "j.bin", "\x00" + text + "x"}}, true},
		{"text to binary", []treeFile{{"100644", "i", text}}, []treeFile{{"100644", "i", "\x00a"}}, true},
		{"symlink retarget", []treeFile{{"120000", "l", "a"}}, []treeFile{{"120000", "l", "b"}}, false},
		{"symlink to file", []treeFile{{"120000", "l", "a"}}, []treeFile{{"100644", "l", "hello\nb\n"}}, false},
		{"file to symlink", []treeFile{{"100755", "l", "hello\nb\n"}}, []treeFile{{"120000", "l", "a"}}, false},
		{"empty file to symlink", []treeFile{{"100644", "l", ""}}, []treeFile{{"120000", "l", "a"}}, false},
		{"binary file to symlink", []treeFile{{"100644", "l", "\x00a"}}, []treeFile{{"120000", "l", "a"}}, true},
		{"submodule", []treeFile{{"160000", "s", strings.Repeat("1", 40)}}, []treeFile{{"160000", "s", strings.Repeat("2", 40)}}, false},
		{"submodule add", nil, []treeFile{{"160000", "s", strings.Repeat("2", 40)}}, false},
		{
			"unusual names",
			[]treeFile{{"100644", "a\u2028b", "x\n"}, {"100644", "a\x7fb", "x\n"}, {"100644", "a\tb\"c\\d", "x\n"}, {"100644", "é\a", "x\n"}, {"100644", "é ", "x\n"}, {"100644", "sp ace", "x\n"}, {"100644", "\u0085 ", "x\n"}},
			[]treeFile{{"100644", "a\u2028b", "y\n"}, {"100644", "a\x7fb", "y\n"}, {"100644", "a\tb\"c\\d", "y\n"}, {"100644", "é\a", "y\n"}, {"100644", "é ", "y\n"}, {"100644", "sp ace", "y\n"}, {"100644", "\u0085 ", "y\n"}},
			false,
		},
		{"non-UTF-8 name with a quote", nil, []treeFile{{"100644", "part-\xff\".txt", "x\n"}}, false},
		{"trailing space mode", []treeFile{{"100644", "a b ", "x\n"}}, []treeFile{{"100755", "a b ", "x\n"}}, false},
		{"trailing space binary", []treeFile{{"100644", "a b ", "\x00\n"}}, []treeFile{{"100755", "a b ", "\x00x\n"}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			var stream strings.Builder
			for _, tree := range [][]treeFile{tt.base, tt.head} {
				stream.WriteString("commit refs/heads/main\ncommitter Test <test@example.test> 1700000000 +0000\ndata 0\ndeleteall\nM 100644 inline seed\ndata 5\nseed\n\n")
				for _, f := range tree {
					if f.mode == "160000" {
						fmt.Fprintf(&stream, "M 160000 %s %s\n", f.content, f.path)
						continue
					}
					name := `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(f.path) + `"`
					fmt.Fprintf(&stream, "M %s inline %s\ndata %d\n%s\n", f.mode, name, len(f.content), f.content)
				}
			}
			remote := gitfixture.ScratchDir(t)
			gitfixture.Run(t, remote, "init", "--bare")
			runner := gitsafe.Runner().WithConfig("core.protectNTFS", "false")
			_, stderr, err := runner.Run(t.Context(), remote, strings.NewReader(stream.String()), "fast-import", "--quiet")
			require.NoError(err, string(stderr))
			base := gitfixture.SHA(t, remote, "main~1")
			head := gitfixture.SHA(t, remote, "main")

			clones := gitclone.New(t.TempDir(), nil)
			t.Cleanup(clones.Wait)
			require.NoError(clones.EnsureClone(t.Context(), "github", "github.com", "acme", "widget", remote))
			clone, err := clones.ClonePath("github", "github.com", "acme", "widget")
			require.NoError(err)
			// The user's quoting config must not change what the parser reads.
			gitfixture.Run(t, clone, "config", "core.quotePath", "false")
			companion, err := mcpserver.New(mcpserver.Options{
				Backend: cloneDiffBackend{clones: clones, base: base, head: head}, Version: "test",
			})
			require.NoError(err)
			t.Cleanup(func() { require.NoError(companion.Close()) })
			server := httptest.NewServer(companion.HTTPHandler())
			t.Cleanup(server.Close)
			out := callTool[emittedDiff](t, connectHTTPMCP(t, server.URL+"/mcp", ""), "kenn_forge_get_item_diff", map[string]any{
				"emit_diff_file": true,
				"item": map[string]any{
					"type": "pr", "provider": "github", "platform_repo_id": 1,
					"owner": "acme", "name": "widget", "number": 1,
				},
			})
			patch, err := os.ReadFile(out.DiffFile.Path)
			require.NoError(err)

			list, err := clones.DiffFiles(t.Context(), "github", "github.com", "acme", "widget", base, head)
			require.NoError(err)
			require.Len(out.Files, len(list))
			for i, file := range list {
				assert.Equal(t, tt.binary, file.IsBinary, "file list flag for %q", file.Path)
				assert.Equal(t, tt.binary, out.Files[i].IsBinary, "full diff flag for %q", file.Path)
			}

			// Apply to a bare index, so modes and names do not depend on the host.
			gitfixture.Run(t, remote, "read-tree", base)
			_, stderr, err = runner.Run(
				t.Context(), remote, bytes.NewReader(patch), "apply", "--cached", "--whitespace=nowarn", "-",
			)
			require.NoError(err, "%s\n%s", stderr, patch)
			tree := strings.TrimSpace(string(gitfixture.Run(t, remote, "write-tree")))
			assert.Equal(t, gitfixture.SHA(t, remote, head+"^{tree}"), tree, "%s", patch)
		})
	}
}
