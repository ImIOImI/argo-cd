package multihub

// Definition agreement (C9 in docs/proposals/multi-hub-active-active.md).
// A hub's present vote carries its definition of the app: a fingerprint and
// a hash per field. A sync proceeds only when a quorum of the counted hubs
// (active members not paused) has the same definition as this hub; a hub
// outvoted by a quorum pauses its copy, and with no quorum for any
// definition every hub pauses.

import (
	"context"
)

// DefinitionGroup is the counted hubs that share one definition.
type DefinitionGroup struct {
	Fingerprint string
	Hubs        []string          // sorted
	Fields      map[string]string // field name -> hash (from the first hub's vote)
}

// Definitions is the outcome of the counted hubs' present votes.
type Definitions struct {
	Counted []string          // active members not paused, sorted
	Quorum  int               // of len(Counted)
	Groups  []DefinitionGroup // largest first, then by fingerprint
}

// CastPresent records this hub's present vote with its definition (fields:
// field name -> hash); it writes only when the definition changes.
func (c *Coordinator) CastPresent(ctx context.Context, server string, key Key, fingerprint string, fields map[string]string) error {
	return nil
}

// TallyDefinitions groups the present votes of r's active members, leaving
// out the paused hubs (whose votes don't count toward agreement).
func TallyDefinitions(votes map[string]Vote, r Resolved, paused []string) Definitions {
	return Definitions{}
}

// Group returns the group with this fingerprint, if any.
func (d Definitions) Group(fingerprint string) *DefinitionGroup { return nil }

// Agreed: a quorum of the counted hubs has this definition.
func (d Definitions) Agreed(fingerprint string) bool { return false }

// Winner is the definition a quorum agrees on, if one does.
func (d Definitions) Winner() *DefinitionGroup { return nil }

// DifferingFields names the fields whose hashes differ between two
// definitions (including fields only one has), sorted.
func DifferingFields(a, b map[string]string) []string { return nil }
