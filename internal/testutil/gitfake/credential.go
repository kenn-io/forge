// Package gitfake provides shell fragments for fake git executables used by
// tests.
package gitfake

// CredentialHelperRunner defines run_credential_helper, which follows Git's
// credential.helper dispatch rules for inline shell snippets and executable
// paths. The operation and any later arguments are appended to the helper.
const CredentialHelperRunner = `run_credential_helper() {
	helper="$1"
	shift
	case "$helper" in
		!*) /bin/sh -c "${helper#?} \"\$@\"" "$helper" "$@" ;;
		*) "$helper" "$@" ;;
	esac
}
`

// CredentialScopeConfig answers kit's lookup of the servers a repository may
// authenticate to. Fake git executables do not keep remotes, and kit now
// refuses credentials when that lookup names no HTTP server.
const CredentialScopeConfig = `scope_query=0
for arg in "$@"; do
	case "$arg" in
	*lfs*) scope_query=1 ;;
	esac
done
if [ "$scope_query" = 1 ]; then
		printf 'remote.origin.url\nhttps://github.com/acme/widgets.git\0'
		printf 'remote.bitbucket.url\nhttps://bitbucket.org/acme/widgets.git\0'
		printf 'remote.bitbucketdc.url\nhttps://bitbucket.example.com/acme/widgets.git\0'
		printf 'remote.gitlab.url\nhttps://gitlab.example.com/acme/widgets.git\0'
		printf 'remote.example.url\nhttps://example.invalid/other/repo.git\0'
	exit 0
fi
`

// AskCredentialHelper asks a scoped credential helper for each test host.
// Kit now answers only when the request names a server in scope, so a helper
// call with no protocol and host returns nothing.
const AskCredentialHelper = `ask_credential_helper() {
	helper="$1"
	shift
	for host in github.com bitbucket.org bitbucket.example.com gitlab.example.com example.invalid; do
		reply="$(printf 'protocol=https\nhost=%s\n\n' "$host" | run_credential_helper "$helper" "$@")"
		password="$(printf '%s\n' "$reply" | sed -n 's/^password=//p')"
		if [ -n "$password" ]; then
			printf '%s\n' "$reply"
			return 0
		fi
	done
}
`
