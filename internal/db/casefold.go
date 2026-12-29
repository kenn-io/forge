package db

import (
	"database/sql/driver"
	"fmt"
	"strings"

	"go.kenn.io/kit/search/textmatch"
	"golang.org/x/text/cases"
	"modernc.org/sqlite"
)

// casefoldSQLFunction folds a string's case with full Unicode case folding, so names that
// differ only in case compare equal: forge_casefold('Équipe') = forge_casefold('ÉQUIPE') and
// forge_casefold('Straße') = forge_casefold('STRASSE'). SQLite's lower() folds only ASCII.
const casefoldSQLFunction = "forge_casefold"

// searchFoldSQLFunction is textmatch.Fold for text in the database.
const searchFoldSQLFunction = "forge_search_fold"

func init() {
	registerFold(casefoldSQLFunction, func(text string) string { return cases.Fold().String(text) })
	registerFold(searchFoldSQLFunction, textmatch.Fold)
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

// textContains returns a condition that holds when any text expression contains one search term.
// Bind the term's value once per expression.
type textContains func(exprs ...string) string

// searchTermSQL returns how to look for term by the textmatch rule, and the value to bind. Its
// characters, including % and _, match only themselves. LIKE ignores the case of ASCII letters,
// which is all folding does to ASCII text, so only other text calls Go. ASCII text has as many
// bytes as characters, which SQLite can check itself.
func searchTermSQL(term string) (textContains, string) {
	match := "CASE WHEN octet_length(%[1]s) = length(%[1]s) THEN %[1]s ELSE " +
		searchFoldSQLFunction + `(%[1]s) END LIKE ? ESCAPE '\'`
	return func(exprs ...string) string {
		conds := make([]string, len(exprs))
		for i, expr := range exprs {
			conds[i] = fmt.Sprintf(match, expr)
		}
		return strings.Join(conds, " OR ")
	}, "%" + likeEscaper.Replace(textmatch.Fold(term)) + "%"
}
