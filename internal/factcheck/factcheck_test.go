package factcheck

import (
	"strings"
	"testing"
)

// The sources used throughout: an English wire story about a Dolphins game,
// which is the shape the real pipeline produces. The artifact may be written
// in Spanish or in English against them.
var wireSources = Sources{Texts: []string{
	"J.Allen pass short right to K.Shakir for 12 yards. Buffalo had 37 minutes of possession and Miami 23.",
	"Final 26-9, 2 of 14 on third downs, 53 tackles, 3 interceptions, 1 sack, 4 drops and 4,038 snaps.",
	"Denver Broncos 41 - Miami Dolphins 10",
	"The rookies played 4,038 snaps in 10 weeks: Taaffe 580, Rodriguez 594, Johnson 576. Michael Taaffe has 3 INT.",
	"Hafley said the team improves. K.McCord pass deep left to J.Waddle.",
}}

// spans extracts the offending spans, which is what a table-driven test wants
// to compare: the message is derived from the span and adds no information.
func spans(fs Findings) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Span
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestCheckNumbers_CoversTheCasesThatMatter is the acceptance list for the
// number check: what is backed, what is not, and what is deliberately not a
// claim.
func TestCheckNumbers_CoversTheCasesThatMatter(t *testing.T) {
	src := Sources{Texts: []string{
		"J.Allen pass short right to K.Shakir for 12 yards. Final 26-9, 3.5 sacks, 51% completion",
	}}

	tests := []struct {
		name string
		text string
		want []string
	}{
		// A number backed by a source stays silent.
		{"a score the source has", "They won 26-9 at home.", nil},
		{"a decimal with a comma", "He had 3,5 sacks.", nil},
		{"a decimal with a point", "He had 3.5 sacks.", nil},
		{"a percentage with a space", "He completed 51 % of his passes.", nil},
		{"a percentage without", "He completed 51% of his passes.", nil},
		{"yards", "A 12-yard pass.", nil},

		// A number no source has is reported.
		{"an invented score", "They won 27-9 at home.", []string{"27-9"}},
		{"a lone invented number", "They scored 31 points.", []string{"31"}},
		{"an invented decimal", "He had 4,5 sacks.", []string{"4,5"}},
		{"an invented percentage", "He completed 52% of his passes.", []string{"52%"}},

		// A date, a time and a year after a month are not claims.
		// A label is not a quantity: these were found by tests that failed
		// on correct text.
		{"an ISO date", "It was published 2024-01-10.", nil},
		{"a quarter label", "The project will be completed by Q2.", nil},
		{"a half label", "Results are due in H1.", nil},

		{"a date", "On 20 November they played.", nil},
		{"an abbreviated date", "On 20 nov they played.", nil},
		{"a time", "It starts at 19:00.", nil},
		{"a year after a month", "On 20 November 2031 it happened.", nil},

		// A side of a score counts as known, because the artifact may quote
		// one side and the source only has the pair.
		{"one side of a score", "They scored 9 points.", nil},

		// The same invented number twice is reported once.
		{"reported once", "27-9 and then 27-9 again.", []string{"27-9"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := spans(CheckNumbers(tt.text, src))
			if !equalStrings(got, tt.want) {
				t.Fatalf("CheckNumbers(%q) = %q, want %q", tt.text, got, tt.want)
			}
		})
	}
}

// TestCheckNumbers_DriveScoreWithTheTeamBetweenTheNumbers covers a score the
// source writes with the team in the middle ("DEN 3 - MIA 0"), which the
// number regex reads as three separate numbers.
func TestCheckNumbers_DriveScoreWithTheTeamBetweenTheNumbers(t *testing.T) {
	src := Sources{Texts: []string{
		"Serie 1 · DEN · Q1 · 11 plays, 49 yards, 5:16 · Field Goal · DEN 3 - MIA 0",
		"Final (ESPN): Denver Broncos 41 - Miami Dolphins 10 (41-10)",
	}}

	silent := []string{
		"Denver made the field goal, making it 3-0.",
		"Miami were level at 0-3.",
		"Deno*** ahead 41-10.",
	}
	for _, text := range silent {
		if got := spans(CheckNumbers(text, src)); len(got) != 0 {
			t.Errorf("%q: got %q, want silence", text, got)
		}
	}

	// 6 is in no source and must be reported.
	if got := spans(CheckNumbers("Deno*** ahead 6-3.", src)); !equalStrings(got, []string{"6-3"}) {
		t.Errorf("got %q, want [6-3]", got)
	}
}

