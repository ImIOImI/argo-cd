package controller

// Glue between the application controller and controller/multihub. Kept in its
// own file so the fork's footprint in appcontroller.go stays a few call sites.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand"
	"reflect"
	"slices"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/argoproj/argo-cd/v3/common"
	"github.com/argoproj/argo-cd/v3/controller/multihub"
	appv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/argoproj/argo-cd/v3/reposerver/apiclient"
	applog "github.com/argoproj/argo-cd/v3/util/app/log"
	"github.com/argoproj/argo-cd/v3/util/argo"
	utilio "github.com/argoproj/argo-cd/v3/util/io"
)

const (
	// How often a hub waiting for another hub's operation lease re-checks.
	multihubOperationWait = 5 * time.Second
	// Upper bound on the auto-sync re-check delay. The holder's own sync
	// changes the destination, which triggers a refresh sooner anyway.
	multihubMaxAutoSyncRecheck = 15 * time.Second
	// multihubClaimSlack is added to a lease's remaining time when scheduling
	// the refresh that may claim it, so the lease has surely expired.
	multihubClaimSlack = time.Second
)

// Kubernetes Event reasons emitted on the Application.
const (
	EventReasonMultihubTakeover           = "MultihubLeaseTakeover"
	EventReasonMultihubLost               = "MultihubLeaseLost"
	EventReasonMultihubError              = "MultihubLeaseError"
	EventReasonMultihubReleaseError       = "MultihubLeaseReleaseError"
	EventReasonMultihubOperationTakenOver = "MultihubOperationTakenOver"
	EventReasonMultihubOverrideSet        = "MultihubOverrideSet"
	EventReasonMultihubOverrideCleared    = "MultihubOverrideCleared"
	EventReasonMultihubAutoSyncPaused     = "MultihubAutoSyncPaused"
	EventReasonMultihubOperationWaiting   = "MultihubOperationWaiting"
)

// multihubInit is called once from NewApplicationController.
func (ctrl *ApplicationController) multihubInit(repoClientset apiclient.Clientset) {
	cfg := multihub.ConfigFromEnv()
	ctrl.multihub = multihub.New(cfg, ctrl.multihubClient)
	if !ctrl.multihub.Enabled() {
		return
	}
	// C8: re-check what generates an app when the hubs' votes on it disagree.
	ctrl.multihub.OnLeaseChange(ctrl.multihubOnVotes)
	ctrl.multihubCommitTime = ctrl.multihubRepoCommitTime(repoClientset)
	ctrl.multihubSourceCommitTime = ctrl.multihubRepoCommitTimeFor(repoClientset)
	t := cfg.Telemetry
	if t.Metrics {
		if err := multihub.RegisterMetrics(ctrlmetrics.Registry); err != nil {
			log.WithError(err).Warn("multihub: failed to register metrics")
		}
	}
	log.WithFields(log.Fields{
		"multihub.hub":                     cfg.HubID,
		"multihub.namespace":               cfg.Namespace,
		"multihub.lease_duration":          cfg.LeaseDuration.String(),
		"multihub.settle_window":           cfg.SettleWindow.String(),
		"multihub.log_lifecycle":           t.LogLifecycle,
		"multihub.log_renewals":            t.LogRenewals,
		"multihub.log_denials":             string(t.LogDenials),
		"multihub.log_denials_reset_after": t.DenialsResetAfter.String(),
		"multihub.events":                  t.Events,
		"multihub.metrics":                 t.Metrics,
	}).Infof("multihub coordination enabled: hub id %q", cfg.HubID)
}

// multihubClient builds a client for a destination cluster from its stored
// credentials (the same ones the controller syncs with).
func (ctrl *ApplicationController) multihubClient(server string) (kubernetes.Interface, error) {
	cluster, err := ctrl.db.GetCluster(context.Background(), server)
	if err != nil {
		return nil, err
	}
	cfg, err := cluster.RESTConfig()
	if err != nil {
		return nil, err
	}
	return kubernetes.NewForConfig(cfg)
}

func (ctrl *ApplicationController) multihubTarget(ctx context.Context, app *appv1.Application) (string, multihub.Key, error) {
	cluster, err := argo.GetDestinationCluster(ctx, app.Spec.Destination, ctrl.db)
	if err != nil {
		return "", multihub.Key{}, fmt.Errorf("multihub: destination cluster: %w", err)
	}
	installationID, err := ctrl.settingsMgr.GetInstallationID()
	if err != nil {
		return "", multihub.Key{}, fmt.Errorf("multihub: installation ID: %w", err)
	}
	return cluster.Server, multihub.Key{InstallationID: installationID, InstanceName: app.InstanceName(ctrl.namespace)}, nil
}

// multihubAcquire takes or renews the operation lease for app on the given
// code path (multihub.PathAutoSync applies the settle window) and reports the
// decision. On error the returned Decision has Event == EventError.
func (ctrl *ApplicationController) multihubAcquire(ctx context.Context, app *appv1.Application, path string) (multihub.Decision, error) {
	server, key, err := ctrl.multihubTarget(ctx, app)
	var d multihub.Decision
	if err == nil {
		if path == multihub.PathAutoSync {
			d, err = ctrl.multihub.AcquireForAutoSync(ctx, server, key)
		} else {
			d, err = ctrl.multihub.AcquireForOperation(ctx, server, key)
		}
	}
	if err != nil {
		d = multihub.Decision{Event: multihub.EventError, Reason: err.Error()}
	}
	ctrl.multihubReport(ctx, app, path, d, multihubMessage(path, d))
	return d, err
}

func (ctrl *ApplicationController) multihubRelease(ctx context.Context, app *appv1.Application) {
	if !ctrl.multihub.Enabled() {
		return
	}
	server, key, err := ctrl.multihubTarget(ctx, app)
	if err == nil {
		err = ctrl.multihub.Release(ctx, server, key)
	}
	d := multihub.Decision{Event: multihub.EventReleased, Holder: ctrl.multihub.HubID(), Reason: "operation completed"}
	if err != nil {
		// Not fatal: the lease expires on its own.
		d = multihub.Decision{Event: multihub.EventReleaseError, Reason: err.Error()}
	}
	ctrl.multihubReport(ctx, app, multihub.PathOperation, d, multihubMessage(multihub.PathOperation, d))
}

// multihubLost reports an in-progress operation that found its lease taken over.
func (ctrl *ApplicationController) multihubLost(ctx context.Context, app *appv1.Application, d multihub.Decision, message string) {
	d.Event = multihub.EventLost
	ctrl.multihubReport(ctx, app, multihub.PathOperation, d, message)
}

// multihubReport is the single place a lease decision becomes a log line, a
// metric sample and, by policy, a Kubernetes Event (see multihub/telemetry.go).
func (ctrl *ApplicationController) multihubReport(ctx context.Context, app *appv1.Application, path string, d multihub.Decision, message string) {
	if !ctrl.multihub.Enabled() || d.Event == multihub.EventDisabled {
		return
	}
	hub := ctrl.multihub.HubID()
	if ctrl.multihub.Telemetry().Metrics {
		multihub.DecisionsTotal.WithLabelValues(hub, path, string(d.Event)).Inc()
	}
	plan := ctrl.multihub.Reporter().Plan(app.QualifiedName(), path, d.Event, d.Holder, d.Reason)

	fields := log.Fields{
		"multihub.hub":    hub,
		"multihub.path":   path,
		"multihub.event":  string(d.Event),
		"multihub.reason": d.Reason,
	}
	if d.Holder != "" {
		fields["multihub.holder"] = d.Holder
	}
	if d.Generation != 0 {
		fields["multihub.generation"] = d.Generation
	}
	if d.RetryAfter > 0 {
		fields["multihub.retry_after"] = d.RetryAfter.Round(time.Millisecond).String()
	}
	log.WithFields(applog.GetAppLogFields(app)).WithFields(fields).Log(plan.LogLevel, message)

	if plan.Event {
		eventType := corev1.EventTypeNormal
		if plan.Warning {
			eventType = corev1.EventTypeWarning
		}
		ctrl.logAppEvent(ctx, app, argo.EventInfo{Type: eventType, Reason: multihubEventReason(d.Event)}, message)
	}
}

func multihubEventReason(ev multihub.Event) string {
	switch ev {
	case multihub.EventTakeover:
		return EventReasonMultihubTakeover
	case multihub.EventLost:
		return EventReasonMultihubLost
	case multihub.EventReleaseError:
		return EventReasonMultihubReleaseError
	case multihub.EventHeld, multihub.EventSettling:
		return EventReasonMultihubOperationWaiting
	case multihub.EventFollowing:
		return EventReasonMultihubOperationTakenOver
	default:
		return EventReasonMultihubError
	}
}

// multihubMessage is the human-readable log/Event message for a decision.
// Refusals keep upstream's "Skipping auto-sync: ..." phrasing so existing
// log searches still find them.
func multihubMessage(path string, d multihub.Decision) string {
	switch d.Event {
	case multihub.EventHeld, multihub.EventSettling:
		if path == multihub.PathAutoSync {
			return fmt.Sprintf("Skipping auto-sync: %s (rechecking in %v)", d.Reason, multihubRecheckDelay(d).Round(time.Millisecond))
		}
		return "Waiting to start operation: " + d.Reason
	case multihub.EventError:
		if path == multihub.PathAutoSync {
			return "Skipping auto-sync: multihub operation lease unavailable: " + d.Reason
		}
		return "Waiting to start operation: multihub operation lease unavailable: " + d.Reason
	case multihub.EventTakeover:
		return fmt.Sprintf("multihub: operation lease %s; took it over (generation %d)", d.Reason, d.Generation)
	case multihub.EventReleased:
		return "multihub: released operation lease"
	case multihub.EventReleaseError:
		return "multihub: failed to release operation lease (it will expire): " + d.Reason
	default:
		return fmt.Sprintf("multihub: operation lease %s (generation %d)", d.Reason, d.Generation)
	}
}

