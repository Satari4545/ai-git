package agit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// Consumed-context bookkeeping.
//
// The active context in .agit/state/current.json describes one unit of agent
// work. Once it is attached to a commit it must not be attached again: a
// second commit inside the freshness window would otherwise silently carry
// the previous commit's intent, which is wrong data for an audit trail.
//
// Consumption is recorded in a sidecar (.agit/state/consumed.json) keyed on
// a digest of current.json's bytes, rather than as fields inside
// current.json:
//   - current.json stays exactly what the agent recorded, and AgentContext
//     (which is also the note's agentContext schema) gains no local
//     bookkeeping fields;
//   - any rewrite of current.json (record_context, a provider refresh) is
//     automatically a new, unconsumed context, with no change to the writers;
//   - a record_context racing with a commit cannot be marked consumed by
//     mistake: the marker names the digest of the bytes actually attached.

const consumedContextSchemaVersion = "agit.consumed-context.v0"

const (
	attachedByAgitCommit = "agit-commit"
	attachedByHook       = "post-commit-hook"
)

type consumedContextMarker struct {
	SchemaVersion    string `json:"schemaVersion"`
	ContextDigest    string `json:"contextDigest"`
	ContextCreatedAt string `json:"contextCreatedAt,omitempty"`
	ConsumedBy       string `json:"consumedBy"`
	ContextID        string `json:"contextID,omitempty"`
	ConsumedAt       string `json:"consumedAt"`
	Via              string `json:"via"`
}

func consumedMarkerPath() string {
	return filepath.Join(".agit", "state", "consumed.json")
}

func agentContextDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// contextConsumption returns the marker when the active context with the
// given digest has already been attached to a commit. A missing or
// unreadable marker means "not consumed".
func contextConsumption(digest string) (*consumedContextMarker, bool) {
	if digest == "" {
		return nil, false
	}
	raw, err := os.ReadFile(consumedMarkerPath())
	if err != nil {
		return nil, false
	}
	var marker consumedContextMarker
	if err := json.Unmarshal(raw, &marker); err != nil {
		return nil, false
	}
	if marker.ContextDigest != digest {
		return nil, false
	}
	return &marker, true
}

// markContextConsumed records that the active context with the given digest
// was attached to commit. The write is atomic (temp file + rename) so a
// crash cannot leave a half-written marker.
func markContextConsumed(digest string, ctx *AgentContext, commit, contextID, via string) error {
	marker := consumedContextMarker{
		SchemaVersion: consumedContextSchemaVersion,
		ContextDigest: digest,
		ConsumedBy:    commit,
		ContextID:     contextID,
		ConsumedAt:    time.Now().UTC().Format(time.RFC3339),
		Via:           via,
	}
	if ctx != nil {
		marker.ContextCreatedAt = ctx.CreatedAt
	}

	raw, err := json.MarshalIndent(marker, "", "  ")
	if err != nil {
		return err
	}

	dir := filepath.Dir(consumedMarkerPath())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "consumed-*.json.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), consumedMarkerPath())
}
