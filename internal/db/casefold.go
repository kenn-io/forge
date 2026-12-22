package db

import (
	"database/sql/driver"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"modernc.org/sqlite"
)

// casefoldSQLFunction folds a string's case with full Unicode case folding, so names that
// differ only in case compare equal: forge_casefold('Équipe') = forge_casefold('ÉQUIPE') and
// forge_casefold('Straße') = forge_casefold('STRASSE'). SQLite's lower() folds only ASCII.
const casefoldSQLFunction = "forge_casefold"

func init() {
	sqlite.MustRegisterDeterministicScalarFunction(casefoldSQLFunction, 1,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			switch value := args[0].(type) {
			case string:
				return casefold(value), nil
			case []byte:
				return casefold(string(value)), nil
			default:
				return value, nil
			}
		})
}

// casefold is casefoldSQLFunction for text already in Go. Searches fold every row, and most text
// is ASCII, where folding is lowercasing and strings.ToLower is several times cheaper.
func casefold(text string) string {
	if strings.IndexFunc(text, func(r rune) bool { return r >= utf8.RuneSelf }) < 0 {
		return strings.ToLower(text)
	}
	return cases.Fold().String(text)
}

// containsFoldedSQL matches rows where any text expression contains the search term, ignoring case.
// Bind the term once per expression. Its characters, including % and _, match only themselves.
func containsFoldedSQL(exprs ...string) string {
	conds := make([]string, len(exprs))
	for i, expr := range exprs {
		conds[i] = "instr(" + casefoldSQLFunction + "(" + expr + "), " + casefoldSQLFunction + "(?)) > 0"
	}
	return strings.Join(conds, " OR ")
}
