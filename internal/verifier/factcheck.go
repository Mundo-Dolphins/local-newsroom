package verifier

import (
	"fmt"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
	"github.com/Mundo-Dolphins/local-newsroom/internal/factcheck"
	"github.com/Mundo-Dolphins/local-newsroom/internal/researcher"
)

// maxFactCheckNotes bounds how many claim statements a single run reports as
// unsupported. The findings themselves are not lost — they are all in the
// artifact-level report — but a verification result with three hundred notes
// stops being read.
const maxFactCheckNotes = 25

// FactCheckRule returns a validation rule that checks every claim statement of
// the verification result against the sources the run actually read.
//
// # It reports; it does not fail
//
// The findings are attached to the result as warning notes and the rule
// returns nil. That is the ticket's rule — "findings are reported, and with
// blueprint.missing_policy: fail they fail the run" — applied at the point
// where the run knows the least about the policy. Failing the stage here would
// deny a run the chance to publish an honest "unconfirmed" instead of nothing,
// because a claim the sources do not back is normally one the verifier is
// about to mark unsupported and the writer is required to qualify.
//
// The place a finding becomes a failed run is the artifact gate in the
// orchestrator: by then the prose that actually ships exists, the recipe is in
// hand, and the decision can be the newsroom's own.
//
// # Why run it here at all
//
// Because the claim statements are available earlier than the artifact, and a
// claim whose number appears in no source cannot be verified by anything. The
// notes reach the writer through the verification result, so the prose is
// written with the doubt already in it rather than discovered later.
//
// # What is checked
//
// The statements the verifier preserved from the dossier, checked against the
// excerpts: a claim that restates its evidence with a number the evidence does
// not have is the fabrication, and the excerpts are what it should be checked
// against. Quotes are not checked here — a claim statement is a paraphrase, not
// a quotation — and the name check runs without a length ceiling, which is an
// artifact concern.
func FactCheckRule(src factcheck.Sources) ValidationRule {
	return func(v *contracts.VerificationResult) error {
		if v == nil || len(src.Texts) == 0 {
			// With no sources there is nothing to check against, and a rule
			// that flags everything is not a check. The artifact gate is where
			// a source-less run is dealt with.
			return nil
		}
		var claimsWithFindings []string
		notes := make([]contracts.VerificationNote, 0, 4)
		now := v.VerifiedAt
		for id, d := range v.ClaimDetails {
			fs := claimFindings(d.Statement, src)
			if fs.IsEmpty() {
				continue
			}
			claimsWithFindings = append(claimsWithFindings, id)
			if len(notes) >= maxFactCheckNotes {
				continue
			}
			notes = append(notes, claimNote(id, fs, now))
		}
		if omitted := len(claimsWithFindings) - len(notes); omitted > 0 {
			notes = append(notes, contracts.VerificationNote{
				NoteType:  contracts.VerificationNoteWarning,
				Content:   fmt.Sprintf("%d more claim statement(s) state something no source backs; the per-claim notes are capped at %d", omitted, maxFactCheckNotes),
				CreatedAt: now,
			})
		}
		if len(notes) == 0 {
			return nil
		}
		// Reported, never fatal: the result is kept and the notes travel with
		// it. Failing the stage here would delete the run instead of marking
		// the claim unconfirmed.
		v.VerificationNotes = append(v.VerificationNotes, notes...)
		return nil
	}
}

// claimFindings runs the three checks that apply to a claim statement.
//
// Quotes are deliberately absent: a claim statement is a paraphrase of its
// evidence, not a quotation from a source, so there is nothing to match it
// against. Length is absent too — a ceiling belongs to the destination the text
// is written for, which is an artifact concern.
func claimFindings(statement string, src factcheck.Sources) factcheck.Findings {
	fs := factcheck.CheckNumbers(statement, src)
	fs = append(fs, factcheck.CheckUnits(statement, src)...)
	return append(fs, factcheck.CheckNames(statement, src)...)
}

// claimNote turns the findings for one claim into a single warning note.
//
// One note per claim rather than one per finding: the note is attached to a
// claim ID, and a reader who opens the claim wants the whole reason in one
// place.
func claimNote(claimID string, fs factcheck.Findings, now time.Time) contracts.VerificationNote {
	var b strings.Builder
	fmt.Fprintf(&b, "%d deterministic finding(s) against the sources:", len(fs))
	for _, f := range fs {
		fmt.Fprintf(&b, "\n  - %s", f)
	}
	return contracts.VerificationNote{
		NoteType:        contracts.VerificationNoteWarning,
		Content:         b.String(),
		RelatedClaimIDs: []string{claimID},
		CreatedAt:       now,
	}
}

// NewValidationChainWithFactCheck builds the default chain with the
// deterministic fact-check rule appended.
//
// It exists so a caller does not have to know which rules the default chain
// holds: appending one rule by hand is how a chain silently loses the others
// when they are added. The rule reports rather than fails, so the chain
// behaves exactly as the default one does.
func NewValidationChainWithFactCheck(src factcheck.Sources) ValidationChain {
	chain := NewValidationChain()
	chain.Add(FactCheckRule(src))
	return chain
}

// FactCheckSources is the fact-check input for a dossier.
//
// It is a named function rather than a direct call so the two construction
// sites — the service layer and the CLI — cannot drift into building different
// source material from the same dossier.
func FactCheckSources(d *researcher.ResearchDossier) factcheck.Sources {
	return factcheck.SourcesFromDossier(d)
}
