package multihub

// Balanced refresh sharing (C7b in docs/proposals/multi-hub-active-active.md).
// For each app and refresh period ("slot"), every hub computes the same
// preferred hub with rendezvous (highest-random-weight) hashing over the
// live active hubs: no coordination needed, the choice rotates from slot to
// slot, and removing a hub only moves the apps that preferred it.

// PreferredHub returns the hub (from hubs) preferred to refresh app in slot;
// "" if hubs is empty.
func PreferredHub(app string, slot int64, hubs []string) string {
	return ""
}
