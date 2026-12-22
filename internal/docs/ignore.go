package docs

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/go-git/go-git/v6/plumbing/format/gitignore"
)

// baselineIgnore is the hardcoded floor - these patterns apply even
// when the folder has no .gitignore or .kenn-forgeignore. Kenn Forge is a
// human-notes browser, so VCS metadata, dependency caches, and OS
// clutter are never things the user wants to scroll past, and we
// don't want the user to have to opt every folder into hiding them.
var baselineIgnore = []string{
	".git/",
	".hg/",
	".svn/",
	"node_modules/",
	".DS_Store",
}

const (
	gitIgnoreFilename   = ".gitignore"
	forgeIgnoreFilename = ".kenn-forgeignore"
)

// folderIgnore answers "is this path hidden from the docs view?" for one
// registered folder. Listing, search, and opening a note all ask Match.
//
// The baseline, .kenn-forgeignore, and the .gitignore files are separate rule
// sets, and a match in any of them hides the path, so a .gitignore exception
// cannot undo the first two. .gitignore files follow Git: a nested file can undo
// a parent's rule, but nothing below a hidden directory comes back. Ignore files
// above the folder and Git's global excludes are not used.
type folderIgnore struct {
	root string
	// dirs caches the rules in effect inside each directory asked about.
	dirs map[string]ignoreScopes
}

// ignoreScopes holds one scope per rule set, .gitignore last. It is nil inside
// a hidden directory.
type ignoreScopes []*gitignore.Scope

func (s ignoreScopes) hide(entry []string, isDir bool) bool {
	return s == nil || slices.ContainsFunc(s, func(scope *gitignore.Scope) bool {
		return scope.Match(entry, isDir)
	})
}

// loadFolderIgnore reads the rules at the folder root. Nested .gitignore files
// are read when Match first needs their directory. A root file that exists but
// cannot be read is an error, so the folder stays closed.
func loadFolderIgnore(root string) (*folderIgnore, error) {
	forgeRules, err := readIgnoreFile(filepath.Join(root, forgeIgnoreFilename), 0)
	if err != nil {
		return nil, err
	}
	gitRules, err := readIgnoreFile(filepath.Join(root, gitIgnoreFilename), 0)
	if err != nil {
		return nil, err
	}
	return &folderIgnore{root: root, dirs: map[string]ignoreScopes{".": {
		gitignore.NewScope(parseIgnoreLines(baselineIgnore, 0)),
		gitignore.NewScope(forgeRules),
		gitignore.NewScope(gitRules),
	}}}, nil
}

// Match reports whether relPath (forward-slashed, root-relative) should be
// hidden. isDir flags whether the entry itself is a directory.
func (fi *folderIgnore) Match(relPath string, isDir bool) bool {
	relPath = path.Clean(relPath)
	if relPath == "." {
		return false
	}
	return fi.inside(path.Dir(relPath)).hide(strings.Split(relPath, "/"), isDir)
}

// inside returns the rules for the entries of the directory dir.
func (fi *folderIgnore) inside(dir string) ignoreScopes {
	if scopes, ok := fi.dirs[dir]; ok {
		return scopes
	}
	scopes := fi.inside(path.Dir(dir))
	parts := strings.Split(dir, "/")
	if scopes.hide(parts, true) {
		scopes = nil
	} else {
		// One unreadable nested file must not hide every note, so skip it.
		own, _ := readIgnoreFile(filepath.Join(fi.root, filepath.FromSlash(dir), gitIgnoreFilename), len(parts))
		if len(own) > 0 {
			last := len(scopes) - 1
			scopes = slices.Clone(scopes)
			scopes[last] = gitignore.NewScope(slices.Concat(scopes[last].Patterns(), own))
		}
	}
	fi.dirs[dir] = scopes
	return scopes
}

// readIgnoreFile parses an ignore file that lies depth directories below the
// folder root. A missing file has no rules.
func readIgnoreFile(name string, depth int) ([]gitignore.Pattern, error) {
	body, err := os.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseIgnoreLines(strings.Split(string(body), "\n"), depth), nil
}

func parseIgnoreLines(lines []string, depth int) []gitignore.Pattern {
	var rules []gitignore.Pattern
	for _, line := range lines {
		line = strings.TrimRight(line, "\r")
		if !strings.HasSuffix(line, `\ `) {
			line = strings.TrimRight(line, " ")
		}
		if line != "" && !strings.HasPrefix(line, "#") {
			rules = append(rules, newEntryPattern(line, depth))
		}
	}
	return rules
}

// entryPattern corrects go-git's pattern, which also matches everything below a
// directory it matches. That makes "*" with "!guide/" show the files in guide,
// which Git hides. This one matches only the entry a rule names, and
// folderIgnore stops at a hidden directory. go-git still matches each segment.
//
// Known differences from Git, all in how a rule splits into segments: a slash
// inside brackets ("a[b/]c"), an escaped slash ("a\/b"), and an unescaped space
// at the end of a segment before the last ("a /b").
type entryPattern struct {
	depth    int                 // directories between the folder and the ignore file
	segments []gitignore.Pattern // nil stands for "**"
	dirOnly  bool
	result   gitignore.MatchResult
}

func newEntryPattern(line string, depth int) entryPattern {
	p := entryPattern{depth: depth, result: gitignore.Exclude}
	body, negated := strings.CutPrefix(line, "!")
	if negated {
		p.result = gitignore.Include
	}
	body, p.dirOnly = strings.CutSuffix(body, "/")
	if !strings.Contains(body, "/") {
		body = "**/" + body
	}
	for segment := range strings.SplitSeq(strings.TrimPrefix(body, "/"), "/") {
		var match gitignore.Pattern
		if segment != "**" {
			match = gitignore.ParsePattern("/"+segment, nil)
		}
		p.segments = append(p.segments, match)
	}
	return p
}

func (p entryPattern) Match(entry []string, isDir bool) gitignore.MatchResult {
	if p.dirOnly && !isDir || !matchSegments(p.segments, entry[p.depth:]) {
		return gitignore.NoMatch
	}
	return p.result
}

func matchSegments(segments []gitignore.Pattern, entry []string) bool {
	if len(segments) == 0 || len(entry) == 0 {
		return len(segments) == len(entry)
	}
	rest := segments[1:]
	if segments[0] == nil {
		return len(rest) == 0 || matchSegments(rest, entry) || matchSegments(segments, entry[1:])
	}
	return segments[0].Match(entry[:1], true) != gitignore.NoMatch && matchSegments(rest, entry[1:])
}