func multihubRecheckDelay(d multihub.Decision) time.Duration {
	if d.RetryAfter <= 0 || d.RetryAfter > multihubMaxAutoSyncRecheck {
		return multihubMaxAutoSyncRecheck
	}
	return d.RetryAfter
}

// multihubPinRevision agrees app's compared revision with the other hubs
// (revision pin, C1). It returns the revision to use and whether it differs
// from the one compared, i.e. whether the caller must compare again.
//
// It passes the compared revision through unchanged (no pin) when
// coordination is off, the revision is empty, the app has several sources
// (not pinned yet), the source isn't git (helm/OCI), no commit-time lookup
// is configured, or the commit time
// or the pin can't be read: a hub that can't agree behaves like a single hub.
func (ctrl *ApplicationController) multihubPinRevision(ctx context.Context, app *appv1.Application, compared string) (string, bool) {
	if !ctrl.multihub.Enabled() || compared == "" || app.Spec.HasMultipleSources() || ctrl.multihubCommitTime == nil {
		return compared, false
	}
	if src := app.Spec.GetSource(); src.IsHelm() || src.IsOCI() {
		return compared, false // commit time only orders git revisions
	}
	commitTime, err := ctrl.multihubCommitTime(ctx, app, compared)
	if err != nil {
		ctrl.multihubReportPin(app, compared, multihub.PinDecision{Event: multihub.PinError}, err.Error())
		return compared, false
	}
	server, key, err := ctrl.multihubTarget(ctx, app)
	if err != nil {
		ctrl.multihubReportPin(app, compared, multihub.PinDecision{Event: multihub.PinError}, err.Error())
		return compared, false
	}
	d, err := ctrl.multihub.AgreeRevision(ctx, server, key, multihub.Candidate{Revision: compared, CommitTime: commitTime})
	if err != nil || d.Pin.Revision == "" {
		reason := "empty pin"
		if err != nil {
			reason = err.Error()
		}
		ctrl.multihubReportPin(app, compared, multihub.PinDecision{Event: multihub.PinError}, reason)
		return compared, false
	}
	ctrl.multihubReportPin(app, compared, d, "")
	if d.Pin.Revision != compared {
		return d.Pin.Revision, true
	}
	return compared, false
}

// multihubReportPin logs and counts one revision-pin decision.
func (ctrl *ApplicationController) multihubReportPin(app *appv1.Application, candidate string, d multihub.PinDecision, reason string) {
	hub := ctrl.multihub.HubID()
	if ctrl.multihub.Telemetry().Metrics {
		multihub.DecisionsTotal.WithLabelValues(hub, multihub.PathPin, string(d.Event)).Inc()
	}
	plan := ctrl.multihub.Reporter().PlanPin(app.QualifiedName(), d.Event, reason)
	fields := log.Fields{
		"multihub.hub":                hub,
		"multihub.path":               multihub.PathPin,
		"multihub.event":              string(d.Event),
		"multihub.candidate_revision": candidate,
	}
	if d.Pin.Revision != "" {
		fields["multihub.pinned_revision"] = d.Pin.Revision
		fields["multihub.pinned_by"] = d.Pin.By
	}
	if reason != "" {
		fields["multihub.reason"] = reason
	}
	var msg string
	switch d.Event {
	case multihub.PinPinned:
		msg = "multihub: pinned revision " + d.Pin.Revision
	case multihub.PinAdvanced:
		msg = "multihub: advanced the pinned revision to " + d.Pin.Revision
	case multihub.PinAdopted:
		msg = fmt.Sprintf("multihub: using pinned revision %s (pinned by %s) instead of this hub's %s", d.Pin.Revision, d.Pin.By, candidate)
	case multihub.PinKept:
		msg = "multihub: revision " + candidate + " matches the pin"
	default:
		msg = fmt.Sprintf("multihub: revision pin unavailable, using this hub's revision %s: %s", candidate, reason)
	}
	log.WithFields(applog.GetAppLogFields(app)).WithFields(fields).Log(plan.LogLevel, msg)
}

// multihubRepoCommitTime looks a git revision's commit time up through the
// repo-server (revision metadata, cached there), like the hydrator does.
func (ctrl *ApplicationController) multihubRepoCommitTime(repoClientset apiclient.Clientset) func(context.Context, *appv1.Application, string) (time.Time, error) {
	lookup := ctrl.multihubRepoCommitTimeFor(repoClientset)
	return func(ctx context.Context, app *appv1.Application, revision string) (time.Time, error) {
		return lookup(ctx, app, app.Spec.GetSource().RepoURL, revision)
	}
}

// multihubMirror records app's operation state on its Lease after a pass
// (C3), so another hub can take the operation over if this one dies.
func (ctrl *ApplicationController) multihubMirror(ctx context.Context, app *appv1.Application, generation int32, state *appv1.OperationState) {
	if !ctrl.multihub.Enabled() || state == nil {
		return
	}
	data, err := json.Marshal(state)
	if err == nil {
		var server string
		var key multihub.Key
		server, key, err = ctrl.multihubTarget(ctx, app)
		if err == nil {
			err = ctrl.multihub.MirrorOperation(ctx, server, key, generation, !state.Phase.Completed(), data)
		}
	}
	if err != nil {
		d := multihub.Decision{Event: multihub.EventMirrorError, Generation: generation, Reason: err.Error()}
		ctrl.multihubReport(ctx, app, multihub.PathOperation, d, "multihub: failed to mirror operation state (another hub taking over would restart it): "+err.Error())
	}
}

// multihubClaimOrphan takes over another hub's running operation on app once
// that hub's lease has expired (C3), and resumes it here: it sets the
// mirrored operation and operation state on this hub's Application and
// queues the operation. It reports whether app now has an operation.
func (ctrl *ApplicationController) multihubClaimOrphan(ctx context.Context, app *appv1.Application) bool {
	if !ctrl.multihub.Enabled() || app.Operation != nil {
		return false
	}
	if ok, _ := ctrl.multihubMayStart(ctx, app); !ok {
		return false
	}
	fail := func(err error) bool {
		d := multihub.Decision{Event: multihub.EventError, Reason: err.Error()}
		ctrl.multihubReport(ctx, app, multihub.PathTakeover, d, "multihub: could not take over another hub's operation: "+err.Error())
		return false
	}
	server, key, err := ctrl.multihubTarget(ctx, app)
	if err != nil {
		return fail(err)
	}
	// Checked only once there's an orphan: it reads the votes.
	mayTakeOver := func() bool {
		ok, why := ctrl.multihubMayTakeOver(ctx, app)
		if !ok {
			log.WithFields(applog.GetAppLogFields(app)).WithField("multihub.reason", why).Info("multihub: not taking over another hub's orphaned operation")
		}
		return ok
	}
	claim, err := ctrl.multihub.ClaimOrphanIf(ctx, server, key, mayTakeOver)
	if err != nil {
		return fail(err)
	}
	if claim.Event == multihub.ClaimWaiting {
		// Look again when the other hub's lease expires: if it has died by
		// then, that refresh claims the operation.
		ctrl.multihubRequeue(app, claim.RetryAfter+multihubClaimSlack)
		return false
	}
	if claim.Event != multihub.ClaimClaimed {
		return false
	}
	var state appv1.OperationState
	if err := json.Unmarshal(claim.Mirror.State, &state); err != nil {
		return fail(fmt.Errorf("decode operation mirrored by %s: %w", claim.Mirror.Hub, err))
	}
	op := state.Operation.DeepCopy()
	op.Info = append(op.Info, &appv1.Info{Name: "multihub", Value: "taken over from " + claim.Mirror.Hub})
	state.Operation = *op
	// A JSON patch "add" replaces each value whole. A merge patch would keep
	// fields the mirror leaves out (e.g. finishedAt of this hub's previous
	// operation, which on a Running operation means "retry pending").
	patch, err := json.Marshal([]map[string]any{
		{"op": "add", "path": "/operation", "value": op},
		{"op": "add", "path": "/status/operationState", "value": state},
	})
	if err != nil {
		return fail(err)
	}
	if _, err := ctrl.PatchAppWithWriteBack(ctx, app.Name, app.Namespace, types.JSONPatchType, patch, metav1.PatchOptions{}); err != nil {
		// Give the claim back, or the mirror would name this hub, which never
		// claims its own operations, and the operation would be stranded.
		if rerr := ctrl.multihub.ReturnClaim(ctx, server, key, claim); rerr != nil {
			err = fmt.Errorf("%w (and giving the claim back failed: %v)", err, rerr)
		}
		return fail(fmt.Errorf("set operation taken over from %s: %w", claim.Mirror.Hub, err))
	}
	app.Operation = op
	app.Status.OperationState = &state
	ctrl.appOperationQueue.Add(ctrl.toAppKey(app.QualifiedName()))

	d := multihub.Decision{Event: multihub.EventTakeover, Holder: claim.Mirror.Hub, Generation: claim.Generation, Reason: "lease held by " + claim.Mirror.Hub + " expired"}
	ctrl.multihubReport(ctx, app, multihub.PathTakeover, d, fmt.Sprintf(
		"multihub: took over the running operation from %s (its lease expired); resuming it from %q, started %s (generation %d)",
		claim.Mirror.Hub, state.Message, state.StartedAt.UTC().Format(time.RFC3339), claim.Generation))
	return true
}

