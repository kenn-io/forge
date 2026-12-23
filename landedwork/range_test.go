package landedwork_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/landedwork"
)

func TestRebaseFileChanges(t *testing.T) {
	for _, method := range []string{"rebase", "squash", "automatic"} {
		for _, tc := range []struct {
			name, path, old, source, replay string
			mode                            bool
			accept                          bool
		}{
			{"repeated removal same position", "text", "old\nkeep\nold\nkeep\n", "new\nkeep\nold\nkeep\n", "new\nkeep\nold\nkeep\n", false, true},
			{"repeated insertion same position", "text", "old\nkeep\nold\nkeep\n", "old\nnew\nkeep\nold\nkeep\n", "old\nnew\nkeep\nold\nkeep\n", false, true},
			{"repeated closing brace newline", "text", "{\n}\n{\n}", "{\n}\n{\n}\n", "{\n}\n{\n}\n", false, true},
			{"binary exact", "data.bin", "old\x00", "new\x00", "new\x00", false, true},
			{"binary differs", "data.bin", "old\x00", "new\x00", "other\x00", false, false},
			{"raw name and bytes", "odd\n\xff.txt", "old\xff\n", "new\xfe\n", "new\xfe\n", false, true},
			{"missing newline", "text", "old\n", "new", "new", false, true},
			{"old missing newline", "text", "old", "new\n", "new\n", false, true},
			{"newline differs", "text", "old\n", "new", "new\n", false, false},
			{"mode differs", "script", "old\n", "new\n", "new\n", true, false},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				require := require.New(t)
				assert := assert.New(t)
				f := buildFixture(t, false)
				// Git trees support raw path bytes that the host filesystem may reject.
				commitFile := func(parent, path, content, mode, message string) string {
					t.Helper()
					blob, stderr, err := f.repo.Runner.Run(t.Context(), f.repo.Root, strings.NewReader(content), "hash-object", "-w", "--stdin")
					require.NoError(err, "%s", stderr)
					f.repo.Run("read-tree", parent)
					entry := mode + " " + strings.TrimSpace(string(blob)) + "\t" + path + "\x00"
					_, stderr, err = f.repo.Runner.Run(t.Context(), f.repo.Root, strings.NewReader(entry), "update-index", "-z", "--index-info")
					require.NoError(err, "%s", stderr)
					tree := f.repo.Run("write-tree")
					return f.repo.Run("commit-tree", tree, "-p", parent, "-m", message)
				}
				base := commitFile(f.base, tc.path, tc.old, "100644", "file base")
				f.source = []string{commitFile(base, tc.path, tc.source, "100644", "source")}
				f.base = commitFile(base, "unrelated", "context\n", "100644", "advance")
				mode := "100644"
				if tc.mode {
					mode = "100755"
				}
				f.head = commitFile(f.base, tc.path, tc.replay, mode, "replay")
				ctx, p := f.prepare(t)
				e := fixtureEvidence(f, p, method)
				if method == "automatic" {
					e.Candidates[0].Method, e.Candidates[0].MethodEvidence = "", ""
					e.Capabilities.SingleParentCorrespondence = true
				}
				e.Capabilities.Rebase = true
				r, err := landedwork.Analyze(ctx, p, e, fixtureLimits())
				require.NoError(err)
				assert.Equal(tc.accept, r.Coverage.Complete)
				if tc.accept {
					assert.Len(r.Landings, 1)
				} else {
					assert.Empty(r.Landings)
				}
			})
		}
	}
}

func TestRebaseOldSideNewline(t *testing.T) {
	for _, method := range []string{"rebase", "squash", "automatic"} {
		for _, tc := range []struct {
			name, sourceOld, replayOld string
			accept                     bool
		}{
			{"matching", "old", "old", true},
			{"source missing newline", "old", "old\n", false},
			{"replay missing newline", "old\n", "old", false},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				require := require.New(t)
				assert := assert.New(t)
				f := buildFixture(t, false)
				f.repo.Checkout("-b", "newline-source", f.base)
				f.repo.CommitFile("text", tc.sourceOld, "source base")
				f.source = []string{f.repo.CommitFile("text", "new\n", "source")}
				f.repo.Checkout("-b", "newline-replay", f.base)
				f.base = f.repo.CommitFile("text", tc.replayOld, "replay base")
				f.head = f.repo.CommitFile("text", "new\n", "replay")
				ctx, p := f.prepare(t)
				e := fixtureEvidence(f, p, method)
				if method == "automatic" {
					e.Candidates[0].Method, e.Candidates[0].MethodEvidence = "", ""
					e.Capabilities.SingleParentCorrespondence = true
				}
				e.Capabilities.Rebase = true
				r, err := landedwork.Analyze(ctx, p, e, fixtureLimits())
				require.NoError(err)
				assert.Equal(tc.accept, r.Coverage.Complete)
				if tc.accept {
					assert.Len(r.Landings, 1)
					assert.Equal(f.head, r.Coverage.CertifiedHead)
				} else {
					assert.Empty(r.Landings)
					assert.Equal(f.base, r.Coverage.CertifiedHead)
					require.Len(r.Coverage.Gaps, 1)
					assert.Equal("source_correspondence_unproven", r.Coverage.Gaps[0].Reason)
				}
			})
		}
	}
}

