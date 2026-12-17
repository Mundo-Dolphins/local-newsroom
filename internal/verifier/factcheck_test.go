package verifier

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
	"github.com/Mundo-Dolphins/local-newsroom/internal/factcheck"
	"github.com/Mundo-Dolphins/local-newsroom/internal/researcher"
	"github.com/Mundo-Dolphins/local-newsroom/internal/types"
)

// claimSources is a dossier's worth of source material: one document, one
// excerpt, one author.
func claimSources() factcheck.Sources {
	return factcheck.SourcesFromDossier(&researcher.ResearchDossier{
		StableID: "dossier-claim-src",
		Sources: []researcher.SourceReference{{
			StableID: "u1", OriginalURL: "http://example.test/a",
			SourceType: types.SourceTypeWeb, Title: "Broncos beat Dolphins", Author: "Pat Haaf",
		}},
		Claims: []researcher.Claim{{
			ID: "c1", Statement: "Denver won.", Confidence: researcher.ConfidenceHigh,
			Evidence: []researcher.Evidence{{SourceID: "u1", Excerpts: []researcher.Excerpt{{
				Text: "Final 26-9, 2 of 14 on third downs, 53 tackles.",
			}}}},
		}},
	})
}

// resultWith builds a verification result whose claim details are the given
// statements.
func resultWith(statements map[string]string) *contracts.VerificationResult {
	details := make(map[string]contracts.ClaimVerificationDetails, len(statements))
	for id, statement := range statements {
		details[id] = contracts.ClaimVerificationDetails{
			ClaimID: id, Statement: statement,
			VerificationStatus: contracts.VerificationStatusSupported,
		}
	}
	return &contracts.VerificationResult{
		StableID:          "ver-factcheck-001",
		InputDossierID:    "dossier-claim-src",
		VerifiedAt:        time.Now().UTC(),
		ClaimDetails:      details,
		VerificationNotes: nil,
		QualityScore:      90,
	}
}

func warningNotes(v *contracts.VerificationResult) []contracts.VerificationNote {
	var out []contracts.VerificationNote
	for _, n := range v.VerificationNotes {
		if n.NoteType == contracts.VerificationNoteWarning {
			out = append(out, n)
		}
	}
	return out
}

// TestFactCheckRule_ReportsTheFabricationWithoutFailingTheStage is the
// ticket's rule: findings are reported, not fatal. A stage that fails on a
// string heuristic denies the run the chance to publish an honest "unconfirmed".
func TestFactCheckRule_ReportsTheFabricationWithoutFailingTheStage(t *testing.T) {
	v := resultWith(map[string]string{
		"c1": "Denver won 26-9.",
		"c2": "Miami trailed by 14 points.",
	})

	if err := FactCheckRule(claimSources())(v); err != nil {
		t.Fatalf("the rule must report, not fail: %v", err)
	}

	notes := warningNotes(v)
	if len(notes) != 1 {
		t.Fatalf("got %d warning note(s), want 1: %v", len(notes), v.VerificationNotes)
	}
	if !strings.Contains(notes[0].Content, "14 points") {
		t.Errorf("the note does not name the finding: %q", notes[0].Content)
	}
	if len(notes[0].RelatedClaimIDs) != 1 || notes[0].RelatedClaimIDs[0] != "c2" {
		t.Errorf("the note is not attached to the claim: %v", notes[0].RelatedClaimIDs)
	}
	if notes[0].CreatedAt.IsZero() {
		t.Error("the note carries no timestamp")
	}
}

// TestFactCheckRule_StaysSilentOnASourcedClaim is the check that must not cry
// wolf: a statement the sources back produces no note at all.
func TestFactCheckRule_StaysSilentOnASourcedClaim(t *testing.T) {
	v := resultWith(map[string]string{
		"c1": "Denver won 26-9 with 53 tackles.",
		"c2": "Pat Haaf reported the game.",
	})

	if err := FactCheckRule(claimSources())(v); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if notes := warningNotes(v); len(notes) != 0 {
		t.Errorf("a sourced claim produced %d note(s): %v", len(notes), notes)
	}
	if v.VerificationNotes != nil {
		t.Errorf("the rule touched the notes when it had nothing to say: %v", v.VerificationNotes)
	}
}

// TestFactCheckRule_NoSourcesMeansNothing is checked rather than guessed: with
// no source text the rule must stay completely silent, because flagging every
// claim would be a data problem reported as a fabrication.
func TestFactCheckRule_NoSourcesMeansNothing(t *testing.T) {
	v := resultWith(map[string]string{"c1": "Denver won 41-3 and Mia Miceli called it."})

	if err := FactCheckRule(factcheck.Sources{})(v); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if v.VerificationNotes != nil {
		t.Errorf("notes were attached with no sources: %v", v.VerificationNotes)
	}

	// A nil result is not a panic either: a chain may be run against anything.
	if err := FactCheckRule(claimSources())(nil); err != nil {
		t.Fatalf("a nil result must not error: %v", err)
	}
}

// TestFactCheckRule_CapsTheNotes keeps a badly fabricated run's verification
// result readable.
func TestFactCheckRule_CapsTheNotes(t *testing.T) {
	statements := make(map[string]string, maxFactCheckNotes+5)
	for i := range maxFactCheckNotes + 5 {
		statements[fmt.Sprintf("c%03d", i)] = "Zeta scored 900 points."
	}
	v := resultWith(statements)

	if err := FactCheckRule(claimSources())(v); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	notes := warningNotes(v)
	if len(notes) > maxFactCheckNotes+1 {
		t.Fatalf("got %d notes, want at most %d", len(notes), maxFactCheckNotes+1)
	}
	var capped bool
	for _, n := range notes {
		if strings.Contains(n.Content, "more claim statement(s)") {
			capped = true
		}
	}
	if !capped {
		t.Error("the cap was reached without saying so")
	}
}

// TestNewValidationChainWithFactCheck_KeepsTheDefaultRules is the reason the
// helper exists: appending by hand is how a chain loses its other rules.
func TestNewValidationChainWithFactCheck_KeepsTheDefaultRules(t *testing.T) {
	with := NewValidationChainWithFactCheck(claimSources())
	without := NewValidationChain()
	if len(with) != len(without)+1 {
		t.Errorf("chain length %d, want %d", len(with), len(without)+1)
	}
	if with[len(with)-1] == nil {
		t.Error("the fact-check rule was not appended")
	}

	// The configured chain is untouched by a call: appending in place would
	// grow it every time Verify runs.
	base := NewValidationChain()
	if err := NewValidationChainWithFactCheck(claimSources()).Validate(&contracts.VerificationResult{
		StableID: "ver-x", ClaimDetails: map[string]contracts.ClaimVerificationDetails{},
	}); err != nil {
		t.Fatalf("the chain failed: %v", err)
	}
	if len(base) != 5 {
		t.Errorf("the default chain has %d rules, want 5", len(base))
	}
}
