package docs

import (
	"errors"
	"fmt"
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
	forgeRules, err := readIgnoreFile(root, ".", forgeIgnoreFilename)
	if err != nil {
		return nil, err
	}
	gitRules, err := readIgnoreFile(root, ".", gitIgnoreFilename)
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
	if scopes == nil {
		return nil
	}
	last := len(scopes) - 1
	if scopes[:last].hide(parts, true) {
		scopes = nil
	} else {
		child, _ := scopes[last].Descend(parts, func() ([]gitignore.Pattern, error) {
			// Skip unreadable nested files so other notes stay visible.
			own, _ := readIgnoreFile(fi.root, dir, gitIgnoreFilename)
			return own, nil
		})
		if child.Excluded() {
			scopes = nil
		} else if child != scopes[last] {
			scopes = slices.Clone(scopes)
			scopes[last] = child
		}
	}
	fi.dirs[dir] = scopes
	return scopes
}

// readIgnoreFile parses the ignore file name in the directory dir of the folder.
// A missing file has no rules. Like a note, it must resolve to a place inside the
// folder, so a link in dir or in place of the file never gets an outside file
// read. os.Root would also refuse cloud placeholders on Windows.
func readIgnoreFile(root, dir, name string) ([]gitignore.Pattern, error) {
	rel := path.Join(dir, name)
	full := filepath.Join(root, filepath.FromSlash(rel))
	if name == gitIgnoreFilename {
		info, err := os.Lstat(full)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, nil
		}
	}
	resolved, err := filepath.EvalSymlinks(full)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !pathWithin(root, resolved) {
		return nil, fmt.Errorf("ignore file %s links outside the folder", rel)
	}
	body, err := os.ReadFile(resolved)
	if err != nil {
		return nil, err
	}
	return parseIgnoreLines(strings.Split(strings.TrimPrefix(string(body), "\ufeff"), "\n"), strings.Count(rel, "/")), nil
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
// Unlike Git, go-git drops an unescaped trailing space from a nonfinal
// segment ("a /b").
type entryPattern struct {
	depth    int                 // directories between the folder and the ignore file
	segments []gitignore.Pattern // nil stands for "**"
	dirOnly  bool
	result   gitignore.MatchResult
}

// go-git splits at every slash. Inside a character class, substitute NUL:
// like a slash, it can never occur in a filename. Keep escaped separators
// outside classes as ordinary separators without a trailing backslash.
func normalizeSlashes(body string) string {
	if !strings.ContainsAny(body, "[\\") {
		return body
	}
	var out strings.Builder
	inClass := false
	for i := 0; i < len(body); i++ {
		switch body[i] {
		case '\\':
			if i+1 < len(body) {
				i++
				if body[i] != '/' {
					out.WriteByte('\\')
				}
			}
		case '[':
			inClass = true
		case ']':
			inClass = false
		}
		if inClass && body[i] == '/' {
			out.WriteByte(0)
		} else {
			out.WriteByte(body[i])
		}
	}
	return out.String()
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
	for segment := range strings.SplitSeq(strings.TrimPrefix(normalizeSlashes(body), "/"), "/") {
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
	// Only the latest ** needs another try: it can absorb any extra parts
	// that an earlier ** could have consumed.
	i, j := 0, 0
	star, retry := -1, 0
	for j < len(entry) {
		switch {
		case i < len(segments) && segments[i] == nil:
			if i == len(segments)-1 {
				return true // A trailing ** needs at least one remaining part.
			}
			star, retry = i, j
			i++
		case i < len(segments) && segments[i].Match(entry[j:j+1], true) != gitignore.NoMatch:
			i++
			j++
		case star >= 0:
			retry++
			i, j = star+1, retry
		default:
			return false
		}
	}
	return i == len(segments)
}
