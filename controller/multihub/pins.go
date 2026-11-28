package multihub

// Revision pins for multi-source apps (C1, one pin per source). The pinned
// commits of all sources of an app are stored together, as JSON, in one
// annotation on the app's Lease. Each source's pin moves only to a strictly
// later commit (by commit time), independently of the others; a hub whose
// resolved revisions differ from the pinned set compares again at the
// pinned set. Single-source apps keep using AgreeRevision (pin.go).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AnnotationPinnedRevisions holds the pinned revisions of a multi-source
// app: a JSON list of {revision, commitTime}, one per source in order.
const AnnotationPinnedRevisions = "multihub.argoproj.io/pinned-revisions"

// PinsDecision is the outcome of AgreeRevisions.
type PinsDecision struct {
	Event PinEvent
	// Pins: the revisions to compare and sync against, one per source.
	Pins []Pin
}

// storedPin is one source's pin in AnnotationPinnedRevisions.
type storedPin struct {
	Revision   string    `json:"revision"`
	CommitTime time.Time `json:"commitTime"`
	By         string    `json:"by"`
	At         time.Time `json:"at"`
}

// AgreeRevisions offers this hub's resolved revisions (one per source) and
// returns the revisions all hubs should use.
func (c *Coordinator) AgreeRevisions(ctx context.Context, server string, key Key, cands []Candidate) (PinsDecision, error) {
	if c == nil {
		pins := make([]Pin, len(cands))
		for i, cd := range cands {
			pins[i] = Pin{Revision: cd.Revision, CommitTime: cd.CommitTime}
		}
		return PinsDecision{Event: PinDisabled, Pins: pins}, nil
	}
	if len(cands) == 0 {
		return PinsDecision{}, errors.New("multihub: no pin candidates")
	}
	for i, cd := range cands {
		if cd.Revision == "" || cd.CommitTime.IsZero() {
			return PinsDecision{}, fmt.Errorf("multihub: pin candidate %d needs a revision and a commit time", i)
		}
	}
	var d PinsDecision
	err := c.updateLeaseAnnotations(ctx, server, key, true, func(a map[string]string) bool {
		now := c.now().UTC()
		stored := decodePins(a[AnnotationPinnedRevisions])
		if len(stored) != len(cands) {
			stored = make([]storedPin, len(cands))
			for i, cd := range cands {
				stored[i] = storedPin{Revision: cd.Revision, CommitTime: cd.CommitTime.UTC(), By: c.cfg.HubID, At: now}
			}
			d = PinsDecision{Event: PinPinned, Pins: pinsOf(stored)}
			a[AnnotationPinnedRevisions] = encodePins(stored)
			return true
		}
		advanced := false
		for i, cd := range cands {
			if cd.Revision != stored[i].Revision && cd.CommitTime.After(stored[i].CommitTime) {
				stored[i] = storedPin{Revision: cd.Revision, CommitTime: cd.CommitTime.UTC(), By: c.cfg.HubID, At: now}
				advanced = true
			}
		}
		same := true
		for i, cd := range cands {
			if cd.Revision != stored[i].Revision {
				same = false
			}
		}
		switch {
		case !same:
			d.Event = PinAdopted // compare again at the pinned set
		case advanced:
			d.Event = PinAdvanced
		default:
			d.Event = PinKept
		}
		d.Pins = pinsOf(stored)
		if !advanced {
			return false // a read
		}
		a[AnnotationPinnedRevisions] = encodePins(stored)
		return true
	})
	if err != nil {
		return PinsDecision{}, err
	}
	return d, nil
}

// CurrentPins reads the pinned revisions without changing them.
func (c *Coordinator) CurrentPins(ctx context.Context, server string, key Key) ([]Pin, bool, error) {
	if c == nil {
		return nil, false, nil
	}
	client, err := c.clients(server)
	if err != nil {
		return nil, false, fmt.Errorf("multihub: client for %s: %w", server, err)
	}
	lease, err := client.CoordinationV1().Leases(c.cfg.Namespace).Get(ctx, key.LeaseName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("multihub: get lease %s: %w", key.LeaseName(), err)
	}
	stored := decodePins(lease.Annotations[AnnotationPinnedRevisions])
	return pinsOf(stored), len(stored) > 0, nil
}

func decodePins(raw string) []storedPin {
	var out []storedPin
	if raw == "" || json.Unmarshal([]byte(raw), &out) != nil {
		return nil
	}
	return out
}

func encodePins(p []storedPin) string {
	raw, _ := json.Marshal(p)
	return string(raw)
}

func pinsOf(stored []storedPin) []Pin {
	out := make([]Pin, len(stored))
	for i, s := range stored {
		out[i] = Pin{Revision: s.Revision, CommitTime: s.CommitTime, By: s.By, At: s.At}
	}
	return out
}