// TestCheckNumbers_APostWithNoNumbersStaysSilent is the acceptance case for a
// post that makes no numeric claim at all.
func TestCheckNumbers_APostWithNoNumbersStaysSilent(t *testing.T) {
	text := "The coach spoke about the defence and the weather."
	if got := CheckNumbers(text, wireSources); !got.IsEmpty() {
		t.Errorf("got %q, want no findings", spans(got))
	}
	if got := CheckUnits(text, wireSources); !got.IsEmpty() {
		t.Errorf("got %q, want no findings", spans(got))
	}
}

// TestCheckNumbers_ASubstringDoesNotBackANumber guards the difference between
// containing a number and stating it: a source saying 126 does not back an
// artifact saying 26, even though "26" is inside "126".
func TestCheckNumbers_ASubstringDoesNotBackANumber(t *testing.T) {
	src := Sources{Texts: []string{"He ran for 126 yards."}}
	if got := spans(CheckNumbers("He ran for 26 yards.", src)); !equalStrings(got, []string{"26"}) {
		t.Fatalf("got %q, want [26]", got)
	}
	// The real number stays silent, which shows the source was read.
	if got := CheckNumbers("He ran for 126 yards.", src); !got.IsEmpty() {
		t.Errorf("got %q, want silence", spans(got))
	}
}

// TestCheckUnits_IsTheCaseThatJustifiedTheTicket is the fabrication the
// deterministic check exists to catch.
//
// The source says «2 of 14 on third downs». An article saying «trailing by 14
// points» repeats a number that IS in the source, so the number check is
// silent — and a language model asked whether the two agree is persuaded that
// they do. The unit check is what catches it: 14 is not stated as points
// anywhere.
func TestCheckUnits_IsTheCaseThatJustifiedTheTicket(t *testing.T) {
	src := Sources{Texts: []string{
		"Final 26-9, 2 of 14 on third downs, 53 tackles.",
	}}

	const artifact = "Miami trailed by 14 points."
	if got := CheckNumbers(artifact, src); !got.IsEmpty() {
		t.Fatalf("the number check spoke: %q — it must stay silent, 14 is in the source", spans(got))
	}
	got := CheckUnits(artifact, src)
	if len(got) != 1 {
		t.Fatalf("got %q, want exactly one finding", spans(got))
	}
	if got[0].Check != Units {
		t.Errorf("check = %q, want %q", got[0].Check, Units)
	}
	if got[0].Unit != "points" {
		t.Errorf("unit = %q, want points", got[0].Unit)
	}
	if !strings.Contains(got[0].Message, "14 points") {
		t.Errorf("message %q does not name the quantity", got[0].Message)
	}
}

// TestCheckUnits_CoversTheCasesThatMatter is the acceptance list for the unit
// check, in both languages.
func TestCheckUnits_CoversTheCasesThatMatter(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []string
	}{
		// Backed by an English source, written in Spanish.
		{"yards", "Un pase de 12 yardas a Shakir.", nil},
		{"minutes", "Buffalo controló 37 minutos de balón.", nil},
		{"tackles", "Sumó 53 placajes en el partido.", nil},
		{"interceptions", "Consiguió 3 intercepciones.", nil},
		{"drops written with an accent", "Acusó 4 caídas.", nil},
		{"drops written without", "Acusó 4 caidas.", nil},
		{"snaps", "Los novatos suman 4.038 snaps.", nil},
		{"INT", "Sumó 3 INT en el año.", nil},

		// Backed by an English source, written in English.
		{"yards in English", "A 12-yard pass to Shakir.", nil},
		{"tackles in English", "He made 53 tackles.", nil},

		// Reported.
		// Reported. The span is the text as written: the hyphen is part of
		// what the artifact says.
		{"yards invented", "A 15-yard pass.", []string{"15 yard"}},
		{"yards invented, unhyphenated", "A pass of 15 yards.", []string{"15 yards"}},
		{"two claims in one text", "50 tackles and 3 yards.", []string{"50 tackles", "3 yards"}},

		// A side of a score backs any unit: a score is points.
		{"a score side backs any unit", "They scored 10 points in Denver.", nil},

		// A unit the sources never name is not checked at all. «2
		// conversions» over «2 of 14 on third downs» is correct, and no word
		// of that source says conversion.
		{"a unit no source names", "2 conversions on 14 third downs.", nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := spans(CheckUnits(tt.text, wireSources))
			if !equalStrings(got, tt.want) {
				t.Fatalf("CheckUnits(%q) = %q, want %q", tt.text, got, tt.want)
			}
		})
	}
}