func TestRebaseRepeatedOccurrence(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"rebase", "squash", "automatic"} {
		for _, insertion := range []bool{false, true} {
			for _, prefix := range []string{"", "prefix\n"} {
				f := buildFixture(t, false)
				f.repo.Checkout("-b", "occurrence-source", f.base)
				base := f.repo.CommitFile("text", "old\nkeep\nold\nkeep\n", "repeated text")
				source, replay := "new\nkeep\nold\nkeep\n", "old\nkeep\nnew\nkeep\n"
				if insertion {
					source, replay = "old\nnew\nkeep\nold\nkeep\n", "old\nkeep\nold\nnew\nkeep\n"
				}
				f.source = []string{f.repo.CommitFile("text", source, "source")}
				f.repo.Checkout("-b", "occurrence-replay", base)
				f.base = f.repo.CommitFile("other", "unrelated\n", "advance")
				if prefix != "" {
					f.base = f.repo.CommitFile("text", prefix+"old\nkeep\nold\nkeep\n", "shift base")
				}
				f.head = f.repo.CommitFile("text", prefix+replay, "replay")
				ctx, p := f.prepare(t)
				e := fixtureEvidence(f, p, method)
				if method == "automatic" {
					e.Candidates[0].Method, e.Candidates[0].MethodEvidence = "", ""
					e.Capabilities.SingleParentCorrespondence = true
				}
				e.Capabilities.Rebase = true
				r, err := landedwork.Analyze(ctx, p, e, fixtureLimits())
				require := require.New(t)
				assert := assert.New(t)
				require.NoError(err)
				assert.Empty(r.Landings)
				assert.False(r.Coverage.Complete)
				assert.Equal(f.base, r.Coverage.CertifiedHead)
				require.Len(r.Coverage.Gaps, 1)
				reason := "source_correspondence_unproven"
				if prefix != "" {
					reason = "removed_text_not_unique"
					if insertion {
						reason = "insertion_context_not_unique"
					}
				}
				assert.Equal(reason, r.Coverage.Gaps[0].Reason)
			}
		}
	}
}

func TestRebaseDuplicateEdits(t *testing.T) {
	t.Parallel()
	for _, automatic := range []bool{false, true} {
		f := buildFixture(t, false)
		f.repo.Checkout("-b", "repeat-source", f.base)
		f.source = []string{f.repo.CommitFile("work.txt", "new\nkeep\n", "first")}
		f.source = append(f.source, f.repo.CommitFile("work.txt", "old\nkeep\n", "undo"))
		f.source = append(f.source, f.repo.CommitFile("work.txt", "new\nkeep\n", "repeat"))
		f.repo.Checkout("-b", "repeat-replay", f.base)
		f.base = f.repo.CommitFile("unrelated", "context\n", "advance")
		f.repo.CommitFile("work.txt", "new\nkeep\n", "replay first")
		f.repo.CommitFile("work.txt", "old\nkeep\n", "replay undo")
		f.head = f.repo.CommitFile("work.txt", "new\nkeep\n", "replay repeat")
		ctx, p := f.prepare(t)
		e := fixtureEvidence(f, p, "rebase")
		e.Capabilities.Rebase = true
		if automatic {
			e.Candidates[0].Method, e.Candidates[0].MethodEvidence = "", ""
			e.Capabilities.SingleParentCorrespondence = true
		}
		r, err := landedwork.Analyze(ctx, p, e, fixtureLimits())
		require.NoError(t, err)
		assert.Empty(t, r.Landings)
		assert.False(t, r.Coverage.Complete)
		require.Len(t, r.Coverage.Gaps, 1)
		assert.Equal(t, "repeated_source_edits", r.Coverage.Gaps[0].Reason)
	}
}

