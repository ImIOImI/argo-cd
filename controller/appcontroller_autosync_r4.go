package controller

import (
	"context"
	"encoding/json"
	"slices"

	log "github.com/sirupsen/logrus"

	appv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	applog "github.com/argoproj/argo-cd/v3/util/app/log"
)

// changedSinceLastSync works around argoproj/argo-cd#27875 (research R4,
// research/2026-11-28-r4-skipped-hooks.md). Auto-sync decides whether new
// revisions have changes against the last revisions *compared*. If a
// refresh compared desired without syncing it, the next refresh finds "no
// changes" and auto-sync treats desired as already attempted: a partial
// self-heal (hooks skipped) or, without self-heal, no sync at all. This
// re-checks against the last revisions *synced* (with multihub, the spoke's,
// by any hub). It reports true when desired differs from them and the
// app's sources changed in between, or when that can't be determined (a
// full sync is the safe outcome). desired has one revision per source.
// Remove when upstream fixes #27875.
func (ctrl *ApplicationController) changedSinceLastSync(ctx context.Context, app *appv1.Application, desired []string) bool {
	op := app.Status.OperationState
	sources := app.Spec.GetSources()
	if op == nil || op.SyncResult == nil || len(sources) == 0 || len(desired) != len(sources) {
		return false
	}
	// Only the R4 signature: the "no changes" verdict came from comparing
	// desired with itself, because the previous refresh already recorded
	// desired as compared (without syncing it). Any other "no changes" is
	// change detection's own answer and stands.
	if !slices.Equal(comparedRevisions(app), desired) {
		return false
	}
	last := lastSyncedRevisions(app, op.SyncResult)
	if spoke, ok := ctrl.multihubLastSyncedRevisions(ctx, app); ok {
		last = spoke
	}
	if len(last) != len(desired) || slices.Contains(last, "") || slices.Equal(last, desired) {
		return false
	}
	logCtx := log.WithFields(applog.GetAppLogFields(app))
	proj, err := ctrl.getAppProj(app)
	if err != nil {
		logCtx.WithError(err).Warn("Can't re-check changes since the last synced revisions; treating them as changed")
		return true
	}
	// Ask the same question change detection asks, but from the last synced
	// revisions instead of the last compared ones.
	base := app.DeepCopy()
	if base.Spec.HasMultipleSources() {
		base.Status.Sync.Revisions = slices.Clone(last)
	} else {
		base.Status.Sync.Revision = last[0]
	}
	changed, _, err := ctrl.appStateManager.EvaluateAppRevisionsChanges(ctx, base, sources, slices.Clone(desired), proj, false, false)
	if err != nil {
		logCtx.WithError(err).Warn("Can't re-check changes since the last synced revisions; treating them as changed")
		return true
	}
	if changed {
		logCtx.Debugf("Revisions %v have changes since the last synced revisions %v (argoproj/argo-cd#27875): a full sync, not already attempted", desired, last)
	}
	return changed
}

// comparedRevisions are the revisions recorded as compared before this
// refresh (app.Status.Sync is updated after auto-sync runs).
func comparedRevisions(app *appv1.Application) []string {
	if app.Spec.HasMultipleSources() {
		return app.Status.Sync.Revisions
	}
	return []string{app.Status.Sync.Revision}
}

func lastSyncedRevisions(app *appv1.Application, res *appv1.SyncOperationResult) []string {
	if app.Spec.HasMultipleSources() {
		return res.Revisions
	}
	return []string{res.Revision}
}

// multihubLastSyncedRevisions are the revisions of the last completed sync
// of app on its destination, by any hub: the operation mirrored on the Lease
// (C3), when it records a finished sync.
func (ctrl *ApplicationController) multihubLastSyncedRevisions(ctx context.Context, app *appv1.Application) ([]string, bool) {
	if !ctrl.multihub.Enabled() {
		return nil, false
	}
	server, key, err := ctrl.multihubTarget(ctx, app)
	if err != nil {
		return nil, false
	}
	m, ok, err := ctrl.multihub.CurrentOperation(ctx, server, key)
	if err != nil || !ok || m.Running {
		return nil, false
	}
	var state appv1.OperationState
	if json.Unmarshal(m.State, &state) != nil || state.SyncResult == nil || !state.Phase.Successful() {
		return nil, false
	}
	revs := lastSyncedRevisions(app, state.SyncResult)
	return revs, len(revs) > 0 && !slices.Contains(revs, "")
}
