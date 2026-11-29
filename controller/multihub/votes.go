package multihub

// App lifecycle agreement (C8 in docs/proposals/multi-hub-active-active.md).
// Each hub records its view of an app on the app's Lease: present (with the
// app's definition fingerprint) or absent. A change to what is deployed
// (the app appearing, or its removal) proceeds only once a quorum of the
// active members agrees; until then the status quo holds.

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// AnnotationVotePrefix + hub id holds that hub's Vote (JSON).
	AnnotationVotePrefix = "vote.multihub.argoproj.io/"
	// AnnotationRemoved: a quorum agreed to remove the app ({by, at} JSON).
	AnnotationRemoved = "multihub.argoproj.io/removed"
)

// Vote is one hub's view of an app.
type Vote struct {
	Present     bool   `json:"present"`
	Fingerprint string `json:"fingerprint,omitempty"`
	// Fields: a hash per definition field, for naming what differs (C9).
	Fields map[string]string `json:"fields,omitempty"`
	At     time.Time         `json:"at"`
}

// Removal records that a quorum agreed to remove the app.
type Removal struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
}

// CastVote records this hub's vote; it writes only when the vote changes.
func (c *Coordinator) CastVote(ctx context.Context, server string, key Key, present bool, fingerprint string) error {
	if c == nil {
		return nil
	}
	if !present {
		fingerprint = ""
	}
	return c.updateLeaseAnnotations(ctx, server, key, true, func(a map[string]string) bool {
		k := AnnotationVotePrefix + c.cfg.HubID
		var cur Vote
		if raw, ok := a[k]; ok && json.Unmarshal([]byte(raw), &cur) == nil && cur.Present == present && cur.Fingerprint == fingerprint {
			return false // unchanged
		}
		raw, _ := json.Marshal(Vote{Present: present, Fingerprint: fingerprint, At: c.now().UTC()})
		a[k] = string(raw)
		return true
	})
}

// MarkRemoved records that a quorum agreed to remove the app.
func (c *Coordinator) MarkRemoved(ctx context.Context, server string, key Key) error {
	if c == nil {
		return nil
	}
	return c.updateLeaseAnnotations(ctx, server, key, true, func(a map[string]string) bool {
		raw, _ := json.Marshal(Removal{By: c.cfg.HubID, At: c.now().UTC()})
		a[AnnotationRemoved] = string(raw)
		return true
	})
}

// VotesOf reads the votes (by hub id) and any removal record from a Lease.
func VotesOf(lease *coordinationv1.Lease) (map[string]Vote, *Removal) {
	votes := map[string]Vote{}
	var removed *Removal
	for k, raw := range lease.Annotations {
		switch {
		case strings.HasPrefix(k, AnnotationVotePrefix):
			var v Vote
			if json.Unmarshal([]byte(raw), &v) == nil {
				votes[strings.TrimPrefix(k, AnnotationVotePrefix)] = v
			}
		case k == AnnotationRemoved:
			var r Removal
			if json.Unmarshal([]byte(raw), &r) == nil {
				removed = &r
			}
		}
	}
	return votes, removed
}

// CurrentVotes reads the votes and removal record through the API.
func (c *Coordinator) CurrentVotes(ctx context.Context, server string, key Key) (map[string]Vote, *Removal, error) {
	if c == nil {
		return nil, nil, nil
	}
	client, err := c.clients(server)
	if err != nil {
		return nil, nil, fmt.Errorf("multihub: client for %s: %w", server, err)
	}
	lease, err := client.CoordinationV1().Leases(c.cfg.Namespace).Get(ctx, key.LeaseName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return map[string]Vote{}, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("multihub: get lease %s: %w", key.LeaseName(), err)
	}
	v, r := VotesOf(lease)
	return v, r, nil
}

// Tally is the outcome of the active members' votes.
type Tally struct {
	Present, Absent, Silent []string // active members by vote ("silent": none)
	Quorum                  int
	PresentAgreed           bool // a quorum voted present
	AbsentAgreed            bool // a quorum voted absent
}

// TallyVotes counts the votes of the active members in r. Votes of
// watching hubs and non-members don't count; an active member that hasn't
// voted is silent (not agreeing either way).
func TallyVotes(votes map[string]Vote, r Resolved) Tally {
	t := Tally{Quorum: r.Quorum}
	for _, id := range r.Active {
		v, ok := votes[id]
		switch {
		case !ok:
			t.Silent = append(t.Silent, id)
		case v.Present:
			t.Present = append(t.Present, id)
		default:
			t.Absent = append(t.Absent, id)
		}
	}
	sort.Strings(t.Present)
	sort.Strings(t.Absent)
	sort.Strings(t.Silent)
	t.PresentAgreed = r.Quorum > 0 && len(t.Present) >= r.Quorum
	t.AbsentAgreed = r.Quorum > 0 && len(t.Absent) >= r.Quorum
	return t
}

// ClearRemoved removes the removal record, but only if it is still the one
// recorded at (a newer removal is kept). It reports whether it cleared it.
func (c *Coordinator) ClearRemoved(ctx context.Context, server string, key Key, at time.Time) (bool, error) {
	if c == nil {
		return false, nil
	}
	cleared := false
	err := c.updateLeaseAnnotations(ctx, server, key, false, func(a map[string]string) bool {
		var r Removal
		if json.Unmarshal([]byte(a[AnnotationRemoved]), &r) != nil || !r.At.Equal(at) {
			return false
		}
		delete(a, AnnotationRemoved)
		cleared = true
		return true
	})
	return cleared, err
}

// PresentSince lists the active members of r whose present vote is dated
// after t, i.e. who saw the app (again) since then.
func PresentSince(votes map[string]Vote, r Resolved, t time.Time) []string {
	var out []string
	for _, id := range r.Active {
		if v, ok := votes[id]; ok && v.Present && v.At.After(t) {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// KeyOfLease reads the app key a coordination Lease is for (from its
// application annotation); ok is false for Leases that aren't per-app.
func KeyOfLease(lease *coordinationv1.Lease) (Key, bool) {
	full := lease.Annotations[AnnotationApplication]
	if full == "" {
		return Key{}, false
	}
	if i := strings.LastIndex(full, "/"); i >= 0 {
		return Key{InstallationID: full[:i], InstanceName: full[i+1:]}, true
	}
	return Key{InstanceName: full}, true
}
