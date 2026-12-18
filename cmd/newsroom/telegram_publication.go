// The chat surface's publication adapter (issue #251).
//
// The chat approves and rejects through the same publication stack the terminal
// and the browser drive — the readiness gate, the editorial preset, the
// digest-bound approvals and the cycles all live in internal/publish and the
// packages behind them. This type is only the two calls the chat needs, with
// the audit method that says the human said yes from a phone.
//
// There is no publication logic here and there never will be: the newsroom
// holds no publication credential, so this adapter can mark a run approved and
// withdraw an approval, and nothing else. The service that publishes reads the
// approved artifact from this newsroom's API.
package main

import (
	"context"

	"github.com/Mundo-Dolphins/local-newsroom/internal/publication"
	"github.com/Mundo-Dolphins/local-newsroom/internal/telegram"
)

// chatPublication adapts the app's publication service to the chat surface.
type chatPublication struct {
	app *tuiApp
}

// The app owns every publication decision; this type only names the surface.
var _ telegram.Publisher = (*chatPublication)(nil)

// newChatPublication builds the chat publication surface over an app.
func newChatPublication(a *tuiApp) *chatPublication { return &chatPublication{app: a} }

// ApprovePublication records the approval and starts the cycle.
//
// The plans are prepared first, exactly as the browser does, so the approval is
// bound to content a rehearsal checked. The method records where the operator
// was: a chat approval recorded as a browser approval would make the two
// indistinguishable in the audit record.
func (p *chatPublication) ApprovePublication(ctx context.Context, runID, note string) error {
	if err := preparePublicationPlans(ctx, p.app, runID); err != nil {
		return err
	}
	return p.app.approvePublicationWithNote(ctx, runID, publication.ApprovalMethodTelegram, note, telegram.ApprovalNote)
}

// RejectPublication withdraws every approval the run holds.
func (p *chatPublication) RejectPublication(ctx context.Context, runID, note string) error {
	return revokeRunApprovals(ctx, p.app, runID, note, telegram.RejectionNote)
}
