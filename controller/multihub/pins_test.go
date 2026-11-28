package multihub

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func revs(pins []Pin) []string {
	var out []string
	for _, p := range pins {
		out = append(out, p.Revision)
	}
	return out
}

func TestPinsFirstCandidatesArePinned(t *testing.T) {
	a, b, spoke, _ := twoHubs(t)
	d, err := a.AgreeRevisions(t.Context(), server, key, []Candidate{cand("chart1", t1), cand("vals1", t1)})
	require.NoError(t, err)
	assert.Equal(t, PinPinned, d.Event)
	require.Equal(t, []string{"chart1", "vals1"}, revs(d.Pins))
	assert.Equal(t, "hub-a", d.Pins[0].By)

	got, ok, err := b.CurrentPins(t.Context(), server, key)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []string{"chart1", "vals1"}, revs(got))
	assert.True(t, got[1].CommitTime.Equal(t1))

	before := leaseUpdates(spoke.Actions())
	d, err = b.AgreeRevisions(t.Context(), server, key, []Candidate{cand("chart1", t1), cand("vals1", t1)})
	require.NoError(t, err)
	assert.Equal(t, PinKept, d.Event)
	assert.Equal(t, before, leaseUpdates(spoke.Actions()), "agreeing is a read")
}

func TestPinsAdvanceEachSourceIndependently(t *testing.T) {
	a, b, _, _ := twoHubs(t)
	_, err := a.AgreeRevisions(t.Context(), server, key, []Candidate{cand("chart1", t1), cand("vals1", t1)})
	require.NoError(t, err)

	// hub-b saw a newer values commit; the chart didn't change.
	d, err := b.AgreeRevisions(t.Context(), server, key, []Candidate{cand("chart1", t1), cand("vals2", t2)})
	require.NoError(t, err)
	assert.Equal(t, PinAdvanced, d.Event)
	assert.Equal(t, []string{"chart1", "vals2"}, revs(d.Pins))

	// hub-a is behind on values: it adopts the pinned set.
	d, err = a.AgreeRevisions(t.Context(), server, key, []Candidate{cand("chart1", t1), cand("vals1", t1)})
	require.NoError(t, err)
	assert.Equal(t, PinAdopted, d.Event)
	assert.Equal(t, []string{"chart1", "vals2"}, revs(d.Pins), "a stale hub must not move a pin back")
}

// One hub is ahead on one source and behind on another: each source keeps
// its newest commit, and the hub must compare again at that set.
func TestPinsMixedNewerAndOlderTakeTheNewestOfEach(t *testing.T) {
	a, b, _, _ := twoHubs(t)
	_, err := a.AgreeRevisions(t.Context(), server, key, []Candidate{cand("chart1", t1), cand("vals2", t2)})
	require.NoError(t, err)

	d, err := b.AgreeRevisions(t.Context(), server, key, []Candidate{cand("chart3", t3), cand("vals1", t1)})
	require.NoError(t, err)
	assert.Equal(t, PinAdopted, d.Event, "the result isn't what hub-b compared: compare again")
	assert.Equal(t, []string{"chart3", "vals2"}, revs(d.Pins))

	got, _, err := a.CurrentPins(t.Context(), server, key)
	require.NoError(t, err)
	assert.Equal(t, []string{"chart3", "vals2"}, revs(got), "hub-b's newer chart was recorded")
}

// Sources added or removed: the stored set no longer lines up, so start a
// new pin from this hub's candidates.
func TestPinsRepinWhenTheNumberOfSourcesChanges(t *testing.T) {
	a, b, _, _ := twoHubs(t)
	_, err := a.AgreeRevisions(t.Context(), server, key, []Candidate{cand("chart1", t1), cand("vals1", t1)})
	require.NoError(t, err)
	d, err := b.AgreeRevisions(t.Context(), server, key, []Candidate{cand("chart1", t1), cand("vals1", t1), cand("extra1", t1)})
	require.NoError(t, err)
	assert.Equal(t, PinPinned, d.Event)
	assert.Equal(t, []string{"chart1", "vals1", "extra1"}, revs(d.Pins))
}

func TestPinsRejectInvalidCandidates(t *testing.T) {
	a, _, _, _ := twoHubs(t)
	for name, cands := range map[string][]Candidate{
		"none":           nil,
		"empty revision": {cand("", t1)},
		"no commit time": {{Revision: "x"}},
	} {
		_, err := a.AgreeRevisions(t.Context(), server, key, cands)
		assert.Error(t, err, name)
	}
}

func TestPinsKeepTheSingleSourcePin(t *testing.T) {
	a, _, _, _ := twoHubs(t)
	_, err := a.AgreeRevision(t.Context(), server, key, cand("single1", t1))
	require.NoError(t, err)
	_, err = a.AgreeRevisions(t.Context(), server, key, []Candidate{cand("chart1", t1), cand("vals1", t1)})
	require.NoError(t, err)
	p, ok, err := a.CurrentPin(t.Context(), server, key)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, "single1", p.Revision, "separate annotations")
}

func TestDisabledCoordinatorPinsPassThrough(t *testing.T) {
	var c *Coordinator
	d, err := c.AgreeRevisions(t.Context(), server, key, []Candidate{cand("chart1", t1)})
	require.NoError(t, err)
	assert.Equal(t, PinDisabled, d.Event)
	assert.Equal(t, []string{"chart1"}, revs(d.Pins))
	_, ok, err := c.CurrentPins(t.Context(), server, key)
	require.NoError(t, err)
	assert.False(t, ok)
}
