package db

import (
	"database/sql/driver"
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"modernc.org/sqlite"
)

// casefoldSQLFunction folds a string's case with full Unicode case folding, so names that
// differ only in case compare equal: forge_casefold('Équipe') = forge_casefold('ÉQUIPE') and
// forge_casefold('Straße') = forge_casefold('STRASSE'). SQLite's lower() folds only ASCII.
const casefoldSQLFunction = "forge_casefold"

// searchFoldSQLFunction is searchFold for text in the database.
const searchFoldSQLFunction = "forge_search_fold"

func init() {
	registerFold(casefoldSQLFunction, func(text string) string { return cases.Fold().String(text) })
	registerFold(searchFoldSQLFunction, searchFold)
}

func registerFold(name string, fold func(string) string) {
	sqlite.MustRegisterDeterministicScalarFunction(name, 1,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			switch value := args[0].(type) {
			case string:
				return fold(value), nil
			case []byte:
				return fold(string(value)), nil
			default:
				return value, nil
			}
		})
}

// searchFold folds text so that a search ignores case. It lowercases first because folding alone
// turns İ into i plus a combining dot, and a search for İstanbul would miss Istanbul.
func searchFold(text string) string {
	lower := strings.ToLower(text)
	if isASCII(lower) {
		return lower
	}
	return cases.Fold().String(lower)
}

func isASCII(text string) bool {
	return strings.IndexFunc(text, func(r rune) bool { return r >= utf8.RuneSelf }) < 0
}

// textContains returns a condition that holds when any text expression contains one search term.
// Bind the term's value once per expression.
type textContains func(exprs ...string) string

// searchTermSQL returns how to look for term, ignoring case, and the value to bind. Its characters,
// including % and _, match only themselves. LIKE ignores the case of ASCII letters only, but it is
// much cheaper than calling Go, so only a term with other characters folds the text.
func searchTermSQL(term string) (textContains, string) {
	if isASCII(term) {
		return func(exprs ...string) string {
			return "(" + strings.Join(exprs, `) LIKE ? ESCAPE '\' OR (`) + `) LIKE ? ESCAPE '\'`
		}, lowerLikePattern(likeEscaper.Replace(term))
	}
	folded := searchFold(term)
	match := "instr(" + searchFoldSQLFunction + "(%[1]s), ?) > 0"
	if !isASCII(folded) {
		// ASCII text cannot contain such a term. It has as many bytes as characters, which SQLite
		// can check without calling Go.
		match = "CASE WHEN octet_length(%[1]s) = length(%[1]s) THEN 0 ELSE " + match + " END"
	}
	return func(exprs ...string) string {
		conds := make([]string, len(exprs))
		for i, expr := range exprs {
			conds[i] = fmt.Sprintf(match, expr)
		}
		return strings.Join(conds, " OR ")
	}, folded
}
