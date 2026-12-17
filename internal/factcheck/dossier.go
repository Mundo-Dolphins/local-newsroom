package factcheck

import (
	"github.com/Mundo-Dolphins/local-newsroom/internal/researcher"
)

// SourcesFromDossier builds the checkable source material from the dossier the
// run produced.
//
// # What counts as a source, and what does not
//
// Only text the run *read* is included: the excerpts the researcher lifted out
// of the fetched documents, the context around each excerpt, and each document
// title. The context matters as much as the excerpt here, because the unit
// check windows on a sentence and the sentence often starts before the excerpt
// does.
//
// The researcher's own ClaimContext is deliberately EXCLUDED. It is a
// paraphrase of the claim by the same model that wrote the claim, so a number
// "backed" by it is backed by nothing: the check would confirm the model with
// itself, which is the exact failure this package exists to catch. Evidence
// excerpts are quoted text; ClaimContext is opinion about quoted text.
//
// # Who spoke
//
// The names come from the documents' authors, which is the only place the
// dossier records a person. A run that knows more (a press conference
// transcript naming its speakers, for instance) passes them as speakers, and
// they are added rather than replaced.
func SourcesFromDossier(d *researcher.ResearchDossier, speakers ...string) Sources {
	src := Sources{}
	if d == nil {
		return src
	}

	// The documents the run fetched, by title and by author.
	for i := range d.Sources {
		s := &d.Sources[i]
		if t := s.Title; t != "" {
			src.Texts = append(src.Texts, t)
		}
		if a := s.Author; a != "" {
			src.Names = append(src.Names, a)
		}
	}

	// The excerpts the claims rest on, with their surrounding context.
	for i := range d.Claims {
		for j := range d.Claims[i].Evidence {
			ev := &d.Claims[i].Evidence[j]
			for k := range ev.Excerpts {
				ex := &ev.Excerpts[k]
				text := ex.ContextBefore + " " + ex.Text + " " + ex.ContextAfter
				src.Texts = append(src.Texts, text)
			}
		}
	}

	for _, s := range speakers {
		if s != "" {
			src.Names = append(src.Names, s)
		}
	}
	return src
}
