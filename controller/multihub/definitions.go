package multihub

// Definition agreement (C9 in docs/proposals/multi-hub-active-active.md).
// A hub's present vote carries its definition of the app: a fingerprint and
// a hash per field. A sync proceeds only when a quorum of the counted hubs
// (active members not paused) has the same definition as this hub; a hub
// outvoted by a quorum pauses its copy, and with no quorum for any
// definition every hub pauses.

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sort"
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
	if c == nil {
		return nil
	}
	return c.updateLeaseAnnotations(ctx, server, key, true, func(a map[string]string) bool {
		k := AnnotationVotePrefix + c.cfg.HubID
		var cur Vote
		if raw, ok := a[k]; ok && json.Unmarshal([]byte(raw), &cur) == nil && cur.Present && cur.Fingerprint == fingerprint && maps.Equal(cur.Fields, fields) {
			return false // unchanged
		}
		raw, _ := json.Marshal(Vote{Present: true, Fingerprint: fingerprint, Fields: fields, At: c.now().UTC()})
		a[k] = string(raw)
		return true
	})
}

// TallyDefinitions groups the present votes of r's active members, leaving
// out the paused hubs (whose votes don't count toward agreement).
func TallyDefinitions(votes map[string]Vote, r Resolved, paused []string) Definitions {
	var d Definitions
	byFP := map[string]*DefinitionGroup{}
	for _, id := range r.Active {
		if slices.Contains(paused, id) {
			continue
		}
		d.Counted = append(d.Counted, id)
		v, ok := votes[id]
		if !ok || !v.Present {
			continue
		}
		g := byFP[v.Fingerprint]
		if g == nil {
			g = &DefinitionGroup{Fingerprint: v.Fingerprint, Fields: v.Fields}
			byFP[v.Fingerprint] = g
		}
		g.Hubs = append(g.Hubs, id)
	}
	sort.Strings(d.Counted)
	d.Quorum = QuorumFor(len(d.Counted))
	for _, g := range byFP {
		sort.Strings(g.Hubs)
		d.Groups = append(d.Groups, *g)
	}
	sort.Slice(d.Groups, func(i, j int) bool {
		if len(d.Groups[i].Hubs) != len(d.Groups[j].Hubs) {
			return len(d.Groups[i].Hubs) > len(d.Groups[j].Hubs)
		}
		return d.Groups[i].Fingerprint < d.Groups[j].Fingerprint
	})
	return d
}

// Group returns the group with this fingerprint, if any.
func (d Definitions) Group(fingerprint string) *DefinitionGroup {
	for i := range d.Groups {
		if d.Groups[i].Fingerprint == fingerprint {
			return &d.Groups[i]
		}
	}
	return nil
}

// Agreed: a quorum of the counted hubs has this definition.
func (d Definitions) Agreed(fingerprint string) bool {
	g := d.Group(fingerprint)
	return g != nil && d.Quorum > 0 && len(g.Hubs) >= d.Quorum
}

// Winner is the definition a quorum agrees on, if one does.
func (d Definitions) Winner() *DefinitionGroup {
	if len(d.Groups) > 0 && d.Agreed(d.Groups[0].Fingerprint) {
		return &d.Groups[0]
	}
	return nil
}

// DifferingFields names the fields whose hashes differ between two
// definitions (including fields only one has), sorted.
func DifferingFields(a, b map[string]string) []string {
	var out []string
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			out = append(out, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