// TestCheckUnits_WindowsOnTheSentenceNotOnAByteWindow is the acceptance case
// that says why the window is a sentence.
//
// This source lists its figures in ONE sentence. A byte window around 576
// holds "Johnson 576" and neither the word "snaps" nor enough context to find
// it, so a window would flag a figure the source states plainly. The sentence
// does contain the word, so it stays silent.
func TestCheckUnits_WindowsOnTheSentenceNotOnAByteWindow(t *testing.T) {
	src := Sources{Texts: []string{
		"The rookies played 4,038 snaps in 10 weeks: Taaffe 580, Rodriguez 594, Johnson 576.",
	}}

	silent := []string{
		"Taaffe played 580 snaps.",
		"Rodriguez played 594 snaps.",
		"Johnson played 576 snaps.",
		"The rookies played 4,038 snaps.",
	}
	for _, text := range silent {
		if got := spans(CheckUnits(text, src)); len(got) != 0 {
			t.Errorf("%q: got %q, want silence — the sentence names the unit", text, got)
		}
	}

	// A unit the sentence does not name is still reported.
	if got := spans(CheckUnits("Taaffe played 580 yards.", src)); !equalStrings(got, []string{"580 yards"}) {
		t.Errorf("got %q, want [580 yards]", got)
	}
}

// TestCheckUnits_ACommaDoesNotEndASentence is the reason the sentence scan
// ignores commas: a source lists its figures separated by commas inside one
// sentence, and cutting at a comma is exactly the byte window this check
// exists to avoid.
func TestCheckUnits_ACommaDoesNotEndASentence(t *testing.T) {
	src := Sources{Texts: []string{
		"He had 53 tackles, 3 interceptions and 4 drops, all season highs.",
	}}
	for _, text := range []string{"53 placajes", "3 intercepciones", "4 caídas"} {
		if got := CheckUnits(text, src); !got.IsEmpty() {
			t.Errorf("%q: got %q, want silence", text, spans(got))
		}
	}
}

// TestCheckNames_CoversTheCasesThatMatter.
func TestCheckNames_CoversTheCasesThatMatter(t *testing.T) {
	src := Sources{
		Texts: []string{"K.McCord pass deep left to J.Waddle. Hafley said the team improves. J.Peña ran."},
		Names: []string{"Jaylen Waddle"},
	}

	tests := []struct {
		name string
		text string
		want []string
	}{
		{"a name the run knows", "Jaylen Waddle caught the pass.", nil},
		{"an initial and a surname", "Kyle McCord threw long.", nil},
		{"a unicode surname", "Juan Peña ran.", nil},
		{"an initial in the source", "J.Waddle caught it.", nil},

		{"a wrong initial", "Tua McCord threw long.", []string{"Tua McCord"}},
		{"a wrong unicode initial", "Luis Peña ran.", []string{"Luis Peña"}},
		{"an invented name", "Tua Tagovailoa was out.", []string{"Tua Tagovailoa"}},
		{"a name after an opener", "While Tua Tagovailoa watched.", []string{"Tua Tagovailoa"}},

		// A sentence opener before a known name is not part of the name.
		{"Según Hafley", "Según Hafley, el equipo mejora.", nil},
		{"Además Hafley", "Además Hafley dijo que sí.", nil},
		{"Tras McCord", "Tras McCord hubo cambios.", nil},
		{"Mientras Kyle McCord", "Mientras Kyle McCord lanzaba.", nil},

		// Teams, stadiums, leagues and weekdays are not people.
		{"a team and a stadium", "The Miami Dolphins played at Hard Rock Stadium.", nil},
		{"a division and a league", "They lead the AFC East in the NFL.", nil},
		{"a broadcast slot", "They play Monday Night Football.", nil},
		{"a weekday", "It happened on Monday.", nil},
		{"a month after a day", "On 3 July it happened.", nil},

		// A single capitalised word is never a person.
		{"a lone capital", "Miami was great.", nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := spans(CheckNames(tt.text, src))
			if !equalStrings(got, tt.want) {
				t.Fatalf("CheckNames(%q) = %q, want %q", tt.text, got, tt.want)
			}
		})
	}
}

