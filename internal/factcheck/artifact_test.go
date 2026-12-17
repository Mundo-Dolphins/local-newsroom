package factcheck

import (
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/contracts"
)

// testArtifact is a thread plus an article over the wire sources, with one
// invented number and one invented name planted in it.
func testArtifact() *contracts.EditorialArtifact {
	return &contracts.EditorialArtifact{
		Title:    "Tua Tagovailoa returns for the Broncos game",
		Body:     "Miami trailed by 14 points and Kyle McCord threw twice.",
		Sections: []contracts.Section{{Order: 0, Title: "The drive", Body: "Denver scored on an 11-play drive."}},
		Posts: []contracts.Post{
			{Order: 0, Body: "Final 26-9."},
			{Order: 1, Body: "Tua Tagovailoa was 8 of 20."},
		},
	}
}

// TestChecker_ReportsEveryPartOfTheArtifact is the acceptance requirement that
// the checks run over each post of a thread and over the article, and that a
// finding says where it was found.
func TestChecker_ReportsEveryPartOfTheArtifact(t *testing.T) {
	src := Sources{Texts: []string{
		"Final 26-9, 2 of 14 on third downs, 53 tackles. Denver Broncos 41 - Miami Dolphins 10",
	}}
	c := New(src, Options{})

	got := c.Check(testArtifact())

	// The title is checked too: it is the most read sentence in the run.
	haveField := map[Field]int{}
	for _, f := range got {
		haveField[f.Field]++
	}
	for _, want := range []Field{FieldTitle, FieldBody, FieldSection, FieldPost} {
		if haveField[want] == 0 {
			t.Errorf("no finding for field %q; findings: %v", want, got)
		}
	}
}

// TestChecker_AttributesThePostIndex is what lets a review surface show a
// finding against the post that invented the number.
func TestChecker_AttributesThePostIndex(t *testing.T) {
	src := Sources{Texts: []string{"Final 26-9, 53 tackles."}}
	c := New(src, Options{})

	var found bool
	for _, f := range c.Check(testArtifact()) {
		if f.Field == FieldPost && f.Post == 1 {
			found = true
		}
	}
	if !found {
		t.Error("the invented number in post 2 was not attributed to post index 1")
	}

	// Post 1 of the thread is clean, and must stay silent.
	for _, f := range c.CheckUnit(Unit{Field: FieldPost, Post: 0, Text: "Final 26-9."}) {
		t.Errorf("clean post produced a finding: %v", f)
	}
}

// TestChecker_NeverModifiesTheArtifact is the guarantee that the checker is
// evidence rather than another author: whatever it finds, the text is the text
// it was given.
func TestChecker_NeverModifiesTheArtifact(t *testing.T) {
	a := testArtifact()
	before := *a

	c := New(Sources{}, Options{MaxPostGraphemes: 5})
	c.Check(a)

	if a.Title != before.Title || a.Body != before.Body {
		t.Error("the checker modified the artifact")
	}
	if len(a.Posts) != len(before.Posts) {
		t.Fatalf("posts went from %d to %d", len(before.Posts), len(a.Posts))
	}
	for i := range a.Posts {
		if a.Posts[i].Body != before.Posts[i].Body {
			t.Errorf("post %d was modified", i)
		}
	}
}

// TestChecker_LengthIsACeilingOfTheDestinationNotAClaimAboutTheWorld is why
// the length check is separate: it does not need the sources.
func TestChecker_LengthIsACeilingOfTheDestinationNotAClaimAboutTheWorld(t *testing.T) {
	clean := Unit{Field: FieldPost, Post: 0, Text: "Final 26-9."}

	// No ceiling configured means no claim about length, so nothing is
	// reported: a run that has not decided a limit is not asserting one.
	if got := New(Sources{}, Options{}).CheckLengthOver(clean); !got.IsEmpty() {
		t.Errorf("got %q, want silence with no ceiling", spans(got))
	}

	over := New(Sources{}, Options{MaxPostGraphemes: 5})
	got := over.CheckLengthOver(clean)
	if len(got) != 1 {
		t.Fatalf("got %q, want exactly one finding", got)
	}
	if got[0].Check != Length {
		t.Errorf("check = %q, want %q", got[0].Check, Length)
	}

	// The length check does not run inside Check, because it is not a check
	// over the sources; the caller decides when to apply a ceiling.
	for _, f := range New(Sources{}, Options{MaxPostGraphemes: 1}).Check(clean2()) {
		if f.Check == Length {
			t.Error("Check applied a length ceiling; that is CheckLengthOver's job")
		}
	}
}

func clean2() *contracts.EditorialArtifact {
	return &contracts.EditorialArtifact{Title: "Final 26-9"}
}

// TestParts_SplitsAnArticleIntoWhatIsWorthChecking documents the reading order
// a review surface shows findings in.
func TestParts_SplitsAnArticleIntoWhatIsWorthChecking(t *testing.T) {
	got := Parts(testArtifact())
	if len(got) != 5 {
		t.Fatalf("got %d units, want 5: %v", len(got), got)
	}
	want := []Field{FieldTitle, FieldBody, FieldSection, FieldPost, FieldPost}
	for i, u := range got {
		if u.Field != want[i] {
			t.Errorf("unit %d is %q, want %q", i, u.Field, want[i])
		}
	}
	if got[3].Post != 0 || got[4].Post != 1 {
		t.Errorf("post indexes are %d and %d, want 0 and 1", got[3].Post, got[4].Post)
	}
	if got[2].Label != "The drive" {
		t.Errorf("section label = %q, want %q", got[2].Label, "The drive")
	}
}

