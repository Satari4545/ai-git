# The README demo: record context, commit, then ask `agit why`.
#
# Rendered with VHS (https://github.com/charmbracelet/vhs) v2 by
# .github/workflows/demo.yml, which uploads docs/demo/demo.gif as an
# artifact. Run it from the repo root with agit and git on PATH:
#
#   vhs docs/demo/demo.tape

Output docs/demo/demo.gif

Require git
Require agit

Set Shell bash
Set FontSize 18
Set Columns 100
Set Rows 32
Set Padding 24
Set Framerate 24
Set TypingSpeed 35ms
Set CursorBlink false

# Build the throwaway repo off camera (see setup.sh).
Hide
Type 'cd "$(bash docs/demo/setup.sh)" && export GIT_PAGER=cat && clear'
Enter
Wait
Type `PS2='    '`
Enter
Type "clear"
Enter
Wait
Show

Type "git status --short"
Sleep 300ms
Enter
Wait
Sleep 1.5s

Type@15ms "# your agent calls record_context over MCP; here we call it by hand"
Sleep 300ms
Enter
Type@15ms 'agit mcp record-context --provider claude-code \'
Enter
Type@15ms '--intent "Stop the login redirect loop on expired refresh tokens" \'
Enter
Type@15ms '--files auth/session.go \'
Enter
Type@15ms '--decisions "Clear the cookie before redirecting,Refresh once per request" \'
Enter
Type@15ms '--risks "Expired sessions now log out instead of refreshing silently" \'
Enter
Type@15ms '--next-steps "Add a regression test for expired refresh tokens"'
Sleep 300ms
Enter
Wait
Sleep 2s

Type 'agit commit -am "auth: stop redirect loop on expired refresh token"'
Sleep 300ms
Enter
Wait
Sleep 3s

Type "git log -1"
Sleep 300ms
Enter
Wait
Sleep 3s

# Start the retrieval half on a clean screen.
Hide
Type "clear"
Enter
Wait
Show

Type@15ms "# later: a teammate, or the next agent, asks why the file looks like this"
Sleep 300ms
Enter
Type "agit why auth/session.go"
Sleep 300ms
Enter
Wait
Sleep 8s
