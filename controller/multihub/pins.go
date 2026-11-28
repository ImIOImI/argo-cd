package multihub

// Revision pins for multi-source apps (C1, one pin per source). The pinned
// commits of all sources of an app are stored together, as JSON, in one
// annotation on the app's Lease. Each source's pin moves only to a strictly
// later commit (by commit time), independently of the others; a hub whose
// resolved revisions differ from the pinned set compares again at the
// pinned set. Single-source apps keep using AgreeRevision (pin.go).

import "context"

// AnnotationPinnedRevisions holds the pinned revisions of a multi-source
// app: a JSON list of {revision, commitTime}, one per source in order.
const AnnotationPinnedRevisions = "multihub.argoproj.io/pinned-revisions"

// PinsDecision is the outcome of AgreeRevisions.
type PinsDecision struct {
	Event PinEvent
	// Pins: the revisions to compare and sync against, one per source.
	Pins []Pin
}

// AgreeRevisions offers this hub's resolved revisions (one per source) and
// returns the revisions all hubs should use.
func (c *Coordinator) AgreeRevisions(ctx context.Context, server string, key Key, cands []Candidate) (PinsDecision, error) {
	return PinsDecision{}, nil
}

// CurrentPins reads the pinned revisions without changing them.
func (c *Coordinator) CurrentPins(ctx context.Context, server string, key Key) ([]Pin, bool, error) {
	return nil, false, nil
}
