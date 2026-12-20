#!/usr/bin/env bash
# Builds the throwaway repo that docs/demo/demo.tape records in, and prints
# its path. The tape runs this while recording is hidden:
#
#   cd "$(bash docs/demo/setup.sh)"
#
# The repo uses a neutral identity and lives in a fresh temp directory. It
# holds one plain commit, one commit whose context was recorded by an
# earlier Codex session, and an uncommitted fix to auth/session.go that the
# recording then commits. Needs git and agit on PATH.
set -euo pipefail

root="$(mktemp -d)"
repo="$root/shop"
mkdir -p "$repo/auth"
cd "$repo"

git init -q -b main
git config user.name "Demo"
git config user.email "demo@example.com"
git config commit.gpgsign false
git config core.autocrlf false
agit init >/dev/null

cat >auth/session.go <<'EOF'
package auth

import "net/http"

// Middleware sends requests without a valid session to /login.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
	})
}
EOF
git add auth/session.go
git commit -q --date="5 days ago" -m "auth: middleware skeleton"

# An earlier agent session: Codex added signed-cookie sessions.
cat >auth/session.go <<'EOF'
package auth

import "net/http"

// Middleware sends requests without a valid session to /login.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, err := readSignedCookie(r)
		if err != nil || s.Expired() {
			s, err = refresh(w, r)
		}
		if err != nil {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		next.ServeHTTP(w, r.WithContext(withSession(r.Context(), s)))
	})
}
EOF
agit mcp record-context --provider codex \
	--intent "Add cookie-based sessions to the auth middleware" \
	--files auth/session.go \
	--decisions "Signed cookie instead of a server-side store" \
	--risks "The 4 KB cookie limit caps what a session can hold" \
	--next-steps "Rotate the signing key without logging everyone out" >/dev/null
agit commit --quiet --date="3 days ago" -am "auth: signed-cookie sessions" >/dev/null

# The change the recording commits: a fix for a redirect loop.
cat >auth/session.go <<'EOF'
package auth

import "net/http"

// Middleware sends requests without a valid session to /login.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, err := readSignedCookie(r)
		if err != nil || s.Expired() {
			// Refresh at most once per request.
			s, err = refresh(w, r)
		}
		if err != nil {
			// Clear the stale cookie first, or /login redirects straight back here.
			clearSessionCookie(w)
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		next.ServeHTTP(w, r.WithContext(withSession(r.Context(), s)))
	})
}
EOF

echo "$repo"
