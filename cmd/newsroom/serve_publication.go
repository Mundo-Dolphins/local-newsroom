// The web server's publication surface (issue #179).
//
// The terminal UI and the web UI publish through the *same* service: this
// file adapts the newsroom app's publication methods (the readiness gate,
// the editorial preset, the digest-bound approvals and the cycles, all of
// them in internal/publish and the packages behind it) to the narrow
// interface the web API declares, translating the TUI's display projection
// into the API's wire type.
//
// There is no publication logic here. The translation is mechanical, and it
// is deliberately lossless in one direction only: what it drops is anything
// the terminal needs and a browser does not, and it never adds a field the
// projection does not already carry — so a client cannot see a credential,
// and cannot see anything the terminal could not see.
package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/publication"
	"github.com/Mundo-Dolphins/local-newsroom/internal/publish"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/tui"
	"github.com/Mundo-Dolphins/local-newsroom/internal/webapi"
)

// webPublication adapts the app's publication service to the web API.
type webPublication struct {
	app *tuiApp
}

// The app already owns every publication decision; this type only projects.
var _ webapi.PublicationService = (*webPublication)(nil)

// newWebPublication builds the web publication surface over an app.
func newWebPublication(a *tuiApp) *webPublication { return &webPublication{app: a} }

// PublicationState projects one run's publication picture. With preview it
// also runs the per-target dry-run rehearsal, exactly as the terminal does on
// the publication screen: local plan documents and rehearsals, no external
// side effect.
func (p *webPublication) PublicationState(ctx context.Context, runID string, preview bool) (*webapi.PublicationState, error) {
	// The rehearsal is the terminal's own: prepare the plan documents and
	// re-run every destination's dry-run, exactly as the publication screen
	// and `newsroom publish --dry-run` do. Local bookkeeping only — a
	// rehearsal never publishes.
	state, err := p.app.PublicationState(ctx, runID, tui.PublicationOptions{Prepare: preview, Preview: preview})
	if err != nil {
		return nil, err
	}
	return publicationStateResponse(state), nil
}

// ApprovePublication records the operator's approval and starts the cycle.
//
// The plans being approved are prepared first, so the confirmation is judged
// against the content the rehearsal showed even when the operator confirmed
// without ever reading it. Preparing writes plan documents inside the run's
// own directory and publishes nothing; a run that is not ready still has no
// plans, and the approval is then refused by the gate.
//
// The audit method says where the human said yes: a browser approval is
// recorded as a browser approval, never as a terminal one.
func (p *webPublication) ApprovePublication(ctx context.Context, runID, note string) error {
	if _, err := p.app.PublicationState(ctx, runID, tui.PublicationOptions{Prepare: true, Preview: true}); err != nil {
		return err
	}
	noteText := note
	if noteText == "" {
		noteText = "approved in the newsroom web UI"
	}
	return p.app.approvePublication(ctx, runID, publishApproval{
		method: publication.ApprovalMethodWeb,
		note:   noteText,
	})
}

// RejectPublication withdraws every approval the run holds, with the
// operator's note as the recorded reason.
//
// Rejecting publishes nothing: it is the opposite of approving. The engine's
// own RevokeApproval is the only mechanism, because the approval record —
// not a flag of this server — is what says whether the content may go out.
func (p *webPublication) RejectPublication(ctx context.Context, runID, note string) error {
	eng := publish.New(p.app.Store())
	planIDs, err := eng.ListPlanIDs(run.RunID(runID))
	if err != nil {
		return fmt.Errorf("listing the publication plans of run %s: %w", runID, err)
	}
	reason := strings.TrimSpace(note)
	if reason == "" {
		reason = "rejected in the newsroom web UI"
	}
	revoked := 0
	for _, planID := range planIDs {
		plan, err := eng.Plan(run.RunID(runID), planID)
		if err != nil {
			return fmt.Errorf("loading plan %s of run %s: %w", planID, runID, err)
		}
		for _, approval := range plan.Approvals {
			// Only an approval that is still in force can be withdrawn; a
			// revoked or stale one is already closed and needs no act.
			if approval.Status.Closed() {
				continue
			}
			if _, err := eng.RevokeApproval(ctx, run.RunID(runID), planID, approval.ID, reason); err != nil {
				return fmt.Errorf("withdrawing the approval of %s: %w", planID, err)
			}
			revoked++
		}
	}
	if revoked == 0 {
		return fmt.Errorf("run %s has no approval to withdraw", runID)
	}
	return nil
}

// ResumePublication re-runs the run's failed or interrupted plans under the
// approvals they already hold.
func (p *webPublication) ResumePublication(ctx context.Context, runID string) error {
	return p.app.ResumePublication(ctx, runID)
}