func TestRebase(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"offset", "changed bytes", "whitespace", "newline", "empty", "binary"} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			f := buildFixture(t, false)
			f.repo.Checkout("-b", "replay", f.base)
			f.base = f.repo.CommitFile("other.txt", "unrelated\n", "advance")
			prefix := ""
			if variant == "offset" {
				prefix = "context\n"
				f.base = f.repo.CommitFile("work.txt", prefix+"old\nkeep\n", "shift")
			}
			if variant == "empty" {
				f.repo.Checkout("topic")
				f.repo.Run("commit", "--allow-empty", "-m", "empty source")
				f.source = append(slices.Clone(f.source), f.repo.Head())
				f.repo.Checkout("replay")
			}
			first := f.repo.CommitFile("work.txt", prefix+"new\nkeep\n", "rewritten first")
			content := prefix + "new\nkeep\none\ntwo\n"
			switch variant {
			case "changed bytes":
				content = prefix + "new\nkeep\none\nother\n"
			case "whitespace":
				content = prefix + "new\nkeep\none\ntwo \n"
			case "newline":
				content = prefix + "new\nkeep\none\ntwo"
			case "binary":
				content += "\x00"
			}
			last := f.repo.CommitFile("work.txt", content, "rewritten last")
			introduced := []string{first, last}
			if variant == "empty" {
				f.repo.Run("commit", "--allow-empty", "-m", "empty replay")
				introduced = append(introduced, f.repo.Head())
			}
			f.head = f.repo.Head()
			ctx, p := f.prepare(t)
			e := fixtureEvidence(f, p, "rebase")
			e.Capabilities.Rebase = true
			r, err := landedwork.Analyze(ctx, p, e, fixtureLimits())
			require := require.New(t)
			assert := assert.New(t)
			require.NoError(err)
			if variant != "offset" {
				assert.Empty(r.Landings)
				assert.False(r.Coverage.Complete)
				assert.Equal(f.base, r.Coverage.CertifiedHead)
				assert.NotEmpty(r.Coverage.Gaps)
				return
			}
			require.Len(r.Landings, 1)
			assert.Equal(introduced, r.Landings[0].Introduced)
			assert.Equal(f.source, r.Landings[0].Source)
			assert.Equal("3\t1\twork.txt", f.repo.Run("diff", "--numstat", r.Landings[0].Before, r.Landings[0].Terminal))
			assert.True(r.Coverage.Complete)
			assert.Equal(f.head, r.Coverage.CertifiedHead)
		})
	}
}

func TestFastForward(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"complete", "disabled", "reordered", "partial", "missing method", "missing terminal", "crosses base", "merge member"} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			f := buildFixture(t, false)
			f.head = f.source[1]
			if variant == "crosses base" {
				f.base = f.source[0]
			}
			if variant == "merge member" {
				f.head = f.repo.Head()
				f.source = append(slices.Clone(f.source), f.head)
			}
			ctx, p := f.prepare(t)
			e := fixtureEvidence(f, p, "fast_forward")
			e.Capabilities.FastForward = true
			switch variant {
			case "disabled":
				e.Capabilities.FastForward = false
			case "reordered":
				e.Candidates[0].Source = []string{f.source[1], f.source[0]}
			case "partial":
				e.Candidates[0].SourceComplete = false
			case "missing method":
				e.Candidates[0].MethodEvidence = ""
			case "missing terminal":
				e.Candidates[0].TerminalEvidence = ""
			}
			r, err := landedwork.Analyze(ctx, p, e, fixtureLimits())
			require := require.New(t)
			assert := assert.New(t)
			require.NoError(err)
			if variant != "complete" {
				assert.Empty(r.Landings)
				assert.False(r.Coverage.Complete)
				assert.Equal(f.base, r.Coverage.CertifiedHead)
				assert.NotEmpty(r.Coverage.Gaps)
				return
			}
			assert.Equal([]landedwork.Landing{{
				CandidateID: "7", Proofs: []string{"fast_forward"}, Before: f.base,
				Terminal: f.head, Source: f.source, Spine: f.source, Introduced: f.source,
			}}, r.Landings)
			assert.True(r.Coverage.Complete)
			assert.Equal(f.head, r.Coverage.CertifiedHead)
			assert.Empty(r.Unattributed)
			assert.Equal("3\t1\twork.txt", f.repo.Run("diff", "--numstat", r.Landings[0].Before, r.Landings[0].Terminal))
		})
	}
}
