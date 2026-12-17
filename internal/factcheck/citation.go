package factcheck

import (
	"fmt"
	"sort"

	"github.com/Mundo-Dolphins/local-newsroom/internal/researcher"
)

// CheckCitations is "is every source cited by a claim one the run was given".
//
// # Why a citation is a fact, not a formality
//
// The other checks ask whether the article's prose is backed by the sources.
// This one asks something prior: whether there is a source to be backed by.
// A claim whose evidence points at a document the run never fetched is
// fabricated in the most literal sense available — it cites something that does
// not exist — and no amount of prose matching would catch it, because the prose
// can be perfectly consistent with a source nobody ever read.
//
// It matters most once the run reads an archive. A retrieved passage carries a
// chunk identifier, and a model that invents one produces a citation that looks
// exactly like a real one: same shape, same prefix, different passage. Only the
// list of what was actually retrieved can tell the difference.
//
// # What a citation is allowed to be
//
// A source the run was given. That includes everything fetched live and every
// passage retrieved from the archive; it does not include a source the model
// decided to name. A dossier that declares a source the run never had is a
// dossier that has been edited by the thing being audited.
func CheckCitations(d *researcher.ResearchDossier, given map[string]bool) Citations {
	if d == nil {
		return nil
	}
	if len(given) == 0 {
		// Nothing to check against. Reporting every claim as uncited would be
		// noise; the gate is degraded instead, and the record says so.
		return nil
	}

	out := Citations{}
	for _, c := range d.Claims {
		seen := map[string]bool{}
		for _, e := range c.Evidence {
			id := e.SourceID
			if id == "" || seen[id] || given[id] {
				continue
			}
			seen[id] = true
			out = append(out, Citation{
				ClaimID:   c.ID,
				SourceID:  id,
				Statement: c.Statement,
				Message: fmt.Sprintf("claim %q cites source %q, which the run was not given; "+
					"a claim cannot cite a passage the writer never saw", c.ID, id),
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ClaimID < out[j].ClaimID })
	return out
}

// Citation is one claim citing a source the run was not given.
//
// It is its own type rather than a Finding because a Finding is about a part of
// the article — a field, a post, a span of text — and a citation is about a
// claim. Forcing one into the other would put a claim ID in a post index and
// lose the only thing a reviewer needs.
type Citation struct {
	// ClaimID is the claim that made the citation.
	ClaimID string `json:"claim_id"`

	// SourceID is what the claim cited.
	SourceID string `json:"source_id"`

	// Statement is the claim's text, so a reviewer can read the citation and
	// its claim together without opening the dossier.
	Statement string `json:"statement"`

	// Message explains the finding.
	Message string `json:"message"`
}

// String renders the citation as one line.
func (c Citation) String() string {
	return "citations: " + c.Message
}

// Citations is a run of the citation check over one dossier.
type Citations []Citation

// IsEmpty reports whether every cited source was one the run was given.
func (cs Citations) IsEmpty() bool { return len(cs) == 0 }

// IDs returns the claim IDs that cited something unknown, in order and without
// repeats — the set a gate fails on.
func (cs Citations) IDs() []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		if seen[c.ClaimID] {
			continue
		}
		seen[c.ClaimID] = true
		out = append(out, c.ClaimID)
	}
	return out
}