// CancelPublication stops the in-flight cycle; the state stays resumable.
func (p *webPublication) CancelPublication() { p.app.CancelPublication() }

// PublicationDone is closed when the in-flight cycle ends.
func (p *webPublication) PublicationDone() <-chan struct{} { return p.app.PublicationDone() }

// PublicationInFlight reports the run whose cycle is executing.
func (p *webPublication) PublicationInFlight() string { return p.app.PublicationInFlight() }

// ---------------------------------------------------------------------------
// Projection: the terminal's display DTO onto the API's wire type
// ---------------------------------------------------------------------------

// publicationStateResponse maps one projected publication state onto the wire
// type. Which cycle is running right now is left to the transport, which owns
// the session that knows it.
func publicationStateResponse(state *tui.PublicationState) *webapi.PublicationState {
	out := &webapi.PublicationState{
		RunID:          state.RunID,
		Topic:          state.Topic,
		RunStatus:      state.RunStatus,
		Ready:          state.Ready,
		ReadyReason:    state.ReadyReason,
		FinalCheck:     state.FinalCheck,
		Findings:       state.Findings,
		PresetName:     state.PresetName,
		PresetHash:     state.PresetHash,
		NoPresetReason: state.NoPresetReason,
		Approvable:     state.Approvable,
		ApproveBlocker: state.ApproveBlocker,
		Resumable:      state.Resumable,
		ResumeBlocker:  state.ResumeBlocker,
		Interrupted:    state.Interrupted,
		Plans:          make([]webapi.PublicationPlan, 0, len(state.Plans)),
	}
	for _, plan := range state.Plans {
		out.Plans = append(out.Plans, publicationPlanResponse(plan))
	}
	return out
}

// publicationPlanResponse maps one plan onto the wire type.
func publicationPlanResponse(plan tui.PublicationPlan) webapi.PublicationPlan {
	out := webapi.PublicationPlan{
		PlanID:             plan.PlanID,
		Status:             plan.Status,
		Kind:               plan.Kind,
		Key:                plan.Key,
		Destination:        plan.Destination,
		ArtifactPath:       plan.ArtifactPath,
		ArtifactDigest:     plan.ArtifactDigest,
		ArtifactSize:       plan.ArtifactSize,
		ContentStale:       plan.ContentStale,
		ContentUnavailable: plan.ContentUnavailable,
		Facts:              plan.Facts,
		ApprovalBy:         plan.ApprovalBy,
		ApprovalMethod:     plan.ApprovalMethod,
		ApprovalStatus:     plan.ApprovalStatus,
		ApprovalNote:       plan.ApprovalNote,
		ApprovalEffective:  plan.ApprovalEffective,
		Interrupted:        plan.Interrupted,
		Reason:             plan.Reason,
		Targets:            make([]webapi.PublicationTarget, 0, len(plan.Targets)),
		Warnings:           orEmptyStrings(plan.Warnings),
		Errors:             orEmptyStrings(plan.Errors),
		Remediation:        make([]webapi.PublicationRemediation, 0, len(plan.Remediation)),
	}
	for _, target := range plan.Targets {
		out.Targets = append(out.Targets, publicationTargetResponse(target))
	}
	for _, rem := range plan.Remediation {
		out.Remediation = append(out.Remediation, webapi.PublicationRemediation{
			Kind:     rem.Kind,
			TargetID: rem.TargetID,
			Action:   rem.Action,
			Detail:   rem.Detail,
			URI:      rem.URI,
			RecordID: rem.RecordID,
		})
	}
	return out
}

// publicationTargetResponse maps one target — its rehearsal, receipt and
// failure — onto the wire type.
func publicationTargetResponse(target tui.PublicationTarget) webapi.PublicationTarget {
	return webapi.PublicationTarget{
		ID:              target.ID,
		Name:            target.Name,
		Type:            target.Type,
		Provider:        target.Provider,
		Destination:     target.Destination,
		DependsOn:       target.DependsOn,
		Status:          target.Status,
		SkipReason:      target.SkipReason,
		Attempts:        target.Attempts,
		PreviewOK:       target.PreviewOK,
		PreviewDetails:  target.PreviewDetails,
		PreviewMetadata: target.PreviewMetadata,
		PreviewIssues:   target.PreviewIssues,
		ReceiptURI:      target.ReceiptURI,
		ReceiptRecordID: target.ReceiptRecordID,
		Error:           target.Error,
	}
}

// orEmptyStrings never returns nil, so a client can iterate without a check.
func orEmptyStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}