// TestCheckNames_ACustomExceptionIsHonoured covers the newsroom that writes
// about a team the built-in list does not know.
func TestCheckNames_ACustomExceptionIsHonoured(t *testing.T) {
	src := Sources{NameExceptions: []string{"Jacksonville Jaguars"}}
	if got := CheckNames("Against the Jacksonville Jaguars.", src); !got.IsEmpty() {
		t.Errorf("got %q, want silence", spans(got))
	}

	// Without the exception the same text is reported, which proves the
	// exception is what silenced it.
	if got := spans(CheckNames("Against the Jacksonville Jaguars.", Sources{})); !equalStrings(got, []string{"Jacksonville Jaguars"}) {
		t.Errorf("got %q, want [Jacksonville Jaguars]", got)
	}
}

// TestCheckQuotes_CoversTheCasesThatMatter.
func TestCheckQuotes_CoversTheCasesThatMatter(t *testing.T) {
	// The source deliberately does NOT contain the short quoted phrase: a
	// fixture that happens to contain it would pass with the minimum removed.
	src := Sources{Texts: []string{`Hafley: "We have to play better football on Sundays, period." The film club meets weekly.`}}

	tests := []struct {
		name string
		text string
		want []string
	}{
		// A quote of two words is a term of art, not a quotation.
		{"a short quote", `He goes to "night school" on Tuesdays.`, nil},

		{"a literal quote", `He said: "we have to play better football on Sundays".`, nil},
		{"a quote across quote styles", `He said: «We have to play better football on Sundays».`, nil},

		{"an invented quote", `He said: "we are going to win every remaining game".`, []string{"we are going to win every remaining game"}},
		{"an invented quote in curly marks", `He said: “we are going to win every remaining game”.`, []string{"we are going to win every remaining game"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := spans(CheckQuotes(tt.text, src))
			if !equalStrings(got, tt.want) {
				t.Fatalf("CheckQuotes(%q) = %q, want %q", tt.text, got, tt.want)
			}
		})
	}
}

// TestCheckQuotes_IgnoresCaseAndSpacing is why a quotation matches a source
// that punctuated it differently.
func TestCheckQuotes_IgnoresCaseAndSpacing(t *testing.T) {
	src := Sources{Texts: []string{`He said: "  We HAVE to   play better, period."`}}
	if got := CheckQuotes(`He said: "we have to play better, period."`, src); !got.IsEmpty() {
		t.Errorf("got %q, want silence", spans(got))
	}
}

// TestEverythingStaysSilentOnAnEmptySourceIsNotTrue is the counterweight to
// the silence tests: with no sources at all, a check is not allowed to pass
// everything either, or it would be silent by being useless.
func TestFindingsAreReportedWhenTheSourcesAreEmpty(t *testing.T) {
	empty := Sources{}
	text := "Tua Tagovailoa threw for 400 yards and said: \"we will win the Super Bowl\"."

	if got := CheckNumbers(text, empty); len(got) == 0 {
		t.Error("CheckNumbers stayed silent with no sources")
	}
	if got := CheckUnits(text, empty); len(got) == 0 {
		t.Error("CheckUnits stayed silent with no sources")
	}
	if got := CheckNames(text, empty); len(got) == 0 {
		t.Error("CheckNames stayed silent with no sources")
	}
	if got := CheckQuotes(text, empty); len(got) == 0 {
		t.Error("CheckQuotes stayed silent with no sources")
	}
}
