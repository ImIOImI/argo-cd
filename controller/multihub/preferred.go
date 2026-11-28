package multihub

// Balanced refresh sharing (C7b in docs/proposals/multi-hub-active-active.md).
// For each app and refresh period ("slot"), every hub computes the same
// preferred hub with rendezvous (highest-random-weight) hashing over the
// live active hubs: no coordination needed, the choice rotates from slot to
// slot, and removing a hub only moves the apps that preferred it.

import (
	"hash/fnv"
	"strconv"
)

// PreferredHub returns the hub (from hubs) preferred to refresh app in slot;
// "" if hubs is empty.
func PreferredHub(app string, slot int64, hubs []string) string {
	var best string
	var bestScore uint64
	for _, h := range hubs {
		f := fnv.New64a()
		_, _ = f.Write([]byte(app))
		_, _ = f.Write([]byte{0})
		_, _ = f.Write([]byte(strconv.FormatInt(slot, 10)))
		_, _ = f.Write([]byte{0})
		_, _ = f.Write([]byte(h))
		score := mix64(f.Sum64())
		if best == "" || score > bestScore || (score == bestScore && h < best) {
			best, bestScore = h, score
		}
	}
	return best
}

// mix64 spreads FNV's output (a finalizer from splitmix64), so similar
// inputs don't give correlated scores.
func mix64(x uint64) uint64 {
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	x ^= x >> 31
	return x
}
