package multihub

import (
	"time"
)

// MembershipStatus is one hub's view of the hub group, written to the status
// of its own copy of the HubMembership (each hub has its own).
type MembershipStatus struct {
	Hub HubStatus `json:"hub"`
	// ActiveMembers and Quorum: the strictest view, i.e. the largest set of
	// active members this hub counts on any destination.
	ActiveMembers      int               `json:"activeMembers"`
	Quorum             int               `json:"quorum"`
	ObservedGeneration int64             `json:"observedGeneration,omitempty"`
	Conditions         []StatusCondition `json:"conditions,omitempty"`
	// Views groups the destinations by what this hub sees on them.
	Views []MembershipView `json:"views,omitempty"`
}

// HubStatus is this hub's own id and state.
type HubStatus struct {
	ID string `json:"id"`
	// State: active, watching, or not-a-member.
	State string `json:"state"`
}

// StateNotAMember is HubStatus.State for a hub that matches no entry.
const StateNotAMember = "not-a-member"

// MembershipView is the membership as resolved on a set of destinations
// that all see the same thing.
type MembershipView struct {
	Spokes   []string `json:"spokes"`
	Active   []string `json:"active,omitempty"`
	Watching []string `json:"watching,omitempty"`
	// Silent: active members without a fresh hub record on these spokes
	// (they still count toward votes until forgotten).
	Silent []string `json:"silent,omitempty"`
	Quorum int      `json:"quorum"`
	// Error: why the membership can't be resolved there (e.g. a hub
	// matching selectors with different states).
	Error string `json:"error,omitempty"`
}

// StatusCondition is a Kubernetes-style condition.
type StatusCondition struct {
	Type               string `json:"type"`
	Status             string `json:"status"`
	Reason             string `json:"reason,omitempty"`
	Message            string `json:"message,omitempty"`
	LastTransitionTime string `json:"lastTransitionTime,omitempty"`
}

// ConditionValid says whether the latest HubMembership is the one in force.
const ConditionValid = "Valid"

// StatusInput is what a hub knows when it writes its status.
type StatusInput struct {
	HubID  string
	State  MemberState
	Member bool
	// Membership is the one in force; Rejected is why a newer version was
	// rejected (the last valid one stays in force), or nil.
	Membership Membership
	Rejected   error
	Generation int64
	// Spokes: the hub records seen on each destination.
	Spokes     map[string][]HubRecord
	Now        time.Time
	LiveWindow time.Duration
}

// BuildMembershipStatus computes the status. prev (may be nil) keeps a
// condition's lastTransitionTime while its status doesn't change, so an
// unchanged view gives an identical status.
func BuildMembershipStatus(in StatusInput, prev *MembershipStatus) MembershipStatus {
	return MembershipStatus{}
}
