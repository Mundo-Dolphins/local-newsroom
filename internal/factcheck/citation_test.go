package factcheck

import (
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/researcher"
)

func testDossier() *researcher.ResearchDossier {
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	return &researcher.ResearchDossier{
		StableID:    "dossier-1",
		Topic:       "Dolphins",
		GeneratedAt: now,
		Sources: []researcher.SourceReference{
			{StableID: "https://e.com/real", SourceType: "web", RetrievedAt: now, Title: "Real"},
			{StableID: "arch_doc:arch:aaa:hash:0:20", SourceType: "archive", RetrievedAt: now, Title: "Retrieved passage"},
		},
		Claims: []researcher.Claim{
			{
				ID:            "claim-1",
				Statement:     "Backed by what the run had.",
				Evidence:      []researcher.Evidence{{SourceID: "https://e.com/real"}},
				Confidence:    researcher.ConfidenceMedium,
				IsUnsupported: true,
			},
		},
	}
}

func TestCheckCitations_FailsACitationToAPassageTheRunNeverHad(t *testing.T) {
	d := testDossier()
	d.Claims[0].Evidence = []researcher.Evidence{{SourceID: "arch_doc:arch:bbb:hash:0:20"}}

	given := map[string]bool{
		"https://e.com/real":          true,
		"arch_doc:arch:aaa:hash:0:20": true,
	}
	findings := CheckCitations(d, given)
	if len(findings) != 1 {
		t.Fatalf("expected one uncited claim, got %d", len(findings))
	}
	if findings[0].ClaimID != "claim-1" {
		t.Errorf("claim = %q, want claim-1", findings[0].ClaimID)
	}
	if findings[0].SourceID != "arch_doc:arch:bbb:hash:0:20" {
		t.Errorf("source = %q, want the one the claim invented", findings[0].SourceID)
	}
	if findings[0].Statement != "Backed by what the run had." {
		t.Errorf("the finding does not carry the claim's text: %q", findings[0].Statement)
	}
}

func TestCheckCitations_PassesEverySourceTheRunWasGiven(t *testing.T) {
	d := testDossier()
	d.Claims = append(d.Claims, researcher.Claim{
		ID:            "claim-2",
		Statement:     "Backed by a retrieved passage.",
		Evidence:      []researcher.Evidence{{SourceID: "arch_doc:arch:aaa:hash:0:20"}},
		IsUnsupported: true,
	})
	given := map[string]bool{"https://e.com/real": true, "arch_doc:arch:aaa:hash:0:20": true}
	if got := CheckCitations(d, given); !got.IsEmpty() {
		t.Fatalf("every cited source was one the run had, got %v", got)
	}
}

func TestCheckCitations_ReportsEachUnknownSourceOncePerClaim(t *testing.T) {
	// A claim citing the same missing source twice is one problem, not two: a
	// reviewer reading warnings wants to know which claim to fix.
	d := testDossier()
	d.Claims[0].Evidence = []researcher.Evidence{
		{SourceID: "made-up"},
		{SourceID: "made-up"},
		{SourceID: "also-made-up"},
	}
	findings := CheckCitations(d, map[string]bool{"https://e.com/real": true})
	if len(findings) != 2 {
		t.Fatalf("expected the two distinct unknown sources, got %d", len(findings))
	}
	if got := d.Claims[0].Evidence[0].SourceID; got != "made-up" {
		t.Fatalf("test setup changed: %q", got)
	}
}

func TestCheckCitations_NilIsNoFindings(t *testing.T) {
	if got := CheckCitations(nil, map[string]bool{"x": true}); !got.IsEmpty() {
		t.Errorf("a missing dossier produced %v, want nothing to report", got)
	}
}

func TestCheckCitations_NothingToCheckAgainstReportsNothing(t *testing.T) {
	// Reporting every claim as uncited because the run produced no source list
	// would be noise that buries the real findings; the gate is degraded
	// instead, and the record says so.
	d := testDossier()
	for _, given := range []map[string]bool{nil, {}} {
		if got := CheckCitations(d, given); !got.IsEmpty() {
			t.Fatalf("with nothing to check against, got %v", got)
		}
	}
}

func TestCheckCitations_AnEmptySourceIDIsNotACitation(t *testing.T) {
	d := testDossier()
	d.Claims[0].Evidence = []researcher.Evidence{{SourceID: ""}}
	if got := CheckCitations(d, map[string]bool{"x": true}); !got.IsEmpty() {
		t.Errorf("an empty source ID was reported as %v; the dossier validator owns that case", got)
	}
}

func TestCitations_IDsDeduplicates(t *testing.T) {
	cs := Citations{
		{ClaimID: "c2", SourceID: "a"},
		{ClaimID: "c1", SourceID: "b"},
		{ClaimID: "c2", SourceID: "c"},
	}
	if got := cs.IDs(); len(got) != 2 || got[0] != "c2" || got[1] != "c1" {
		t.Errorf("IDs() = %v, want the two distinct claims in order", got)
	}
	if Citations(nil).IsEmpty() != true {
		t.Error("an empty citation list should report itself empty")
	}
}

func TestCitation_StringNamesTheProblem(t *testing.T) {
	c := Citation{ClaimID: "claim-1", SourceID: "made-up", Message: "cites nothing"}
	got := c.String()
	if got == "" || got == c.Message {
		t.Errorf("String() = %q, want it to say what was found", got)
	}
}

func TestReport_CarriesCitationsApartFromProseFindings(t *testing.T) {
	// A citation is not about the article, so it cannot be a Finding: forcing
	// one into the other would put a claim ID in a post index.
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	r := NewReport(Findings{}, 3, now)
	r.Citations = Citations{{ClaimID: "claim-1", SourceID: "made-up"}}
	r.CitationsChecked = true
	if r.Clean != true {
		t.Error("a report with no prose findings should still read clean about the prose")
	}
	if r.Citations.IsEmpty() {
		t.Error("the citations were lost from the report")
	}
	if !r.CitationsChecked {
		t.Error("the record does not say the citation check ran")
	}
}
