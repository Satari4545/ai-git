// Package e2e holds agit's end-to-end tests. They build the agit binary
// once and drive it the way users and MCP clients do: as a subprocess, over
// argv and stdio, in throwaway repositories with local bare remotes. Agent
// CLIs are fakes (see internal/testutil) and every user gets a sandboxed
// home directory, so the suite never touches real agent config, real
// repositories or the network.
//
// Run with: go test ./e2e/...
package e2e
