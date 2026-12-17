package factcheck

import "time"

// Report is the persisted record of one gate run over one artifact.
//
// It is an artifact of the run, not a log line: the review surface reads it to
// show findings per post, and an operator reading a failed run reads it to see
// exactly which sentence invented what. The manifest carries a bounded number
// of warnings as the alert; this file is the record.
type Report struct {
	// CheckedAt is when the gate ran.
	CheckedAt time.Time `json:"checked_at"`

	// TotalUnits is how many parts of the artifact were checked (title, body,
	// each section, each post). A report with no findings and no units checked
	// is a different situation from one with no findings because the text was
	// clean, and the record has to tell them apart.
	TotalUnits int `json:"total_units"`

	// Findings are what the gate found, in artifact order.
	Findings Findings `json:"findings,omitempty"`

	// Citations are the claims citing a source the run was not given
	// (issue #249). They are kept apart from Findings because they are not
	// about the article: a reviewer reading this file needs to see "these
	// claims cite nothing" as its own line rather than as one more sentence
	// problem among prose problems.
	Citations Citations `json:"citations,omitempty"`

	// CitationsChecked reports whether the citation check ran. It is false
	// when the run produced no source list to check citations against, which
	// is the same situation as a degraded gate and is recorded the same way.
	CitationsChecked bool `json:"citations_checked,omitempty"`

	// Clean reports whether nothing was found. It is derived from Findings and
	// nothing else: a reader should not have to know that an empty list means
	// the same thing, and a reader must never see "not clean" next to an empty
	// list — that would read as "there is a problem" with no problem to show.
	// Degradation is the Degraded flag, not this one.
	Clean bool `json:"clean"`

	// Degraded reports that the gate could not check anything because the run
	// produced no source text to check against.
	//
	// It is recorded rather than silently skipped: a run with no findings and
	// no sources is not a run that passed, and the record has to say which of
	// the two it is.
	Degraded bool `json:"degraded,omitempty"`

	// DegradedReason says why the gate could not run, when it is degraded.
	DegradedReason string `json:"degraded_reason,omitempty"`
}

// NewReport returns the report for a set of findings, marking it clean when
// there are none.
func NewReport(findings Findings, units int, checkedAt time.Time) Report {
	return Report{CheckedAt: checkedAt, TotalUnits: units, Findings: findings, Clean: findings.IsEmpty()}
}

// DegradedReasonNoSources is the reason recorded when the run produced no
// source text for the gate to check against.
const DegradedReasonNoSources = "the run produced no source text; nothing was checked"

// CountByCheck totals the findings per check, for a summary line.
func (r Report) CountByCheck() map[Check]int {
	out := map[Check]int{}
	for _, f := range r.Findings {
		out[f.Check]++
	}
	return out
}
