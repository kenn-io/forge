package db

import (
	"slices"
	"strings"
)

// SearchTeam identifies a GitHub team (@org/team) or bare handle (@org / @user)
// mention in a list search. When Slug is empty, Org is resolved against cached
// GitHub organization members when present and falls back to matching the
// author login directly otherwise.
type SearchTeam struct {
	Org  string
	Slug string
}

// SearchQuery is free-text list search split into terms and GitHub team
// mentions. Every Include term and IncludeTeam must match, and no Exclude term
// or ExcludeTeam may match. A term is negated by a leading "!" ("!bot",
// `!"needs review"`, "!@org/team") or by a preceding standalone uppercase "NOT"
// or "!" token. Quoting keeps whitespace, the literal words "NOT" or "!", and
// literal "@org/team" text.
type SearchQuery struct {
	Include      []string
	Exclude      []string
	IncludeTeams []SearchTeam
	ExcludeTeams []SearchTeam
}

// ParseSearchQuery splits search into included and excluded terms and GitHub
// team mentions. A trailing negation operator with no term after it is ignored
// so partially typed queries such as "fix NOT" still behave like "fix".
func ParseSearchQuery(search string) SearchQuery {
	var q SearchQuery
	negateNext := false
	for _, tok := range searchTokens(search) {
		if !tok.quoted && (tok.text == "NOT" && !tok.bang || tok.text == "" && tok.bang) {
			negateNext = true
			continue
		}
		if tok.text == "" {
			continue
		}
		negated := tok.bang || negateNext
		if !tok.quoted {
			if team, ok := parseSearchTeam(tok.text); ok {
				if negated {
					q.ExcludeTeams = append(q.ExcludeTeams, team)
				} else {
					q.IncludeTeams = append(q.IncludeTeams, team)
				}
				negateNext = false
				continue
			}
		}
		if negated {
			q.Exclude = append(q.Exclude, tok.text)
		} else {
			q.Include = append(q.Include, tok.text)
		}
		negateNext = false
	}
	return q
}

func parseSearchTeam(text string) (SearchTeam, bool) {
	rest, ok := strings.CutPrefix(text, "@")
	if !ok {
		return SearchTeam{}, false
	}
	org, slug, hasSlash := strings.Cut(rest, "/")
	if !hasSlash {
		if !isSearchAuthorSegment(org) {
			return SearchTeam{}, false
		}
		return SearchTeam{Org: strings.ToLower(org)}, true
	}
	if !isSearchTeamSegment(org) || !isSearchTeamSegment(slug) {
		return SearchTeam{}, false
	}
	return SearchTeam{
		Org:  strings.ToLower(org),
		Slug: strings.ToLower(slug),
	}, true
}

func isSearchAuthorSegment(segment string) bool {
	if isSearchTeamSegment(segment) {
		return true
	}
	lower := strings.ToLower(segment)
	if base, ok := strings.CutSuffix(lower, "[bot]"); ok {
		return isSearchTeamSegment(base)
	}
	return false
}

func isSearchTeamSegment(segment string) bool {
	if segment == "" {
		return false
	}
	for i := range len(segment) {
		b := segment[i]
		isAlphaNum := ('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z') || ('0' <= b && b <= '9')
		if !isAlphaNum && b != '-' && b != '_' {
			return false
		}
	}
	return true
}

type searchToken struct {
	text   string
	quoted bool
	bang   bool
}

// searchTokens splits on unquoted whitespace. A quote opens a phrase only at
// the start of a token (after an optional "!"), so apostrophes inside words
// stay literal.
func searchTokens(search string) []searchToken {
	var tokens []searchToken
	var b strings.Builder
	var tok searchToken
	var quote rune

	flush := func() {
		tok.text = b.String()
		if tok.text != "" || tok.quoted || tok.bang {
			tokens = append(tokens, tok)
		}
		b.Reset()
		tok = searchToken{}
	}

	for _, r := range search {
		atStart := b.Len() == 0 && !tok.quoted
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
				continue
			}
			b.WriteRune(r)
		case r == '!' && atStart && !tok.bang:
			tok.bang = true
		case (r == '"' || r == '\'') && atStart:
			quote = r
			tok.quoted = true
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			flush()
		default:
			b.WriteRune(r)
		}
	}
	flush()
	return tokens
}

// Empty reports whether the query has no terms or team mentions at all.
func (q SearchQuery) Empty() bool {
	return len(q.Include) == 0 && len(q.Exclude) == 0 && len(q.IncludeTeams) == 0 && len(q.ExcludeTeams) == 0
}

