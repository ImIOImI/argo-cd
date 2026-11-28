package multihub

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

var three = []string{"hub-a", "hub-b", "hub-c"}

func TestPreferredHubIsDeterministicAndOrderIndependent(t *testing.T) {
	p := PreferredHub("argocd/lab-1", 42, three)
	assert.Contains(t, three, p)
	assert.Equal(t, p, PreferredHub("argocd/lab-1", 42, three))
	assert.Equal(t, p, PreferredHub("argocd/lab-1", 42, []string{"hub-c", "hub-a", "hub-b"}), "every hub computes the same answer")
	assert.Empty(t, PreferredHub("argocd/lab-1", 42, nil))
	assert.Equal(t, "hub-a", PreferredHub("argocd/lab-1", 42, []string{"hub-a"}))
}

// Over many apps, each of three hubs is preferred about a third of the time.
func TestPreferredHubSpreadsAppsEvenly(t *testing.T) {
	counts := map[string]int{}
	const n = 3000
	for i := range n {
		counts[PreferredHub(fmt.Sprintf("argocd/app-%d", i), 7, three)]++
	}
	for _, h := range three {
		share := float64(counts[h]) / n
		assert.InDelta(t, 1.0/3, share, 0.04, "%s: %.3f", h, share)
	}
}

// For one app, the preferred hub rotates across slots, roughly evenly.
func TestPreferredHubRotatesAcrossSlots(t *testing.T) {
	counts := map[string]int{}
	const slots = 3000
	for s := range int64(slots) {
		counts[PreferredHub("argocd/lab-1", s, three)]++
	}
	for _, h := range three {
		share := float64(counts[h]) / slots
		assert.InDelta(t, 1.0/3, share, 0.04, "%s: %.3f", h, share)
	}
}

// Removing a hub moves only the apps that preferred it.
func TestPreferredHubRemovingAHubOnlyMovesItsApps(t *testing.T) {
	two := []string{"hub-a", "hub-b"}
	moved := 0
	for i := range 3000 {
		app := fmt.Sprintf("argocd/app-%d", i)
		before, after := PreferredHub(app, 7, three), PreferredHub(app, 7, two)
		if before != "hub-c" {
			assert.Equal(t, before, after, "%s preferred %s, which is still there", app, before)
		} else {
			moved++
			assert.True(t, slices.Contains(two, after))
		}
	}
	assert.InDelta(t, 1000, moved, 150)
}
