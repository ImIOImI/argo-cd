package multihub

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestVotesAreRecordedPerHub(t *testing.T) {
	a, b, spoke, clk := twoHubs(t)
	require.NoError(t, a.CastVote(t.Context(), server, key, true, "fp-1"))
	require.NoError(t, b.CastVote(t.Context(), server, key, false, ""))

	votes, removed, err := a.CurrentVotes(t.Context(), server, key)
	require.NoError(t, err)
	assert.Nil(t, removed)
	assert.Equal(t, Vote{Present: true, Fingerprint: "fp-1", At: clk.t}, votes["hub-a"])
	assert.False(t, votes["hub-b"].Present)

	lease, err := spoke.CoordinationV1().Leases(DefaultNamespace).Get(t.Context(), key.LeaseName(), metav1.GetOptions{})
	require.NoError(t, err)
	v, _ := VotesOf(lease)
	assert.Len(t, v, 2)
	assert.Empty(t, holderOf(lease), "voting doesn't take the operation lease")
}

func TestCastVoteWritesOnlyOnChange(t *testing.T) {
	a, _, spoke, clk := twoHubs(t)
	require.NoError(t, a.CastVote(t.Context(), server, key, true, "fp-1"))
	before := leaseUpdates(spoke.Actions())
	clk.advance(time.Minute)
	require.NoError(t, a.CastVote(t.Context(), server, key, true, "fp-1"))
	assert.Equal(t, before, leaseUpdates(spoke.Actions()), "same vote: no write")
	require.NoError(t, a.CastVote(t.Context(), server, key, true, "fp-2"))
	assert.Equal(t, before+1, leaseUpdates(spoke.Actions()))
	votes, _, err := a.CurrentVotes(t.Context(), server, key)
	require.NoError(t, err)
	assert.True(t, votes["hub-a"].At.Equal(clk.t), "a changed vote is re-dated")
}

func TestMarkRemoved(t *testing.T) {
	a, b, _, clk := twoHubs(t)
	require.NoError(t, a.MarkRemoved(t.Context(), server, key))
	_, removed, err := b.CurrentVotes(t.Context(), server, key)
	require.NoError(t, err)
	require.NotNil(t, removed)
	assert.Equal(t, Removal{By: "hub-a", At: clk.t}, *removed)
}

func resolvedActive(ids ...string) Resolved {
	r := Resolved{States: map[string]MemberState{}, Active: ids, Quorum: QuorumFor(len(ids))}
	for _, id := range ids {
		r.States[id] = StateActive
	}
	return r
}

func TestTallyVotes(t *testing.T) {
	present := Vote{Present: true, Fingerprint: "fp"}
	absent := Vote{Present: false}

	// Two active hubs: unanimous.
	two := resolvedActive("hub-a", "hub-b")
	tl := TallyVotes(map[string]Vote{"hub-a": present}, two)
	assert.False(t, tl.PresentAgreed, "1 of 2: not unanimous")
	assert.Equal(t, []string{"hub-b"}, tl.Silent)
	assert.True(t, TallyVotes(map[string]Vote{"hub-a": present, "hub-b": present}, two).PresentAgreed)
	assert.False(t, TallyVotes(map[string]Vote{"hub-a": absent, "hub-b": present}, two).AbsentAgreed)

	// Three active hubs: majority.
	three := resolvedActive("hub-a", "hub-b", "hub-c")
	tl = TallyVotes(map[string]Vote{"hub-a": absent, "hub-b": absent, "hub-c": present}, three)
	assert.True(t, tl.AbsentAgreed, "2 of 3")
	assert.False(t, tl.PresentAgreed)
	assert.Equal(t, 2, tl.Quorum)
	assert.Equal(t, []string{"hub-a", "hub-b"}, tl.Absent)

	// Votes from hubs that aren't active members don't count.
	r := resolvedActive("hub-a", "hub-b")
	r.States["hub-w"] = StateWatching
	tl = TallyVotes(map[string]Vote{"hub-a": present, "hub-w": present, "hub-x": present}, r)
	assert.False(t, tl.PresentAgreed)
	assert.Equal(t, []string{"hub-a"}, tl.Present)
}

func TestDisabledCoordinatorVotes(t *testing.T) {
	var c *Coordinator
	require.NoError(t, c.CastVote(t.Context(), server, key, true, "fp"))
	require.NoError(t, c.MarkRemoved(t.Context(), server, key))
	v, r, err := c.CurrentVotes(t.Context(), server, key)
	require.NoError(t, err)
	assert.Empty(t, v)
	assert.Nil(t, r)
}

func TestClearRemovedOnlyClearsTheGivenRecord(t *testing.T) {
	a, b, _, clk := twoHubs(t)
	require.NoError(t, a.MarkRemoved(t.Context(), server, key))
	_, first, err := a.CurrentVotes(t.Context(), server, key)
	require.NoError(t, err)

	clk.advance(time.Minute)
	require.NoError(t, b.MarkRemoved(t.Context(), server, key)) // a newer removal
	cleared, err := a.ClearRemoved(t.Context(), server, key, first.At)
	require.NoError(t, err)
	assert.False(t, cleared, "a newer removal is kept")

	_, newer, err := a.CurrentVotes(t.Context(), server, key)
	require.NoError(t, err)
	cleared, err = a.ClearRemoved(t.Context(), server, key, newer.At)
	require.NoError(t, err)
	assert.True(t, cleared)
	_, gone, err := a.CurrentVotes(t.Context(), server, key)
	require.NoError(t, err)
	assert.Nil(t, gone)
}

func TestPresentSince(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	votes := map[string]Vote{
		"hub-a": {Present: true, At: t0.Add(time.Minute)},
		"hub-b": {Present: true, At: t0.Add(-time.Minute)}, // before
		"hub-c": {Present: false, At: t0.Add(time.Minute)},
		"hub-w": {Present: true, At: t0.Add(time.Minute)}, // watching
	}
	r := resolvedActive("hub-a", "hub-b", "hub-c")
	r.States["hub-w"] = StateWatching
	assert.Equal(t, []string{"hub-a"}, PresentSince(votes, r, t0))
}