// multihubTakenOver reports whether app's in-progress operation was taken
// over by another hub (C3): the mirror on the Lease is the same operation
// (same startedAt), recorded by another hub. It returns that hub's state.
func (ctrl *ApplicationController) multihubTakenOver(ctx context.Context, app *appv1.Application) (*appv1.OperationState, string, bool) {
	ours := app.Status.OperationState
	if !ctrl.multihub.Enabled() || ours == nil {
		return nil, "", false
	}
	server, key, err := ctrl.multihubTarget(ctx, app)
	if err != nil {
		return nil, "", false
	}
	m, ok, err := ctrl.multihub.CurrentOperation(ctx, server, key)
	if err != nil || !ok || m.Hub == ctrl.multihub.HubID() {
		return nil, "", false
	}
	var theirs appv1.OperationState
	if err := json.Unmarshal(m.State, &theirs); err != nil || !theirs.StartedAt.Equal(&ours.StartedAt) {
		return nil, "", false
	}
	return &theirs, m.Hub, true
}

func (ctrl *ApplicationController) multihubRequeue(app *appv1.Application, after time.Duration) {
	if ctrl.multihubRequeueRefresh != nil {
		ctrl.multihubRequeueRefresh(app, after)
		return
	}
	ctrl.requestAppRefresh(app.QualifiedName(), CompareWithRecent.Pointer(), &after)
}

// multihubShowState writes another hub's operation state onto app as-is
// (C3 follow). Unlike setOperationState it doesn't stamp finishedAt: the
// operation finished when the other hub says it did. A completed state
// also clears app's operation.
func (ctrl *ApplicationController) multihubShowState(ctx context.Context, app *appv1.Application, state *appv1.OperationState) {
	ops := []map[string]any{{"op": "add", "path": "/status/operationState", "value": state}}
	if state.Phase.Completed() && app.Operation != nil {
		ops = append(ops, map[string]any{"op": "remove", "path": "/operation"})
	}
	patch, err := json.Marshal(ops)
	if err == nil {
		_, err = ctrl.PatchAppWithWriteBack(ctx, app.Name, app.Namespace, types.JSONPatchType, patch, metav1.PatchOptions{})
	}
	if err != nil {
		log.WithFields(applog.GetAppLogFields(app)).WithError(err).Warn("multihub: failed to show the operation state of the hub that took it over")
		return
	}
	app.Status.OperationState = state
	if state.Phase.Completed() {
		app.Operation = nil
	}
}

// multihubApplyOverride records or clears the C5 override for a new,
// coordinated operation: a user's sync to a specific revision (e.g. a
// rollback) records one, so every hub's auto-sync stands down; a user's
// sync to the app's targetRevision clears it. Automated and partial syncs
// leave it alone.
func (ctrl *ApplicationController) multihubApplyOverride(ctx context.Context, app *appv1.Application, op *appv1.Operation) error {
	if !ctrl.multihub.Enabled() || op == nil || op.Sync == nil || op.InitiatedBy.Automated ||
		op.Sync.DryRun || len(op.Sync.Resources) > 0 {
		return nil
	}
	server, key, err := ctrl.multihubTarget(ctx, app)
	if err != nil {
		return fmt.Errorf("multihub: could not record the override: %w", err)
	}
	who := op.InitiatedBy.Username
	if who == "" {
		who = "unknown user"
	}
	rev, toTarget := multihubOperationRevision(app, op.Sync, ctrl.multihubPinnedRevisions(ctx, server, key, app))
	target := multihubTargetRevision(app)
	if toTarget {
		removed, ok, err := ctrl.multihub.ClearOverride(ctx, server, key)
		if err != nil {
			// Not fatal: auto-sync stays paused until the next clear.
			d := multihub.Decision{Event: multihub.EventError, Reason: err.Error()}
			ctrl.multihubReport(ctx, app, multihub.PathOverride, d, "multihub: could not clear the override: "+err.Error())
			return nil
		}
		if ok {
			ctrl.multihubReportOverride(ctx, app, multihub.EventOverrideCleared, removed, fmt.Sprintf(
				"multihub: override to %s (%s, set by %s) cleared by a sync to %s by %s; automated syncs resume on every hub",
				removed.Revision, removed.Reason, removed.By, orHEAD(target), who))
		}
		return nil
	}
	o, err := ctrl.multihub.SetOverride(ctx, server, key, rev, fmt.Sprintf("sync to %s by %s", rev, who))
	if err != nil {
		return fmt.Errorf("multihub: could not record the override for this sync to %s, so other hubs would revert it: %w", rev, err)
	}
	ctrl.multihubReportOverride(ctx, app, multihub.EventOverrideSet, o, fmt.Sprintf(
		"multihub: override to %s recorded (%s); automated syncs are paused on every hub until a sync to %s, or until auto-sync is turned back on",
		o.Revision, o.Reason, orHEAD(target)))
	if app.Spec.SyncPolicy == nil || !app.Spec.SyncPolicy.IsAutomatedSyncEnabled() {
		// Listed at once, so turning auto-sync back on here clears it even
		// before this hub's Lease cache sees the hold.
		if _, err := ctrl.multihub.NoteAutoSyncOff(ctx, server, key); err != nil {
			d := multihub.Decision{Event: multihub.EventError, Reason: err.Error()}
			ctrl.multihubReport(ctx, app, multihub.PathOverride, d, "multihub: could not note that auto-sync is off: "+err.Error())
		}
	}
	return nil
}

// multihubNoteAutoSyncOff lists this hub on the app's hold, if there is one,
// as having seen auto-sync off (C5): this hub seeing it on again then means
// it was turned back on, which clears the hold. Read from the Lease cache:
// with no cache yet, it's noted on a later refresh.
func (ctrl *ApplicationController) multihubNoteAutoSyncOff(ctx context.Context, app *appv1.Application) {
	if !ctrl.multihub.Enabled() {
		return
	}
	server, key, err := ctrl.multihubTarget(ctx, app)
	if err != nil {
		return
	}
	v, ok := ctrl.multihub.Cached(server, key)
	if !ok || !v.HasOverride || slices.Contains(v.Override.AutoSyncOff, ctrl.multihub.HubID()) {
		return
	}
	added, err := ctrl.multihub.NoteAutoSyncOff(ctx, server, key)
	if err != nil {
		d := multihub.Decision{Event: multihub.EventError, Reason: err.Error()}
		ctrl.multihubReport(ctx, app, multihub.PathOverride, d, "multihub: could not note that auto-sync is off: "+err.Error())
		return
	}
	if added {
		log.WithFields(applog.GetAppLogFields(app)).WithFields(log.Fields{
			"multihub.hub":               ctrl.multihub.HubID(),
			"multihub.path":              multihub.PathOverride,
			"multihub.override_revision": v.Override.Revision,
		}).Infof("multihub: auto-sync is off here while the override to %s is in place; turning it back on resumes automated syncs", v.Override.Revision)
	}
}

func orHEAD(rev string) string {
	if rev == "" {
		return "HEAD"
	}
	return rev
}

// multihubReportOverride logs, counts and (by policy) raises an Event for an
// override change.
func (ctrl *ApplicationController) multihubReportOverride(ctx context.Context, app *appv1.Application, ev multihub.Event, o multihub.Override, message string) {
	hub := ctrl.multihub.HubID()
	if ctrl.multihub.Telemetry().Metrics {
		multihub.DecisionsTotal.WithLabelValues(hub, multihub.PathOverride, string(ev)).Inc()
	}
	plan := ctrl.multihub.Reporter().Plan(app.QualifiedName(), multihub.PathOverride, ev, o.By, o.Reason)
	log.WithFields(applog.GetAppLogFields(app)).WithFields(log.Fields{
		"multihub.hub":               hub,
		"multihub.path":              multihub.PathOverride,
		"multihub.event":             string(ev),
		"multihub.override_revision": o.Revision,
		"multihub.override_by":       o.By,
		"multihub.reason":            o.Reason,
	}).Log(plan.LogLevel, message)
	if plan.Event {
		reason := EventReasonMultihubOverrideSet
		switch ev {
		case multihub.EventOverrideCleared:
			reason = EventReasonMultihubOverrideCleared
		case multihub.EventOverridden:
			reason = EventReasonMultihubAutoSyncPaused
		}
		ctrl.logAppEvent(ctx, app, argo.EventInfo{Type: corev1.EventTypeNormal, Reason: reason}, message)
	}
}

// multihubOverridden reports whether an override (C5) means this hub's
// auto-sync must stand down, and says so (info when it changes). If the
// override can't be read, auto-sync also stands down: the same destination
// would refuse the operation lease anyway.
func (ctrl *ApplicationController) multihubOverridden(ctx context.Context, app *appv1.Application) bool {
	if !ctrl.multihub.Enabled() {
		return false
	}
	server, key, err := ctrl.multihubTarget(ctx, app)
	var o multihub.Override
	var ok bool
	if err == nil {
		o, ok, err = ctrl.multihub.CurrentOverride(ctx, server, key)
	}
	if err != nil {
		d := multihub.Decision{Event: multihub.EventError, Reason: err.Error()}
		ctrl.multihubReport(ctx, app, multihub.PathAutoSync, d, "Skipping auto-sync: multihub override unavailable: "+err.Error())
		return true
	}
	if !ok {
		return false
	}
	if hub := ctrl.multihub.HubID(); slices.Contains(o.AutoSyncOff, hub) {
		// This hub saw auto-sync off while the hold existed, and sees it on
		// now: it was turned back on, so the app is ready to sync again.
		removed, found, err := ctrl.multihub.ClearOverride(ctx, server, key)
		if err != nil {
			d := multihub.Decision{Event: multihub.EventError, Reason: err.Error()}
			ctrl.multihubReport(ctx, app, multihub.PathAutoSync, d, "Skipping auto-sync: could not clear the multihub override: "+err.Error())
			return true
		}
		if found {
			ctrl.multihubReportOverride(ctx, app, multihub.EventOverrideCleared, removed, fmt.Sprintf(
				"multihub: override to %s (%s, set by %s) cleared: auto-sync was turned back on (seen by %s); automated syncs resume on every hub",
				removed.Revision, removed.Reason, removed.By, hub))
		}
		return false
	}
	ctrl.multihubReportOverride(ctx, app, multihub.EventOverridden, o, fmt.Sprintf(
		"Skipping auto-sync: override to %s in place (%s, recorded by %s); sync to %s on any hub, or turn auto-sync off and on again, to resume automated syncs",
		o.Revision, o.Reason, o.By, orHEAD(multihubTargetRevision(app))))
	return true
}

