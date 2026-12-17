package factcheck

import (
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
)

// Options configures a run of the checker over an artifact.
type Options struct {
	// MaxPostGraphemes is the per-post ceiling. Zero or less disables the
	// length check, which is the right default for a newsroom that has not
	// decided what its posts may be.
	MaxPostGraphemes int

	// NameExceptions are extra capitalised phrases the name check skips.
	NameExceptions []string
}

// Unit is one part of an artifact that the sources are checked against.
//
// The checker works part by part rather than over the whole artifact, because
// a finding has to say *where* it was found: an operator reviewing a thread
// needs to know which post invented the number, not that "somewhere in the
// run" did.
type Unit struct {
	// Field is which part of the artifact this is.
	Field Field

	// Post is the 0-based post index, or -1.
	Post int

	// Label names the part when an index alone would not.
	Label string

	// Text is what the sources are checked against.
	Text string
}

// Checker runs the deterministic checks over an artifact against the sources
// the run used. It holds no state beyond its inputs: the same artifact and the
// same sources always produce the same findings.
type Checker struct {
	Sources Sources
	Options Options
}

// New builds a Checker over a set of sources.
func New(src Sources, opts Options) *Checker {
	if len(opts.NameExceptions) > 0 {
		src.NameExceptions = append(append([]string(nil), src.NameExceptions...), opts.NameExceptions...)
	}
	return &Checker{Sources: src, Options: opts}
}

// Check runs every check over every unit of the artifact and returns the
// findings in artifact order.
//
// It never modifies the artifact. The result is a report.
func (c *Checker) Check(a *contracts.EditorialArtifact) Findings {
	if a == nil {
		return nil
	}
	var out Findings
	for _, u := range Parts(a) {
		out = append(out, c.CheckUnit(u)...)
	}
	return out
}

// CheckUnit runs every check over one part of the artifact.
// Usable reports whether the checker has source material to check against.
//
// It is the difference between "this text says nothing the sources contradict"
// and "there were no sources to contradict". A run whose research produced no
// text at all would otherwise have every number in its article flagged, and
// "17 does not appear in any source" is a misleading thing to tell an operator
// when the reason is that there are no sources — that is a data problem the
// verifier and the final check report, not a fabrication.
func (c *Checker) Usable() bool {
	return len(c.Sources.Texts) > 0
}

func (c *Checker) CheckUnit(u Unit) Findings {
	if u.Text == "" || !c.Usable() {
		return nil
	}
	mark := func(fs Findings) Findings {
		for i := range fs {
			fs[i].Field = u.Field
			fs[i].Post = u.Post
			if fs[i].Label == "" {
				fs[i].Label = u.Label
			}
		}
		return fs
	}
	out := CheckNumbers(u.Text, c.Sources)
	out = append(out, CheckUnits(u.Text, c.Sources)...)
	out = append(out, CheckNames(u.Text, c.Sources)...)
	out = append(out, CheckQuotes(u.Text, c.Sources)...)
	return mark(out)
}

// CheckLengthOver runs the length check over one part, separately because it
// is the only check that does not need the sources: it is a constraint of the
// destination, not a claim about the world.
func (c *Checker) CheckLengthOver(u Unit) Findings {
	return CheckLength(u.Text, c.Options.MaxPostGraphemes, u.Field, u.Post, u.Label)
}

// Parts splits an artifact into the parts worth checking, in reading order.
//
// The title is checked as its own unit: a headline inventing a name is the
// most read sentence in the article and the one a model reaches for first.
func Parts(a *contracts.EditorialArtifact) []Unit {
	if a == nil {
		return nil
	}
	var out []Unit
	if t := trim(a.Title); t != "" {
		out = append(out, Unit{Field: FieldTitle, Post: -1, Text: t})
	}
	if b := trim(a.Body); b != "" {
		out = append(out, Unit{Field: FieldBody, Post: -1, Text: b})
	}
	for _, s := range a.Sections {
		if t := trim(s.Body); t != "" {
			out = append(out, Unit{Field: FieldSection, Post: -1, Label: s.Title, Text: t})
		}
	}
	for i, p := range a.Posts {
		if t := trim(p.Body); t != "" {
			out = append(out, Unit{Field: FieldPost, Post: i, Text: t})
		}
	}
	return out
}

// trim reports the text as-is when it has content, and the empty string when
// it is only whitespace. A whitespace-only part is not a claim about anything.
func trim(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return s
}
