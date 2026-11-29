package multihub

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func def(fp string, fields map[string]string) Vote {
	return Vote{Present: true, Fingerprint: fp, Fields: fields}
}

var (
	defA = map[string]string{"source.repoURL": "r1", "source.targetRevision": "main", "project": "p"}
	defB = map[string]string{"source.repoURL": "r1", "source.targetRevision": "dev", "project": "p"}
)

func TestTallyDefinitionsMajorityWins(t *testing.T) {
	votes := map[string]Vote{"hub-a": def("A", defA), "hub-b": def("B", defB), "hub-c": def("A", defA)}
	d := TallyDefinitions(votes, resolvedActive("hub-a", "hub-b", "hub-c"), nil)

	assert.Equal(t, []string{"hub-a", "hub-b", "hub-c"}, d.Counted)
	assert.Equal(t, 2, d.Quorum)
	require.Len(t, d.Groups, 2)
	assert.Equal(t, []string{"hub-a", "hub-c"}, d.Groups[0].Hubs, "largest first")
	assert.True(t, d.Agreed("A"))
	assert.False(t, d.Agreed("B"), "hub-b is outvoted")
	require.NotNil(t, d.Winner())
	assert.Equal(t, "A", d.Winner().Fingerprint)
	assert.Equal(t, []string{"hub-b"}, d.Group("B").Hubs)
}

func TestTallyDefinitionsTwoHubsMustMatch(t *testing.T) {
	votes := map[string]Vote{"hub-a": def("A", defA), "hub-b": def("B", defB)}
	d := TallyDefinitions(votes, resolvedActive("hub-a", "hub-b"), nil)
	assert.False(t, d.Agreed("A"))
	assert.False(t, d.Agreed("B"))
	assert.Nil(t, d.Winner(), "no quorum for any definition")
}

func TestTallyDefinitionsThreeWaySplitHasNoWinner(t *testing.T) {
	votes := map[string]Vote{"hub-a": def("A", defA), "hub-b": def("B", defB), "hub-c": def("C", nil)}
	d := TallyDefinitions(votes, resolvedActive("hub-a", "hub-b", "hub-c"), nil)
	assert.Nil(t, d.Winner())
}

func TestTallyDefinitionsPausedHubDoesNotCount(t *testing.T) {
	votes := map[string]Vote{"hub-a": def("A", defA), "hub-b": def("B", defB)}
	d := TallyDefinitions(votes, resolvedActive("hub-a", "hub-b"), []string{"hub-b"})
	assert.Equal(t, []string{"hub-a"}, d.Counted)
	assert.Equal(t, 1, d.Quorum)
	assert.True(t, d.Agreed("A"), "with hub-b paused, hub-a's definition wins")
	assert.Nil(t, d.Group("B"))
}

func TestTallyDefinitionsIgnoresAbsentWatchingAndSilent(t *testing.T) {
	r := resolvedActive("hub-a", "hub-b", "hub-c")
	r.States["hub-w"] = StateWatching
	votes := map[string]Vote{"hub-a": def("A", defA), "hub-b": {Present: false}, "hub-w": def("A", defA)}
	d := TallyDefinitions(votes, r, nil)
	require.Len(t, d.Groups, 1)
	assert.Equal(t, []string{"hub-a"}, d.Groups[0].Hubs)
	assert.False(t, d.Agreed("A"), "1 of 3 (quorum 2)")
}

func TestTallyDefinitionsAllPausedNeverAgrees(t *testing.T) {
	votes := map[string]Vote{"hub-a": def("A", defA)}
	d := TallyDefinitions(votes, resolvedActive("hub-a"), []string{"hub-a"})
	assert.Equal(t, 0, d.Quorum)
	assert.False(t, d.Agreed("A"))
	assert.Nil(t, d.Winner())
}

func TestDifferingFields(t *testing.T) {
	assert.Equal(t, []string{"source.targetRevision"}, DifferingFields(defA, defB))
	assert.Equal(t, []string{"project", "source.repoURL", "source.targetRevision"}, DifferingFields(defA, nil))
	assert.Empty(t, DifferingFields(defA, defA))
}

func TestCastPresentRecordsTheDefinition(t *testing.T) {
	a, _, _, clk := twoHubs(t)
	require.NoError(t, a.CastPresent(t.Context(), server, key, "A", defA))
	votes, _, err := a.CurrentVotes(t.Context(), server, key)
	require.NoError(t, err)
	assert.Equal(t, defA, votes["hub-a"].Fields)
	first := votes["hub-a"].At

	clk.advance(time.Minute)
	require.NoError(t, a.CastPresent(t.Context(), server, key, "A", defA))
	votes, _, _ = a.CurrentVotes(t.Context(), server, key)
	assert.Equal(t, first, votes["hub-a"].At, "unchanged: not rewritten")

	require.NoError(t, a.CastPresent(t.Context(), server, key, "B", defB))
	votes, _, _ = a.CurrentVotes(t.Context(), server, key)
	assert.Equal(t, "B", votes["hub-a"].Fingerprint)
	assert.Equal(t, defB, votes["hub-a"].Fields)
}