// multihubSharedResult is what a hub publishes after a full refresh (C7):
// everything another hub needs to show the same status without comparing.
type multihubSharedResult struct {
	Sync               appv1.SyncStatus              `json:"sync"`
	Health             appv1.AppHealthStatus         `json:"health"`
	Resources          []appv1.ResourceStatus        `json:"resources,omitempty"`
	SourceType         appv1.ApplicationSourceType   `json:"sourceType,omitempty"`
	SourceTypes        []appv1.ApplicationSourceType `json:"sourceTypes,omitempty"`
	HasPreDeleteHooks  bool                          `json:"hasPreDeleteHooks,omitempty"`
	HasPostDeleteHooks bool                          `json:"hasPostDeleteHooks,omitempty"`
}

// multihubFingerprint hashes the parts of app's definition that decide what
// gets deployed (C7/C9), with the destination resolved to server. Auto-sync
// settings, labels and annotations are left out: they may differ per hub.
func multihubFingerprint(app *appv1.Application, server string) string {
	raw, _ := json.Marshal(multihubDefinitionOf(app, server))
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// multihubDefinitionOf is what the fingerprint covers: what to deploy and
// where (not the sync policy's automation, nor annotations such as pause).
func multihubDefinitionOf(app *appv1.Application, server string) any {
	var syncOptions appv1.SyncOptions
	var managedNS *appv1.ManagedNamespaceMetadata
	if p := app.Spec.SyncPolicy; p != nil {
		syncOptions, managedNS = p.SyncOptions, p.ManagedNamespaceMetadata
	}
	return struct {
		Source            *appv1.ApplicationSource          `json:"source,omitempty"`
		Sources           appv1.ApplicationSources          `json:"sources,omitempty"`
		Server            string                            `json:"server"`
		Namespace         string                            `json:"namespace"`
		Project           string                            `json:"project"`
		SyncOptions       appv1.SyncOptions                 `json:"syncOptions,omitempty"`
		ManagedNamespace  *appv1.ManagedNamespaceMetadata   `json:"managedNamespaceMetadata,omitempty"`
		IgnoreDifferences []appv1.ResourceIgnoreDifferences `json:"ignoreDifferences,omitempty"`
	}{app.Spec.Source, app.Spec.Sources, server, app.Spec.Destination.Namespace, app.Spec.Project, syncOptions, managedNS, app.Spec.IgnoreDifferences}
}

// multihubShareable: C7 shares refreshes only where C1 can pin a revision
// (single-source git apps), since a shared result is only valid at the
// agreed revision.
func (ctrl *ApplicationController) multihubShareable(app *appv1.Application) bool {
	if !ctrl.multihub.Enabled() {
		return false
	}
	for _, src := range app.Spec.GetSources() {
		if src.IsHelm() || src.IsOCI() {
			return false
		}
	}
	return len(app.Spec.GetSources()) > 0
}

// multihubSharedRevision is the revision a shared refresh is recorded at:
// the single source's, or a multi-source app's revisions joined in order
// ("" if any is unknown).
func multihubSharedRevision(app *appv1.Application, sync appv1.SyncStatus) string {
	if !app.Spec.HasMultipleSources() {
		return sync.Revision
	}
	if len(sync.Revisions) != len(app.Spec.Sources) || slices.Contains(sync.Revisions, "") {
		return ""
	}
	return strings.Join(sync.Revisions, ",")
}

// multihubPublishRefresh publishes this hub's full refresh of app (C7).
// Failures are logged at debug: the other hub then simply refreshes itself.
func (ctrl *ApplicationController) multihubPublishRefresh(ctx context.Context, app *appv1.Application, result multihubSharedResult) {
	revision := multihubSharedRevision(app, result.Sync)
	if !ctrl.multihubShareable(app) || revision == "" {
		return
	}
	if ok, _ := ctrl.multihubMayStart(ctx, app); !ok {
		return
	}
	server, key, err := ctrl.multihubTarget(ctx, app)
	if err == nil {
		var raw []byte
		if raw, err = json.Marshal(result); err == nil {
			_, err = ctrl.multihub.PublishRefresh(ctx, server, key, revision, multihubFingerprint(app, server), raw)
		}
	}
	if err != nil {
		log.WithFields(applog.GetAppLogFields(app)).WithError(err).Debug("multihub: failed to publish refresh")
	}
}

func multihubHasErrorCondition(app *appv1.Application) bool {
	for i := range app.Status.Conditions {
		if app.Status.Conditions[i].IsError() {
			return true
		}
	}
	return false
}

// multihubSkipRefresh applies another hub's fresh, published refresh of app
// instead of comparing (C7). It reports whether it did; if not, the caller
// refreshes normally.
func (ctrl *ApplicationController) multihubSkipRefresh(ctx context.Context, app *appv1.Application) bool {
	if !ctrl.multihub.ShareRefresh() || !ctrl.multihubShareable(app) || !ctrl.multihubPeriodicRefreshOnly(app) {
		return false
	}
	server, key, err := ctrl.multihubTarget(ctx, app)
	if err != nil {
		return false
	}
	view, ok := ctrl.multihub.Cached(server, key)
	rec := view.Refresh
	pinned, hasPin := view.Pin.Revision, view.HasPin
	if app.Spec.HasMultipleSources() {
		hasPin = view.HasPins && len(view.Pins) == len(app.Spec.Sources)
		revs := make([]string, len(view.Pins))
		for i, p := range view.Pins {
			revs[i] = p.Revision
		}
		pinned = strings.Join(revs, ",")
	}
	// C7b: with a live hub list naming other hubs too, the app's preferred
	// hub for this period refreshes; the others accept a result up to 1.5
	// periods old. A list of just this hub says nothing about the others
	// (no records yet, or heartbeats failing): plain C7 then.
	period := ctrl.refreshPeriod()
	freshness := period
	if live, known := ctrl.multihubLiveHubs(ctx, server); known && len(live) > 1 && period > 0 {
		pick := ctrl.multihubPreferred
		if pick == nil {
			pick = multihub.PreferredHub
		}
		if pick(app.QualifiedName(), time.Now().Unix()/int64(period.Seconds()), live) == ctrl.multihub.HubID() {
			return false
		}
		freshness = period + period/2
	}
	if !ok || !view.HasRefresh || !hasPin ||
		rec.By == ctrl.multihub.HubID() ||
		time.Since(rec.At) >= freshness ||
		rec.Revision != pinned ||
		rec.Fingerprint != multihubFingerprint(app, server) {
		return false
	}
	raw, err := ctrl.multihub.FetchResult(ctx, server, key, rec.ResultHash)
	if err != nil {
		return false
	}
	var res multihubSharedResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return false
	}
	// Delete-hook finalizers follow the comparison; let a local refresh
	// handle any change to them.
	if res.HasPreDeleteHooks != app.HasPreDeleteFinalizer() || res.HasPostDeleteHooks != app.HasPostDeleteFinalizer() {
		return false
	}
	app.Status.Sync = res.Sync
	app.Status.Health = res.Health
	app.Status.Resources = res.Resources
	app.Status.SourceType = res.SourceType
	app.Status.SourceTypes = res.SourceTypes
	app.Status.ControllerNamespace = ctrl.namespace
	// The resource tree comes from this hub's own live watch of the spoke:
	// rebuild it, as upstream's status-only refresh does.
	if destCluster, err := argo.GetDestinationCluster(ctx, app.Spec.Destination, ctrl.db); err == nil {
		managed := make([]*appv1.ResourceDiff, 0)
		instance := app.InstanceName(ctrl.namespace)
		if err := ctrl.cache.GetAppManagedResources(instance, &managed); err == nil {
			if tree, err := ctrl.getResourceTree(destCluster, app, managed); err == nil {
				app.Status.Summary = tree.GetSummary(app)
				_ = ctrl.cache.SetAppResourcesTree(instance, tree)
			}
		}
	}
	now := metav1.Now()
	ctrl.noteReconciled(app.QualifiedName(), now.Time)
	app.Status.ReconciledAt = &now
	if ctrl.multihub.Telemetry().Metrics {
		multihub.DecisionsTotal.WithLabelValues(ctrl.multihub.HubID(), multihub.PathRefresh, string(multihub.EventShared)).Inc()
	}
	log.WithFields(applog.GetAppLogFields(app)).WithFields(log.Fields{
		"multihub.hub":      ctrl.multihub.HubID(),
		"multihub.path":     multihub.PathRefresh,
		"multihub.event":    string(multihub.EventShared),
		"multihub.holder":   rec.By,
		"multihub.revision": rec.Revision,
	}).Debugf("multihub: periodic refresh skipped; using %s's refresh from %s ago", rec.By, time.Since(rec.At).Round(time.Second))
	return true
}

// multihubPeriodicRefreshOnly reports whether app is due only because its
// periodic (soft) refresh period ran out: no user or controller request, no
// spec change, no hard refresh. Only those refreshes are shared (C7).
func (ctrl *ApplicationController) multihubPeriodicRefreshOnly(app *appv1.Application) bool {
	if _, ok := app.IsRefreshRequested(); ok {
		return false
	}
	if !currentSourceEqualsSyncedSource(app) {
		return false
	}
	soft, hard := comparisonExpiry(ctrl.statusWithEffectiveReconciledAt(app), ctrl.refreshPeriod(), ctrl.statusHardRefreshTimeout)
	if !soft || hard {
		return false
	}
	// Peek, don't consume: a pending controller request (e.g. a resource
	// changed) must still be refreshed locally.
	ctrl.refreshRequestedAppsMutex.Lock()
	_, pending := ctrl.refreshRequestedApps[app.QualifiedName()]
	ctrl.refreshRequestedAppsMutex.Unlock()
	return !pending
}

