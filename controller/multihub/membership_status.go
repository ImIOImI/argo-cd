package multihub

import (
	"fmt"
	"slices"
	"sort"
	"strings"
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
	s := MembershipStatus{
		Hub:                HubStatus{ID: in.HubID, State: string(in.State)},
		ObservedGeneration: in.Generation,
	}
	if !in.Member {
		s.Hub.State = StateNotAMember
	}

	// One view per destination, then grouped by identical views.
	byKey := map[string]*MembershipView{}
	for server, records := range in.Spokes {
		v := resolveView(in, records)
		key := strings.Join([]string{strings.Join(v.Active, ","), strings.Join(v.Watching, ","), strings.Join(v.Silent, ","), fmt.Sprint(v.Quorum), v.Error}, "|")
		g, ok := byKey[key]
		if !ok {
			g = &v
			byKey[key] = g
		}
		g.Spokes = append(g.Spokes, server)
	}
	for _, g := range byKey {
		sort.Strings(g.Spokes)
		s.Views = append(s.Views, *g)
	}
	sort.Slice(s.Views, func(i, j int) bool {
		if len(s.Views[i].Spokes) != len(s.Views[j].Spokes) {
			return len(s.Views[i].Spokes) > len(s.Views[j].Spokes)
		}
		return s.Views[i].Spokes[0] < s.Views[j].Spokes[0]
	})

	// The strictest view sets the counts; with no destinations, the hubs
	// declared by id.
	if len(s.Views) == 0 {
		if r, err := in.Membership.Resolve(nil, in.Now); err == nil {
			s.ActiveMembers = len(r.Active)
		}
	}
	for _, v := range s.Views {
		s.ActiveMembers = max(s.ActiveMembers, len(v.Active))
	}
	s.Quorum = QuorumFor(s.ActiveMembers)

	valid := StatusCondition{Type: ConditionValid, Status: "True", Reason: "InForce"}
	if in.Rejected != nil {
		valid = StatusCondition{Type: ConditionValid, Status: "False", Reason: "Rejected",
			Message: "the latest HubMembership was rejected; the last valid one stays in force: " + in.Rejected.Error()}
	}
	valid.LastTransitionTime = in.Now.UTC().Format(time.RFC3339)
	if prev != nil {
		for _, c := range prev.Conditions {
			if c.Type == valid.Type && c.Status == valid.Status {
				valid.LastTransitionTime = c.LastTransitionTime
			}
		}
	}
	s.Conditions = []StatusCondition{valid}
	return s
}

// resolveView is the membership as resolved on one destination's records.
func resolveView(in StatusInput, records []HubRecord) MembershipView {
	r, err := in.Membership.Resolve(records, in.Now)
	if err != nil {
		return MembershipView{Error: err.Error()}
	}
	v := MembershipView{Active: r.Active, Quorum: r.Quorum}
	for id, st := range r.States {
		if st == StateWatching {
			v.Watching = append(v.Watching, id)
		}
	}
	sort.Strings(v.Watching)
	for _, id := range r.Active {
		if !slices.ContainsFunc(records, func(h HubRecord) bool { return h.ID == id && in.Now.Sub(h.LastSeen) <= in.LiveWindow }) {
			v.Silent = append(v.Silent, id)
		}
	}
	return v
}