// Teams returns the unique GitHub teams referenced by the query, in order.
func (q SearchQuery) Teams() []SearchTeam {
	all := slices.Concat(q.IncludeTeams, q.ExcludeTeams)
	seen := make(map[SearchTeam]struct{}, len(all))
	out := make([]SearchTeam, 0, len(all))
	for _, team := range all {
		if _, dup := seen[team]; dup {
			continue
		}
		seen[team] = struct{}{}
		out = append(out, team)
	}
	return out
}

// teamAuthorCondition returns an ANDed SQL condition restricting items by
// cached GitHub team or organization membership (with author-login fallback for
// bare @handle mentions that are not cached GitHub organizations).
func (q SearchQuery) teamAuthorCondition(platformExpr, hostExpr, authorExpr string) (string, []any) {
	if len(q.IncludeTeams) == 0 && len(q.ExcludeTeams) == 0 {
		return "", nil
	}
	teamCheck := "(" + platformExpr + " = 'github' AND EXISTS (" +
		"SELECT 1 FROM forge_github_team_members tm " +
		"WHERE tm.platform_host = " + hostExpr + " " +
		"AND tm.org = ? " +
		"AND tm.slug = ? " +
		"AND tm.login_key = LOWER(" + authorExpr + ")))"
	orgOrUserCheck := "((" + platformExpr + " = 'github' AND EXISTS (" +
		"SELECT 1 FROM forge_github_org_members om " +
		"WHERE om.platform_host = " + hostExpr + " " +
		"AND om.org = ? " +
		"AND om.login_key = LOWER(" + authorExpr + "))) " +
		"OR (NOT EXISTS (SELECT 1 FROM forge_github_org_members om_any WHERE om_any.org = ?) " +
		"AND LOWER(" + authorExpr + ") = ?))"

	conds := make([]string, 0, len(q.IncludeTeams)+len(q.ExcludeTeams))
	args := make([]any, 0, (len(q.IncludeTeams)+len(q.ExcludeTeams))*3)
	appendMatch := func(team SearchTeam, negated bool) {
		var expr string
		if team.Slug != "" {
			expr = teamCheck
			args = append(args, team.Org, team.Slug)
		} else {
			expr = orgOrUserCheck
			args = append(args, team.Org, team.Org, team.Org)
		}
		if negated {
			expr = "NOT COALESCE(" + expr + ", 0)"
		}
		conds = append(conds, expr)
	}
	for _, team := range q.IncludeTeams {
		appendMatch(team, false)
	}
	for _, team := range q.ExcludeTeams {
		appendMatch(team, true)
	}
	return "(" + strings.Join(conds, " AND ") + ")", args
}

// Matches reports whether the fields satisfy the query, looking for each term
// in any single field by the same rule as searchTermSQL.
func (q SearchQuery) Matches(fields ...string) bool {
	containsTerm := func(term string) bool {
		fold := searchFold
		if isASCII(term) {
			fold = lowerASCII
		}
		term = fold(term)
		return slices.ContainsFunc(fields, func(field string) bool {
			return strings.Contains(fold(field), term)
		})
	}
	for _, term := range q.Include {
		if !containsTerm(term) {
			return false
		}
	}
	return !slices.ContainsFunc(q.Exclude, containsTerm)
}

// lowerASCII lowers the letters whose case LIKE ignores.
func lowerASCII(text string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, text)
}

// likeEscaper keeps a term's own LIKE metacharacters literal under ESCAPE '\'.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// sqlCondition ANDs termCondition once per term, wrapping excluded terms in
// NOT COALESCE(..., 0) so NULL columns never hide rows from a negated search.
// termCondition must pass argsPerTerm expressions in all to contains.
func (q SearchQuery) sqlCondition(termCondition func(contains textContains) string, argsPerTerm int) (string, []any) {
	if q.Empty() {
		return "", nil
	}
	conds := make([]string, 0, len(q.Include)+len(q.Exclude))
	args := make([]any, 0, (len(q.Include)+len(q.Exclude))*argsPerTerm)
	conditionFor := func(term string) string {
		contains, value := searchTermSQL(term)
		for range argsPerTerm {
			args = append(args, value)
		}
		return termCondition(contains)
	}
	for _, term := range q.Include {
		conds = append(conds, "("+conditionFor(term)+")")
	}
	for _, term := range q.Exclude {
		conds = append(conds, "NOT COALESCE(("+conditionFor(term)+"), 0)")
	}
	return "(" + strings.Join(conds, " AND ") + ")", args
}