// refreshPeriod is the periodic refresh period in force now. With multihub
// on, it follows argocd-cm's timeout.reconciliation live, so one change to
// that key (e.g. from Git) changes every hub without a restart. Otherwise,
// or if the key is missing or invalid, it's the value the controller
// started with.
func (ctrl *ApplicationController) refreshPeriod() time.Duration {
	if !ctrl.multihub.Enabled() {
		return ctrl.statusRefreshTimeout
	}
	if m, ok := ctrl.multihubMembership.Current(); ok && m.RefreshPeriod > 0 {
		return m.RefreshPeriod
	}
	cm, err := ctrl.settingsMgr.GetConfigMapByName(common.ArgoCDConfigMapName)
	if err != nil {
		return ctrl.statusRefreshTimeout
	}
	d, err := time.ParseDuration(cm.Data[multihubRefreshPeriodKey])
	if err != nil || d < 0 {
		return ctrl.statusRefreshTimeout
	}
	return d
}

// multihubRefreshPeriodKey is the argocd-cm key upstream reads once at
// startup (as ARGOCD_RECONCILIATION_TIMEOUT); multihub reads it live.
const multihubRefreshPeriodKey = "timeout.reconciliation"

// multihubResyncLoop re-checks every app once per refresh period, with the
// period re-read each time, so lowering timeout.reconciliation live takes
// effect (the app informer's own resync period is fixed at startup). Each
// app is queued as upstream's informer resync queues it; apps not due are
// dismissed by the usual expiry check.
func (ctrl *ApplicationController) multihubResyncLoop(ctx context.Context) {
	wait := ctrl.multihubWait
	if wait == nil {
		wait = func(ctx context.Context, d time.Duration) bool {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return false
			case <-t.C:
				return true
			}
		}
	}
	for {
		d := ctrl.refreshPeriod()
		if d <= 0 {
			d = time.Minute // periodic refresh disabled: just look again later
		}
		if !wait(ctx, d) {
			return
		}
		if ctrl.refreshPeriod() <= 0 {
			continue
		}
		for _, obj := range ctrl.appInformer.GetIndexer().List() {
			app, ok := obj.(*appv1.Application)
			if !ok {
				continue
			}
			var delay *time.Duration
			if ctrl.statusRefreshJitter > 0 {
				j := time.Duration(float64(ctrl.statusRefreshJitter) * rand.Float64())
				delay = &j
			}
			ctrl.requestAppRefresh(app.QualifiedName(), nil, delay)
		}
	}
}

// MultihubWatchMembership starts following the HubMembership in the
// controller's namespace (C8/C9 groundwork). Called by the command with a
// dynamic client; a no-op when multihub is off.
func (ctrl *ApplicationController) MultihubWatchMembership(client dynamic.Interface) {
	if !ctrl.multihub.Enabled() || client == nil {
		return
	}
	ctrl.multihubMembership = multihub.NewMembershipWatcher(client, ctrl.namespace)
	ctrl.multihubDynamic = client
}

type multihubOwn struct {
	state  multihub.MemberState
	member bool
}

// multihubSelfServer is how a hub registers its own cluster.
const multihubSelfServer = "https://kubernetes.default.svc"

// multihubOwnState is this hub's state under the declared membership.
// declared is false when no HubMembership exists: today's behavior, every
// hub acts. member is false when this hub matches no entry. A membership
// that can't be resolved for this hub (conflicting selectors) keeps the
// state it had before, or watching if it never had one.
func (ctrl *ApplicationController) multihubOwnState(ctx context.Context) (state multihub.MemberState, member, declared bool) {
	m, ok := ctrl.multihubMembership.Current()
	if !ok {
		return multihub.StateActive, true, false
	}
	st, member, err := m.StateOf(ctrl.multihub.HubID(), ctrl.multihubSelfLabels(ctx))
	ctrl.multihubOwnMu.Lock()
	defer ctrl.multihubOwnMu.Unlock()
	if err != nil {
		log.WithError(err).Warn("multihub: can't resolve this hub's membership; keeping its previous state")
		if ctrl.multihubLastOwn != nil {
			return ctrl.multihubLastOwn.state, ctrl.multihubLastOwn.member, true
		}
		return multihub.StateWatching, true, true
	}
	ctrl.multihubLastOwn = &multihubOwn{state: st, member: member}
	return st, member, true
}

// multihubHeartbeatInterval is how often a hub refreshes its hub records.
const multihubHeartbeatInterval = 30 * time.Second

// multihubHeartbeat publishes this hub's record (id, self-registration
// labels, now) on every cluster it manages. Every multihub hub publishes,
// member or not: selectors can only match labels a hub has published.
func (ctrl *ApplicationController) multihubHeartbeat(ctx context.Context) {
	if !ctrl.multihub.Enabled() {
		return
	}
	lbls := ctrl.multihubSelfLabels(ctx)
	clusters, err := ctrl.db.ListClusters(ctx)
	if err != nil {
		log.WithError(err).Debug("multihub: heartbeat: can't list clusters")
		return
	}
	var published []string
	for _, c := range clusters.Items {
		if err := ctrl.multihub.PublishHubRecord(ctx, c.Server, lbls); err != nil {
			log.WithError(err).WithField("server", c.Server).Debug("multihub: heartbeat: can't publish hub record")
			continue
		}
		published = append(published, c.Server)
	}
	ctrl.multihubWriteMembershipStatus(ctx, published)
}

// multihubWriteMembershipStatus writes this hub's view of the hub group to
// the status of its own copy of the HubMembership, when it changed.
// published: the destinations this heartbeat just published on.
func (ctrl *ApplicationController) multihubWriteMembershipStatus(ctx context.Context, published []string) {
	m, declared := ctrl.multihubMembership.Current()
	if ctrl.multihubDynamic == nil || !declared {
		return
	}
	res := ctrl.multihubDynamic.Resource(multihub.HubMembershipGVR).Namespace(ctrl.namespace)
	obj, err := res.Get(ctx, multihub.HubMembershipName, metav1.GetOptions{})
	if err != nil {
		log.WithError(err).Debug("multihub: can't read the HubMembership to write its status")
		return
	}
	var prev *multihub.MembershipStatus
	if raw, ok := obj.Object["status"]; ok {
		if b, err := json.Marshal(raw); err == nil {
			var p multihub.MembershipStatus
			if json.Unmarshal(b, &p) == nil {
				prev = &p
			}
		}
	}

	now := time.Now()
	self := ctrl.multihub.HubID()
	lbls := ctrl.multihubSelfLabels(ctx)
	spokes := map[string][]multihub.HubRecord{}
	shared := 0
	for _, server := range published {
		if server == multihubSelfServer {
			continue // this hub's own cluster: membership governs shared work
		}
		shared++
		records, ok := ctrl.multihub.HubRecords(server)
		if !ok {
			continue
		}
		// This hub just published here: live, even if the cache lags.
		found := false
		for i := range records {
			if records[i].ID == self {
				records[i].LastSeen, found = now, true
			}
		}
		if !found {
			records = append(records, multihub.HubRecord{ID: self, Labels: lbls, LastSeen: now})
		}
		spokes[server] = records
	}
	if shared > 0 && len(spokes) == 0 {
		return // no Lease cache ready yet (e.g. just started): no view to report
	}
	state, member, _ := ctrl.multihubOwnState(ctx)
	status := multihub.BuildMembershipStatus(multihub.StatusInput{
		HubID: self, State: state, Member: member,
		Membership: m, Rejected: ctrl.multihubMembership.LastError(),
		Generation: obj.GetGeneration(),
		Spokes:     spokes, Now: now, LiveWindow: multihubLiveWindow,
	}, prev)

	// Compare both through the typed form, as JSON: empty and absent lists
	// are the same, and so are the API server's int64 numbers and JSON's
	// float64 ones.
	b, err := json.Marshal(status)
	if err != nil {
		return
	}
	var normalized multihub.MembershipStatus
	if err := json.Unmarshal(b, &normalized); err != nil {
		return
	}
	if prev != nil && reflect.DeepEqual(*prev, normalized) {
		return
	}
	var next map[string]any
	if err := json.Unmarshal(b, &next); err != nil {
		return
	}
	obj.Object["status"] = next
	if _, err := res.UpdateStatus(ctx, obj, metav1.UpdateOptions{}); err != nil {
		log.WithError(err).Debug("multihub: can't write the HubMembership status")
		return
	}
	log.WithFields(log.Fields{
		"multihub.hub":    self,
		"multihub.state":  status.Hub.State,
		"multihub.active": status.ActiveMembers,
		"multihub.quorum": status.Quorum,
		"multihub.views":  len(status.Views),
	}).Info("multihub: HubMembership status updated")
}

// multihubSelfLabels are the labels on this hub's own cluster
// self-registration, without Argo's bookkeeping label.
func (ctrl *ApplicationController) multihubSelfLabels(ctx context.Context) map[string]string {
	self, err := ctrl.db.GetCluster(ctx, multihubSelfServer)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for k, v := range self.Labels {
		if k != common.LabelKeySecretType {
			out[k] = v
		}
	}
	return out
}

// multihubHeartbeatLoop runs multihubHeartbeat every interval until ctx ends.
func (ctrl *ApplicationController) multihubHeartbeatLoop(ctx context.Context) {
	wait := ctrl.multihubWait
	if wait == nil {
		wait = multihubTimerWait
	}
	for {
		ctrl.multihubHeartbeat(ctx)
		if !wait(ctx, multihubHeartbeatInterval) {
			return
		}
	}
}

