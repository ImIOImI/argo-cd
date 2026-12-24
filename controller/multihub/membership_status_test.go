package multihub

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/labels"
)

var statusNow = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

func hubSelector() labels.Selector {
	return labels.SelectorFromSet(labels.Set{"multihub.argoproj.io/role": "hub"})
}

func rec(id string, age time.Duration) HubRecord {
	return HubRecord{ID: id, Labels: map[string]string{"multihub.argoproj.io/role": "hub"}, LastSeen: statusNow.Add(-age)}
}

func statusInput(spokes map[string][]HubRecord) StatusInput {
	return StatusInput{
		HubID: "hub-b", State: StateActive, Member: true,
		Membership: Membership{Members: []MemberEntry{{Selector: hubSelector(), State: StateActive}}},
		Generation: 4,
		Spokes:     spokes,
		Now:        statusNow,
		LiveWindow: 90 * time.Second,
	}
}

func TestMembershipStatusGroupsSpokesThatSeeTheSame(t *testing.T) {
	all := []HubRecord{rec("hub-a", time.Second), rec("hub-b", time.Second), rec("hub-c", time.Second)}
	s := BuildMembershipStatus(statusInput(map[string][]HubRecord{
		"https://spoke-2": all,
		"https://spoke-1": all,
	}), nil)

	assert.Equal(t, HubStatus{ID: "hub-b", State: "active"}, s.Hub)
	assert.Equal(t, 3, s.ActiveMembers)
	assert.Equal(t, 2, s.Quorum)
	assert.Equal(t, int64(4), s.ObservedGeneration)
	require.Len(t, s.Views, 1, "both spokes see the same: one view")
	assert.Equal(t, []string{"https://spoke-1", "https://spoke-2"}, s.Views[0].Spokes, "sorted")
	assert.Equal(t, []string{"hub-a", "hub-b", "hub-c"}, s.Views[0].Active)
	assert.Empty(t, s.Views[0].Silent)
	assert.Equal(t, 2, s.Views[0].Quorum)
}

// A spoke where hub-c's record is stale gets its own view (hub-c silent
// there), and a spoke without hub-c at all another one; the strictest view
// sets the counts.
func TestMembershipStatusShowsTheOddSpoke(t *testing.T) {
	s := BuildMembershipStatus(statusInput(map[string][]HubRecord{
		"https://spoke-1": {rec("hub-a", time.Second), rec("hub-b", time.Second), rec("hub-c", time.Second)},
		"https://spoke-2": {rec("hub-a", time.Second), rec("hub-b", time.Second), rec("hub-c", time.Second)},
		"https://spoke-3": {rec("hub-a", time.Second), rec("hub-b", time.Second), rec("hub-c", 10*time.Minute)},
		"https://spoke-4": {rec("hub-a", time.Second), rec("hub-b", time.Second)},
	}), nil)

	assert.Equal(t, 3, s.ActiveMembers)
	assert.Equal(t, 2, s.Quorum)
	require.Len(t, s.Views, 3)
	assert.Equal(t, []string{"https://spoke-1", "https://spoke-2"}, s.Views[0].Spokes, "most spokes first")
	assert.Equal(t, []string{"https://spoke-3"}, s.Views[1].Spokes)
	assert.Equal(t, []string{"hub-c"}, s.Views[1].Silent)
	assert.Equal(t, []string{"hub-a", "hub-b", "hub-c"}, s.Views[1].Active, "silent hubs still count")
	assert.Equal(t, []string{"https://spoke-4"}, s.Views[2].Spokes)
	assert.Equal(t, []string{"hub-a", "hub-b"}, s.Views[2].Active)
	assert.Equal(t, 2, s.Views[2].Quorum)
}

func TestMembershipStatusListsWatchingHubs(t *testing.T) {
	in := statusInput(map[string][]HubRecord{"https://spoke-1": {rec("hub-a", time.Second), rec("hub-b", time.Second), rec("hub-c", time.Second)}})
	in.Membership.Members = append([]MemberEntry{{ID: "hub-c", State: StateWatching}}, in.Membership.Members...)
	s := BuildMembershipStatus(in, nil)
	require.Len(t, s.Views, 1)
	assert.Equal(t, []string{"hub-a", "hub-b"}, s.Views[0].Active)
	assert.Equal(t, []string{"hub-c"}, s.Views[0].Watching)
	assert.Equal(t, 2, s.ActiveMembers)
}

func TestMembershipStatusThisHubsState(t *testing.T) {
	in := statusInput(nil)
	in.State = StateWatching
	assert.Equal(t, "watching", BuildMembershipStatus(in, nil).Hub.State)
	in.Member = false
	assert.Equal(t, StateNotAMember, BuildMembershipStatus(in, nil).Hub.State)
}

// No spokes seen yet: the hubs declared by id still count.
func TestMembershipStatusWithoutSpokes(t *testing.T) {
	in := statusInput(nil)
	in.Membership.Members = []MemberEntry{{ID: "hub-a", State: StateActive}, {ID: "hub-b", State: StateActive}}
	s := BuildMembershipStatus(in, nil)
	assert.Equal(t, 2, s.ActiveMembers)
	assert.Equal(t, 2, s.Quorum)
	assert.Empty(t, s.Views)
}

func TestMembershipStatusResolveErrorIsItsOwnView(t *testing.T) {
	in := statusInput(map[string][]HubRecord{"https://spoke-1": {
		{ID: "hub-a", Labels: map[string]string{"multihub.argoproj.io/role": "hub", "region": "eu"}, LastSeen: statusNow},
	}})
	in.Membership.Members = append(in.Membership.Members, MemberEntry{Selector: labels.SelectorFromSet(labels.Set{"region": "eu"}), State: StateWatching})
	s := BuildMembershipStatus(in, nil)
	require.Len(t, s.Views, 1)
	assert.Contains(t, s.Views[0].Error, "different states")
}

func TestMembershipStatusValidCondition(t *testing.T) {
	in := statusInput(nil)
	s := BuildMembershipStatus(in, nil)
	require.Len(t, s.Conditions, 1)
	assert.Equal(t, StatusCondition{Type: ConditionValid, Status: "True", Reason: "InForce", LastTransitionTime: statusNow.Format(time.RFC3339)}, s.Conditions[0])

	// Same status later: the transition time is kept, so nothing changes.
	in.Now = statusNow.Add(time.Hour)
	again := BuildMembershipStatus(in, &s)
	assert.Equal(t, s, again)

	// A newer version is rejected: False, with the reason; a new transition.
	in.Rejected = errors.New("hubmembership: refreshPeriod must be more than 0")
	bad := BuildMembershipStatus(in, &again)
	require.Len(t, bad.Conditions, 1)
	assert.Equal(t, "False", bad.Conditions[0].Status)
	assert.Equal(t, "Rejected", bad.Conditions[0].Reason)
	assert.Contains(t, bad.Conditions[0].Message, "refreshPeriod must be more than 0")
	assert.Contains(t, bad.Conditions[0].Message, "last valid")
	assert.Equal(t, in.Now.Format(time.RFC3339), bad.Conditions[0].LastTransitionTime)
}

func TestMembershipStatusIsDeterministic(t *testing.T) {
	spokes := map[string][]HubRecord{}
	for _, s := range []string{"https://a", "https://b", "https://c", "https://d"} {
		spokes[s] = []HubRecord{rec("hub-c", time.Second), rec("hub-a", time.Second), rec("hub-b", time.Second)}
	}
	first := BuildMembershipStatus(statusInput(spokes), nil)
	for range 20 {
		assert.Equal(t, first, BuildMembershipStatus(statusInput(spokes), nil))
	}
}