// TestParts_SkipsEmptyParts keeps a whitespace-only section from producing a
// finding about nothing.
func TestParts_SkipsEmptyParts(t *testing.T) {
	a := &contracts.EditorialArtifact{
		Title:    "",
		Body:     "   ",
		Sections: []contracts.Section{{Title: "Empty", Body: "\n\t "}},
		Posts:    []contracts.Post{{Body: "Real."}},
	}
	got := Parts(a)
	if len(got) != 1 {
		t.Fatalf("got %d units, want 1: %v", len(got), got)
	}
	if got[0].Field != FieldPost {
		t.Errorf("field = %q, want %q", got[0].Field, FieldPost)
	}
}

// TestParts_HandlesANilArtifact is the guard a caller that read a run directory
// needs: a missing artifact is not a panic.
func TestParts_HandlesANilArtifact(t *testing.T) {
	if got := Parts(nil); got != nil {
		t.Errorf("got %v, want nil", got)
	}
	c := New(Sources{}, Options{})
	if got := c.Check(nil); !got.IsEmpty() {
		t.Errorf("got %v, want no findings", got)
	}
}

// TestFinding_StringNamesThePart is what a log line shows.
func TestFinding_StringNamesThePart(t *testing.T) {
	tests := []struct {
		finding Finding
		want    string
	}{
		{Finding{Check: Numbers, Field: FieldBody, Post: -1, Span: "14", Message: "14 does not appear in any source"},
			"numbers: 14 does not appear in any source [body]"},
		{Finding{Check: Names, Field: FieldPost, Post: 1, Span: "Tua Tagovailoa", Message: "x"},
			"names: x [post 2]"},
		{Finding{Check: Length, Field: FieldSection, Post: -1, Label: "The drive", Message: "x"},
			"length: x [section \"The drive\"]"},
	}
	for _, tt := range tests {
		if got := tt.finding.String(); got != tt.want {
			t.Errorf("String() = %q, want %q", got, tt.want)
		}
	}
}

// TestFindings_ByCheckGroupsTheFindings is how a surface lists them.
func TestFindings_ByCheckGroupsTheFindings(t *testing.T) {
	fs := Findings{
		{Check: Numbers, Span: "a"},
		{Check: Names, Span: "b"},
		{Check: Numbers, Span: "c"},
	}
	got := fs.ByCheck()
	if len(got[Numbers]) != 2 || got[Numbers][0].Span != "a" {
		t.Errorf("numbers group = %v, want [a c]", spans(got[Numbers]))
	}
	if len(got[Names]) != 1 {
		t.Errorf("names group = %v, want [b]", spans(got[Names]))
	}
	if !Findings(nil).IsEmpty() {
		t.Error("nil findings are not empty")
	}
}

// TestGraphemeCount counts what a platform counts: a flag is one character,
// not the five or seven code points it took.
func TestGraphemeCount(t *testing.T) {
	tests := []struct {
		name string
		text string
		want int
	}{
		{"plain", "abc", 3},
		{"empty", "", 0},
		{"an accent as one code point", "café", 4},
		{"an accent as base plus combining mark", "cafe\u0301", 4},
		{"a flag", "🇺🇸", 1},
		{"a family emoji", "👨‍👩‍👧‍👦", 1},
		{"a skin tone modifier", "👍🏽", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := GraphemeCount(tt.text); got != tt.want {
				t.Errorf("GraphemeCount(%q) = %d, want %d (runes: %d)", tt.text, got, tt.want, RuneCount(tt.text))
			}
		})
	}
}

// TestGraphemeCount_DiffersFromRunesIsTheReasonItExists: counting code points
// would under-count every emoji, which is how a post gets rejected by the
// platform after the newsroom thought it fit.
func TestGraphemeCount_DiffersFromRunesIsTheReasonItExists(t *testing.T) {
	text := "🇺🇸🇪🇸🇫🇷"
	if GraphemeCount(text) == RuneCount(text) {
		t.Fatalf("flags are single graphemes made of several runes; got %d for both", GraphemeCount(text))
	}
	if got, want := GraphemeCount(text), 3; got != want {
		t.Errorf("GraphemeCount = %d, want %d", got, want)
	}
	if got, want := RuneCount(text), 6; got != want {
		t.Errorf("RuneCount = %d, want %d", got, want)
	}
}

// TestOptions_NameExceptionsAreAddedNotReplaced keeps a caller's exception
// from wiping out the built-in ones.
func TestOptions_NameExceptionsAreAddedNotReplaced(t *testing.T) {
	c := New(Sources{NameExceptions: []string{"Team A"}}, Options{NameExceptions: []string{"Team B"}})
	if !contains(c.Sources.NameExceptions, "Team A") || !contains(c.Sources.NameExceptions, "Team B") {
		t.Errorf("exceptions = %v, want both", c.Sources.NameExceptions)
	}
	// A built-in exception still silences its own phrase.
	if got := CheckNames("The Miami Dolphins won.", c.Sources); !got.IsEmpty() {
		t.Errorf("got %q, want silence", spans(got))
	}
}

func contains(hay []string, needle string) bool {
	for _, h := range hay {
		if h == needle {
			return true
		}
	}
	return false
}