func multihubTimerWait(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// multihubMayStart reports whether this hub may start new work (syncs,
// takeovers, publishing shared refreshes) for shared apps, and if not, why.
// Only active members (or any hub, when no membership is declared) may.
func (ctrl *ApplicationController) multihubMayStart(ctx context.Context, app *appv1.Application) (bool, string) {
	if !ctrl.multihub.Enabled() {
		return true, ""
	}
	// Apps that deploy into this hub's own cluster (its root app, its own
	// configuration) are its own business: membership governs shared work.
	// Gating them would also stop a watching hub from receiving the Git
	// change that makes it active again.
	if app != nil {
		if dest, err := argo.GetDestinationCluster(ctx, app.Spec.Destination, ctrl.db); err == nil && dest.Server == multihubSelfServer {
			return true, ""
		}
	}
	st, member, declared := ctrl.multihubOwnState(ctx)
	switch {
	case !declared:
		return true, ""
	case !member:
		return false, fmt.Sprintf("hub %s is not a member of the hub group (HubMembership %s/%s); it starts no syncs", ctrl.multihub.HubID(), ctrl.namespace, multihub.HubMembershipName)
	case st == multihub.StateWatching:
		return false, fmt.Sprintf("hub %s is watching (HubMembership %s/%s); syncs run on the active hubs", ctrl.multihub.HubID(), ctrl.namespace, multihub.HubMembershipName)
	}
	return true, ""
}

// multihubPinRevisions agrees a multi-source app's compared revisions (one
// per source, ref sources included) with the other hubs (C1, per source).
// It returns the revisions to use and whether they differ from the ones
// compared, i.e. whether the caller must compare again. It passes them
// through when coordination is off, the app isn't multi-source, a source
// isn't git, or the pins can't be agreed (behave like a single hub).
func (ctrl *ApplicationController) multihubPinRevisions(ctx context.Context, app *appv1.Application, compared []string) ([]string, bool) {
	sources := app.Spec.GetSources()
	if !ctrl.multihub.Enabled() || !app.Spec.HasMultipleSources() || ctrl.multihubSourceCommitTime == nil || len(compared) != len(sources) {
		return compared, false
	}
	cands := make([]multihub.Candidate, len(sources))
	for i, src := range sources {
		if src.IsHelm() || src.IsOCI() || compared[i] == "" {
			return compared, false // commit time only orders git revisions
		}
		at, err := ctrl.multihubSourceCommitTime(ctx, app, src.RepoURL, compared[i])
		if err != nil {
			ctrl.multihubReportPin(app, compared[i], multihub.PinDecision{Event: multihub.PinError}, err.Error())
			return compared, false
		}
		cands[i] = multihub.Candidate{Revision: compared[i], CommitTime: at}
	}
	server, key, err := ctrl.multihubTarget(ctx, app)
	if err != nil {
		ctrl.multihubReportPin(app, strings.Join(compared, ","), multihub.PinDecision{Event: multihub.PinError}, err.Error())
		return compared, false
	}
	d, err := ctrl.multihub.AgreeRevisions(ctx, server, key, cands)
	if err != nil || len(d.Pins) != len(compared) {
		reason := "pins don't match the sources"
		if err != nil {
			reason = err.Error()
		}
		ctrl.multihubReportPin(app, strings.Join(compared, ","), multihub.PinDecision{Event: multihub.PinError}, reason)
		return compared, false
	}
	pinned := make([]string, len(d.Pins))
	for i, p := range d.Pins {
		pinned[i] = p.Revision
	}
	ctrl.multihubReportPin(app, strings.Join(compared, ","), multihub.PinDecision{Event: d.Event, Pin: multihub.Pin{Revision: strings.Join(pinned, ","), By: d.Pins[0].By}}, "")
	if !slices.Equal(pinned, compared) {
		return pinned, true
	}
	return compared, false
}

// multihubRepoCommitTimeFor looks up a revision's commit time in the repo
// repoURL (any source of app).
func (ctrl *ApplicationController) multihubRepoCommitTimeFor(repoClientset apiclient.Clientset) func(context.Context, *appv1.Application, string, string) (time.Time, error) {
	return func(ctx context.Context, app *appv1.Application, repoURL, revision string) (time.Time, error) {
		repo, err := ctrl.db.GetRepository(ctx, repoURL, app.Spec.Project)
		if err != nil {
			return time.Time{}, fmt.Errorf("multihub: repository %q: %w", repoURL, err)
		}
		closer, client, err := repoClientset.NewRepoServerClient()
		if err != nil {
			return time.Time{}, fmt.Errorf("multihub: repo-server client: %w", err)
		}
		defer utilio.Close(closer)
		md, err := client.GetRevisionMetadata(ctx, &apiclient.RepoServerRevisionMetadataRequest{Repo: repo, Revision: revision})
		if err != nil {
			return time.Time{}, fmt.Errorf("multihub: revision metadata for %s: %w", revision, err)
		}
		if md == nil || md.Date == nil || md.Date.IsZero() {
			return time.Time{}, fmt.Errorf("multihub: revision %s has no commit date", revision)
		}
		return md.Date.Time, nil
	}
}

// multihubOperationRevision is what a sync operation syncs to (multi-source:
// the per-source revisions joined), and whether that is each source's own
// targetRevision (no revision, the targetRevision, HEAD for an empty one, or
// the commit pinned for it: pinned holds one per source, or nil).
func multihubOperationRevision(app *appv1.Application, sync *appv1.SyncOperation, pinned []string) (string, bool) {
	pinnedAt := func(i int) string {
		if i < len(pinned) {
			return pinned[i]
		}
		return ""
	}
	toTarget := func(rev, target, pin string) bool {
		return rev == "" || rev == target || (target == "" && rev == "HEAD") || multihubSameCommit(rev, pin)
	}
	if !app.Spec.HasMultipleSources() {
		return sync.Revision, toTarget(sync.Revision, app.Spec.GetSource().TargetRevision, pinnedAt(0))
	}
	if len(sync.Revisions) == 0 {
		return "", true
	}
	all := true
	for i, src := range app.Spec.Sources {
		r := ""
		if i < len(sync.Revisions) {
			r = sync.Revisions[i]
		}
		if !toTarget(r, src.TargetRevision, pinnedAt(i)) {
			all = false
		}
	}
	return strings.Join(sync.Revisions, ","), all
}

// multihubSameCommit reports whether rev names the commit sha: the whole
// SHA in any case, or a prefix of at least 7 hex digits (as git shortens
// them). An empty sha matches nothing.
func multihubSameCommit(rev, sha string) bool {
	rev, sha = strings.ToLower(rev), strings.ToLower(sha)
	if sha == "" || len(rev) < 7 || !strings.HasPrefix(sha, rev) {
		return false
	}
	for _, c := range rev {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

// multihubPinnedRevisions are the commits every hub agreed on for the app's
// targetRevision(s) (C1), one per source, or nil if there are none or they
// can't be read. Then a sync to a SHA is told apart from the branch by name
// only, which errs towards recording a hold.
func (ctrl *ApplicationController) multihubPinnedRevisions(ctx context.Context, server string, key multihub.Key, app *appv1.Application) []string {
	if app.Spec.HasMultipleSources() {
		pins, ok, err := ctrl.multihub.CurrentPins(ctx, server, key)
		if err != nil || !ok {
			return nil
		}
		out := make([]string, len(pins))
		for i, p := range pins {
			out[i] = p.Revision
		}
		return out
	}
	p, ok, err := ctrl.multihub.CurrentPin(ctx, server, key)
	if err != nil || !ok {
		return nil
	}
	return []string{p.Revision}
}

// multihubTargetRevision describes the app's target revision(s) for messages.
func multihubTargetRevision(app *appv1.Application) string {
	if !app.Spec.HasMultipleSources() {
		return app.Spec.GetSource().TargetRevision
	}
	var t []string
	for _, src := range app.Spec.Sources {
		t = append(t, orHEAD(src.TargetRevision))
	}
	return strings.Join(t, ",")
}

// multihubLiveWindow: a hub whose record was refreshed this recently is
// live (three heartbeats).
const multihubLiveWindow = 3 * multihubHeartbeatInterval

// multihubLiveHubs are the hubs that share refreshes of apps on server: those
// with a recent hub record that are active members (any, with no declared
// membership), plus this hub when it may act. ok is false if the hub
// records aren't available (cache not ready).
func (ctrl *ApplicationController) multihubLiveHubs(ctx context.Context, server string) ([]string, bool) {
	records, ok := ctrl.multihub.HubRecords(server)
	if !ok {
		return nil, false
	}
	now := time.Now()
	var fresh []multihub.HubRecord
	for _, r := range records {
		if now.Sub(r.LastSeen) <= multihubLiveWindow {
			fresh = append(fresh, r)
		}
	}
	self := ctrl.multihub.HubID()
	var live []string
	if m, declared := ctrl.multihubMembership.Current(); declared {
		res, err := m.Resolve(fresh, now)
		if err != nil {
			return nil, false
		}
		for _, id := range res.Active {
			if id == self || slices.ContainsFunc(fresh, func(r multihub.HubRecord) bool { return r.ID == id }) {
				live = append(live, id) // declared ids count only if seen live
			}
		}
	} else {
		for _, r := range fresh {
			live = append(live, r.ID)
		}
	}
	if ok, _ := ctrl.multihubMayStart(ctx, nil); ok && !slices.Contains(live, self) {
		live = append(live, self)
	}
	slices.Sort(live)
	return slices.Compact(live), true
}

// multihubCastPresent records this hub's "present" vote (with the app's
// definition fingerprint) for a shared app, when a membership is declared
// (C8). It writes only when the vote changes.
func (ctrl *ApplicationController) multihubCastPresent(ctx context.Context, app *appv1.Application) {
	if app.DeletionTimestamp != nil {
		return // being removed: its vote is "absent" (multihubRemovalGate)
	}
	server, key, shared := ctrl.multihubLifecycleScope(ctx, app)
	if !shared {
		return
	}
	fp, fields := multihubDefinition(app, server)
	if err := ctrl.multihub.CastPresent(ctx, server, key, fp, fields); err != nil {
		log.WithFields(applog.GetAppLogFields(app)).WithError(err).Debug("multihub: failed to record present vote")
	}
}

// multihubLifecycleScope: is app under lifecycle agreement (multihub on, a
// membership declared, a destination other than this hub's own cluster)?
func (ctrl *ApplicationController) multihubLifecycleScope(ctx context.Context, app *appv1.Application) (string, multihub.Key, bool) {
	if !ctrl.multihub.Enabled() {
		return "", multihub.Key{}, false
	}
	if _, declared := ctrl.multihubMembership.Current(); !declared {
		return "", multihub.Key{}, false
	}
	server, key, err := ctrl.multihubTarget(ctx, app)
	if err != nil || server == multihubSelfServer {
		return "", multihub.Key{}, false
	}
	return server, key, true
}

// multihubLifecycleGate reports whether app's lifecycle allows syncing it
// (C8): with a declared membership, a shared app syncs only once a quorum of
// active hubs has voted it present, and never after a quorum removed it.
// Apps deploying into this hub's own cluster, and setups without a declared
// membership, aren't gated.
func (ctrl *ApplicationController) multihubLifecycleGate(ctx context.Context, app *appv1.Application) (bool, string) {
	pauseAll, pausedHubs := multihubPause(app)
	if ctrl.multihub.Enabled() {
		if pauseAll {
			return false, "paused on every hub by the " + AnnotationMultihubPause + " annotation"
		}
		if slices.Contains(pausedHubs, ctrl.multihub.HubID()) {
			return false, "paused on this hub by the " + AnnotationMultihubPause + " annotation"
		}
	}
	return ctrl.multihubAgreementGate(ctx, app, pausedHubs)
}

// multihubMayTakeOver: may this hub take over another hub's orphaned
// operation on app (C9)? Only if it may sync the app, except that pause:
// all doesn't stop it (a running operation finishes, even across a hub's
// death). A hub named in the pause, or outvoted, would finish the operation
// with its own copy of the app, so it never does.
func (ctrl *ApplicationController) multihubMayTakeOver(ctx context.Context, app *appv1.Application) (bool, string) {
	_, pausedHubs := multihubPause(app)
	if slices.Contains(pausedHubs, ctrl.multihub.HubID()) {
		return false, "paused on this hub by the " + AnnotationMultihubPause + " annotation"
	}
	return ctrl.multihubAgreementGate(ctx, app, pausedHubs)
}

// multihubAgreementGate is the lifecycle gate after the pause annotation:
// presence, removal and definition agreement, not counting pausedHubs.
func (ctrl *ApplicationController) multihubAgreementGate(ctx context.Context, app *appv1.Application, pausedHubs []string) (bool, string) {
	server, key, shared := ctrl.multihubLifecycleScope(ctx, app)
	if !shared {
		return true, ""
	}
	m, _ := ctrl.multihubMembership.Current()
	records, ok := ctrl.multihub.HubRecords(server)
	if !ok {
		return false, "waiting for the hub records on the destination (membership not yet known)"
	}
	resolved, err := m.Resolve(records, time.Now())
	if err != nil {
		return false, "can't resolve the hub membership: " + err.Error()
	}
	votes, removed, err := ctrl.multihub.CurrentVotes(ctx, server, key)
	if err != nil {
		return false, "can't read the hubs' votes: " + err.Error()
	}
	if removed != nil {
		// Re-added in Git: a quorum seeing it again since the removal clears
		// the record. Earlier presence doesn't count.
		if again := multihub.PresentSince(votes, resolved, removed.At); resolved.Quorum == 0 || len(again) < resolved.Quorum {
			return false, fmt.Sprintf("a quorum of hubs removed this app (recorded by %s at %s); %d of %d active hubs have seen it again since (quorum %d)",
				removed.By, removed.At.Format(time.RFC3339), len(again), len(resolved.Active), resolved.Quorum)
		}
		if _, err := ctrl.multihub.ClearRemoved(ctx, server, key, removed.At); err != nil {
			return false, "can't clear the removal record: " + err.Error()
		}
	}
	// Count this hub with its current definition (its vote may lag).
	fp, fields := multihubDefinition(app, server)
	counted := maps.Clone(votes)
	if counted == nil {
		counted = map[string]multihub.Vote{}
	}
	counted[ctrl.multihub.HubID()] = multihub.Vote{Present: true, Fingerprint: fp, Fields: fields}
	d := multihub.TallyDefinitions(counted, resolved, pausedHubs)
	if d.Agreed(fp) {
		return true, ""
	}
	var others []string
	for _, g := range d.Groups {
		if g.Fingerprint != fp {
			verb := "differ"
			if len(g.Hubs) == 1 {
				verb = "differs"
			}
			others = append(others, fmt.Sprintf("%s %s on %s", strings.Join(g.Hubs, ", "), verb, multihubFieldList(multihub.DifferingFields(fields, g.Fields))))
		}
	}
	if w := d.Winner(); w != nil {
		return false, fmt.Sprintf("outvoted: %d of %d counted hubs (quorum %d) have a different definition of this app (%s); this hub's copy is paused until it matches",
			len(w.Hubs), len(d.Counted), d.Quorum, strings.Join(others, "; "))
	}
	if len(others) > 0 {
		return false, fmt.Sprintf("paused: the hubs disagree on this app's definition and no definition has a quorum (%d counted hubs, quorum %d): %s",
			len(d.Counted), d.Quorum, strings.Join(others, "; "))
	}
	mine := 0
	if g := d.Group(fp); g != nil {
		mine = len(g.Hubs)
	}
	return false, fmt.Sprintf("waiting for a quorum of hubs to see this app: %d of %d active hubs (quorum %d) see it", mine, len(d.Counted), d.Quorum)
}

// multihubFieldList: field names for a message ("an unknown field" if none
// were recorded, e.g. a vote from an older hub).
func multihubFieldList(fields []string) string {
	if len(fields) == 0 {
		return "an unrecorded field"
	}
	return strings.Join(fields, ", ")
}

// multihubRemovalGate decides whether this hub may go on deleting app's
// resources (C8): it records this hub's "absent" vote, and lets deletion
// proceed only once a quorum of active hubs voted absent (recording the
// removal) or a removal is already recorded. It reports whether to wait,
// and why. Apps outside lifecycle agreement never wait.
func (ctrl *ApplicationController) multihubRemovalGate(ctx context.Context, app *appv1.Application) (bool, string) {
	server, key, shared := ctrl.multihubLifecycleScope(ctx, app)
	if !shared {
		return false, ""
	}
	if err := ctrl.multihub.CastVote(ctx, server, key, false, ""); err != nil {
		return true, "can't record this hub's absent vote: " + err.Error()
	}
	votes, removed, err := ctrl.multihub.CurrentVotes(ctx, server, key)
	if err != nil {
		return true, "can't read the hubs' votes: " + err.Error()
	}
	if removed != nil {
		return false, "" // a quorum already agreed
	}
	m, _ := ctrl.multihubMembership.Current()
	records, ok := ctrl.multihub.HubRecords(server)
	if !ok {
		return true, "waiting for the hub records on the destination (membership not yet known)"
	}
	resolved, err := m.Resolve(records, time.Now())
	if err != nil {
		return true, "can't resolve the hub membership: " + err.Error()
	}
	t := multihub.TallyVotes(votes, resolved)
	if !t.AbsentAgreed {
		return true, fmt.Sprintf("waiting for a quorum of hubs to agree this app is gone: %d of %d active hubs (quorum %d) see it removed", len(t.Absent), len(resolved.Active), t.Quorum)
	}
	if err := ctrl.multihub.MarkRemoved(ctx, server, key); err != nil {
		return true, "can't record the removal: " + err.Error()
	}
	return false, ""
}

// multihubOnAppDeleted records this hub's "absent" vote when its copy of a
// shared app is gone (C8). Apps deleted with the cascade finalizer already
// voted absent in multihubRemovalGate; this covers deletion without it, which
// removes the Application at once and would otherwise leave this hub's old
// "present" vote behind, blocking the other hubs' removal.
func (ctrl *ApplicationController) multihubOnAppDeleted(ctx context.Context, app *appv1.Application) {
	server, key, shared := ctrl.multihubLifecycleScope(ctx, app)
	if !shared {
		return
	}
	if err := ctrl.multihub.CastVote(ctx, server, key, false, ""); err != nil {
		log.WithFields(applog.GetAppLogFields(app)).WithError(err).Warn("multihub: failed to record absent vote for a deleted app")
	}
}

// EventReasonMultihubLifecycleWaiting: an app waits for a quorum of hubs to
// agree it appeared (before syncing) or is gone (before deleting).
const EventReasonMultihubLifecycleWaiting = "MultihubLifecycleWaiting"

// multihubReportLifecycle logs (info when it changes) and raises one Event
// per change for an app waiting on lifecycle agreement (C8).
func (ctrl *ApplicationController) multihubReportLifecycle(ctx context.Context, app *appv1.Application, why string) {
	hub := ctrl.multihub.HubID()
	if ctrl.multihub.Telemetry().Metrics {
		multihub.DecisionsTotal.WithLabelValues(hub, multihub.PathLifecycle, string(multihub.EventLifecycleWaiting)).Inc()
	}
	// The reason (with its counts) is the dedup key: a new count is news.
	plan := ctrl.multihub.Reporter().Plan(app.QualifiedName(), multihub.PathLifecycle, multihub.EventLifecycleWaiting, why, why)
	log.WithFields(applog.GetAppLogFields(app)).WithFields(log.Fields{
		"multihub.hub":    hub,
		"multihub.path":   multihub.PathLifecycle,
		"multihub.event":  string(multihub.EventLifecycleWaiting),
		"multihub.reason": why,
	}).Log(plan.LogLevel, "multihub: "+why)
	if plan.Event {
		ctrl.logAppEvent(ctx, app, argo.EventInfo{Type: corev1.EventTypeNormal, Reason: EventReasonMultihubLifecycleWaiting}, why)
	}
}

// multihubRecheck is one app's vote re-check backoff (C8).
type multihubRecheck struct {
	step    int
	pending bool
}

// multihubOnVotes reacts to a changed coordination Lease (C8): when another
// hub's vote on an app disagrees with this hub's view (it has the app and
// they don't, or the reverse), it re-runs what generates the app on this hub,
// and keeps doing so on a Fibonacci backoff (capped at the refresh period)
// until they agree, which resets the backoff.
func (ctrl *ApplicationController) multihubOnVotes(server string, lease *coordinationv1.Lease) {
	key, ok := multihub.KeyOfLease(lease)
	if !ok {
		return
	}
	votes, _ := multihub.VotesOf(lease)
	ctrl.multihubRecheckVotes(server, key, votes)
}

// multihubLocalApp finds this hub's copy of the app with instance name
// instance (nil if it has none, or it's being deleted).
func (ctrl *ApplicationController) multihubLocalApp(instance string) *appv1.Application {
	obj, exists, err := ctrl.appInformer.GetIndexer().GetByKey(ctrl.toAppKey(instance))
	if err != nil || !exists {
		return nil
	}
	app, ok := obj.(*appv1.Application)
	if !ok || app.DeletionTimestamp != nil {
		return nil
	}
	return app
}

func (ctrl *ApplicationController) multihubRecheckVotes(server string, key multihub.Key, votes map[string]multihub.Vote) {
	self := ctrl.multihub.HubID()
	app := ctrl.multihubLocalApp(key.InstanceName)
	mine := app != nil
	myFP := ""
	if mine {
		myFP = multihubFingerprint(app, server)
	}
	disagree := false
	for hub, v := range votes {
		if hub != self && (v.Present != mine || (mine && v.Fingerprint != myFP)) {
			disagree = true
			break
		}
	}
	id := server + "|" + key.String()
	ctrl.multihubRecheckMu.Lock()
	defer ctrl.multihubRecheckMu.Unlock()
	if !disagree {
		delete(ctrl.multihubRechecks, id) // agreement resets the backoff
		return
	}
	if ctrl.multihubRechecks == nil {
		ctrl.multihubRechecks = map[string]*multihubRecheck{}
	}
	rc := ctrl.multihubRechecks[id]
	if rc == nil {
		rc = &multihubRecheck{}
		ctrl.multihubRechecks[id] = rc
	}
	if rc.pending {
		return
	}
	rc.pending = true
	delay := multihub.FibonacciDelay(rc.step, ctrl.refreshPeriod())
	rc.step++
	after := ctrl.multihubAfter
	if after == nil {
		after = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
	}
	after(delay, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		ctrl.multihubRerunGenerators(ctx, ctrl.multihubLocalApp(key.InstanceName))
		ctrl.multihubRecheckMu.Lock()
		if cur := ctrl.multihubRechecks[id]; cur == rc {
			rc.pending = false
		}
		ctrl.multihubRecheckMu.Unlock()
		// Keep backing off until they agree, even with no new vote.
		if now, _, err := ctrl.multihub.CurrentVotes(ctx, server, key); err == nil {
			ctrl.multihubRecheckVotes(server, key, now)
		}
	})
}

// multihubRerunGenerators makes this hub re-read what generates app: its
// ApplicationSet, or its parent app (app-of-apps), and the app itself. With
// app nil (this hub lacks it), every ApplicationSet and every parent app.
func (ctrl *ApplicationController) multihubRerunGenerators(ctx context.Context, app *appv1.Application) {
	level := CompareWithLatestForceResolve
	if app != nil {
		ctrl.requestAppRefresh(app.QualifiedName(), &level, nil)
		for _, ref := range app.OwnerReferences {
			if ref.Kind == "ApplicationSet" {
				ctrl.multihubRefreshAppSet(ctx, app.Namespace, ref.Name)
				return
			}
		}
		if parent := multihubParentApp(app); parent != "" {
			ctrl.requestAppRefresh(parent, &level, nil)
		}
		return
	}
	sets, err := ctrl.applicationClientset.ArgoprojV1alpha1().ApplicationSets(ctrl.namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		log.WithError(err).Warn("multihub: failed to list ApplicationSets for a vote re-check")
	} else {
		for i := range sets.Items {
			ctrl.multihubRefreshAppSet(ctx, sets.Items[i].Namespace, sets.Items[i].Name)
		}
	}
	parents := map[string]bool{}
	for _, obj := range ctrl.appInformer.GetIndexer().List() {
		if a, ok := obj.(*appv1.Application); ok {
			if p := multihubParentApp(a); p != "" {
				parents[p] = true
			}
		}
	}
	for p := range parents {
		ctrl.requestAppRefresh(p, &level, nil)
	}
}

// multihubParentApp names the Application that manages app (app-of-apps),
// from its tracking annotation, or "".
func multihubParentApp(app *appv1.Application) string {
	id := app.Annotations[common.AnnotationKeyAppInstance]
	name, rest, ok := strings.Cut(id, ":")
	if !ok || name == "" || !strings.HasPrefix(rest, "argoproj.io/Application:") {
		return ""
	}
	return name
}

func (ctrl *ApplicationController) multihubRefreshAppSet(ctx context.Context, namespace, name string) {
	patch := []byte(`{"metadata":{"annotations":{"` + common.AnnotationApplicationSetRefresh + `":"true"}}}`)
	if _, err := ctrl.applicationClientset.ArgoprojV1alpha1().ApplicationSets(namespace).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		log.WithError(err).WithField("applicationset", namespace+"/"+name).Warn("multihub: failed to request an ApplicationSet refresh")
	}
}

// AnnotationMultihubPause pauses an app (C9): "all" pauses it on every hub;
// a list of hub ids (comma or space separated) pauses it on those hubs, and
// their votes don't count toward agreement. Declared in Git on the
// Application, and not part of the definition fingerprint.
const AnnotationMultihubPause = "multihub.argoproj.io/pause"

// multihubPause reads the pause annotation: all hubs, or the listed ones.
func multihubPause(app *appv1.Application) (all bool, hubs []string) {
	for _, h := range strings.FieldsFunc(app.Annotations[AnnotationMultihubPause], func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' }) {
		if strings.EqualFold(h, "all") {
			all = true
		} else {
			hubs = append(hubs, h)
		}
	}
	return all, hubs
}

// EventReasonMultihubPauseUnknownHub: the pause annotation names a hub that
// isn't declared or seen, which pauses nothing (most likely a typo).
const EventReasonMultihubPauseUnknownHub = "MultihubPauseUnknownHub"

// multihubCheckPause warns (once per change) when app's pause annotation
// names hubs that aren't known.
func (ctrl *ApplicationController) multihubCheckPause(ctx context.Context, app *appv1.Application) {
	_, named := multihubPause(app)
	server, _, shared := ctrl.multihubLifecycleScope(ctx, app)
	if len(named) == 0 || !shared {
		ctrl.multihubPauseWarned.Delete(app.QualifiedName())
		return
	}
	m, _ := ctrl.multihubMembership.Current()
	records, ok := ctrl.multihub.HubRecords(server)
	if !ok {
		return // not known yet: no verdict
	}
	known := map[string]bool{ctrl.multihub.HubID(): true}
	for _, e := range m.Members {
		known[e.ID] = true
	}
	for _, r := range records {
		known[r.ID] = true
	}
	var unknown []string
	for _, h := range named {
		if !known[h] {
			unknown = append(unknown, h)
		}
	}
	slices.Sort(unknown)
	unknown = slices.Compact(unknown)
	list := strings.Join(unknown, ", ")
	if prev, _ := ctrl.multihubPauseWarned.Load(app.QualifiedName()); prev == list {
		return
	}
	if len(unknown) == 0 {
		ctrl.multihubPauseWarned.Delete(app.QualifiedName())
		return
	}
	ctrl.multihubPauseWarned.Store(app.QualifiedName(), list)
	msg := fmt.Sprintf("the %s annotation names %s, which isn't a declared or known hub, so it pauses nothing there (a typo?)", AnnotationMultihubPause, list)
	log.WithFields(applog.GetAppLogFields(app)).WithField("multihub.hub", ctrl.multihub.HubID()).Warn("multihub: " + msg)
	ctrl.logAppEvent(ctx, app, argo.EventInfo{Type: corev1.EventTypeWarning, Reason: EventReasonMultihubPauseUnknownHub}, msg)
}

// multihubDefinition is app's definition as voted (C9): the fingerprint and
// a hash per field (source fields one level deep, e.g.
// source.targetRevision or sources[1].path).
func multihubDefinition(app *appv1.Application, server string) (string, map[string]string) {
	raw, _ := json.Marshal(multihubDefinitionOf(app, server))
	var top map[string]json.RawMessage
	_ = json.Unmarshal(raw, &top)
	fields := map[string]string{}
	hash := func(name string, v json.RawMessage) {
		sum := sha256.Sum256(v)
		fields[name] = hex.EncodeToString(sum[:4])
	}
	nested := func(prefix string, v json.RawMessage) {
		var m map[string]json.RawMessage
		if json.Unmarshal(v, &m) != nil {
			hash(prefix, v)
			return
		}
		for k, sub := range m {
			hash(prefix+"."+k, sub)
		}
	}
	for k, v := range top {
		switch k {
		case "source":
			nested("source", v)
		case "sources":
			var list []json.RawMessage
			_ = json.Unmarshal(v, &list)
			for i, src := range list {
				nested(fmt.Sprintf("sources[%d]", i), src)
			}
		case "server", "namespace":
			hash("destination."+k, v)
		default:
			hash(k, v)
		}
	}
	return multihubFingerprint(app, server), fields
}
