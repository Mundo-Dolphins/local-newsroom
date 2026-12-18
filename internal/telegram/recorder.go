package telegram

import (
	"context"

	"github.com/Mundo-Dolphins/local-newsroom/internal/audit"
)

// Recorder keeps the record of what the chat surface was asked (issue #253).
//
// It is an interface the transport declares rather than a concrete type from the
// audit package, for the same reason Bot and Service are: the surface answers
// updates, and keeping a history of what it answered must not be a reason to
// reach into the workspace store from a routing switch. audit.Recorder satisfies
// it, and a test that cares about the routing hands over a recorder that counts.
type Recorder interface {
	// Record writes one event. It is called once the update has been answered,
	// and an error is reported rather than retried: a conversation that cannot
	// be recorded must still be answered.
	Record(ctx context.Context, e audit.Event) error
}
