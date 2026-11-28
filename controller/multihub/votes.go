package multihub

// App lifecycle agreement (C8 in docs/proposals/multi-hub-active-active.md).
// Each hub records its view of an app on the app's Lease: present (with the
// app's definition fingerprint) or absent. A change to what is deployed
// (the app appearing, or its removal) proceeds only once a quorum of the
// active members agrees; until then the status quo holds.

import (
	"context"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
)

const (
	// AnnotationVotePrefix + hub id holds that hub's Vote (JSON).
	AnnotationVotePrefix = "vote.multihub.argoproj.io/"
	// AnnotationRemoved: a quorum agreed to remove the app ({by, at} JSON).
	AnnotationRemoved = "multihub.argoproj.io/removed"
)

// Vote is one hub's view of an app.
type Vote struct {
	Present     bool      `json:"present"`
	Fingerprint string    `json:"fingerprint,omitempty"`
	At          time.Time `json:"at"`
}

// Removal records that a quorum agreed to remove the app.
type Removal struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
}

// CastVote records this hub's vote; it writes only when the vote changes.
func (c *Coordinator) CastVote(ctx context.Context, server string, key Key, present bool, fingerprint string) error {
	return nil
}

// MarkRemoved records that a quorum agreed to remove the app.
func (c *Coordinator) MarkRemoved(ctx context.Context, server string, key Key) error { return nil }

// VotesOf reads the votes (by hub id) and any removal record from a Lease.
func VotesOf(lease *coordinationv1.Lease) (map[string]Vote, *Removal) { return nil, nil }

// CurrentVotes reads the votes and removal record through the API.
func (c *Coordinator) CurrentVotes(ctx context.Context, server string, key Key) (map[string]Vote, *Removal, error) {
	return nil, nil, nil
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
func TallyVotes(votes map[string]Vote, r Resolved) Tally { return Tally{} }
