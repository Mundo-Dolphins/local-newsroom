// Package factcheck is the deterministic check over what an article says.
//
// # Why it exists
//
// The pipeline's other net is a language model asked whether the artifact
// follows from the sources. A model judging a model agrees far too readily:
// an article saying «trailing by 14 points» went through against a source that
// only said «2 of 14 on third downs», because 14 IS in the source and a model
// persuaded itself the two agreed.
//
// A number is either in the sources or it is not. That question does not need
// a model, and it does not need a network — which is what makes it worth
// asking *before* the expensive one is paid for.
//
// # What it is not
//
// It is not an editor. The checks here match prose with regular expressions,
// so they are wrong sometimes: a name a source spelled differently is a false
// positive. That is why the package reports and never rewrites — a checker
// that edits the text it is auditing has stopped being evidence and become
// another author — and why turning a finding into a failed run is the
// newsroom's decision, not this package's.
package factcheck

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Check names one of the deterministic checks.
type Check string

const (
	// Numbers is "is this number in the sources at all".
	Numbers Check = "numbers"
	// Units is "is this number stated as THIS quantity".
	Units Check = "units"
	// Names is "does the run know this person".
	Names Check = "names"
	// Quotes is "did anyone actually say this".
	Quotes Check = "quotes"
	// Length is "is this post within the ceiling". It is the one check that is
	// not about the sources: it is a constraint of the destination.
	Length Check = "length"
)

// String is the check's name, used in finding codes and warnings.
func (c Check) String() string { return string(c) }

// Field is which part of an artifact a finding was found in.
type Field string

const (
	FieldTitle   Field = "title"
	FieldBody    Field = "body"
	FieldSection Field = "section"
	FieldPost    Field = "post"
)

// String is the part's name.
func (f Field) String() string { return string(f) }

// Sources is everything the run read that a claim can be checked against.
type Sources struct {
	// Texts are the passages the run actually read: fetched excerpts with
	// their surrounding context, and document titles.
	Texts []string

	// Names are the people the run knows about — the authors of the sources,
	// and any speaker a caller adds.
	Names []string

	// NameExceptions are capitalised phrases that are not people: teams,
	// stadiums, leagues and broadcasts. The built-in list always applies;
	// these are added to it.
	NameExceptions []string
}

// Finding is one thing the sources do not back.
//
// The JSON names are the artifact's contract: the review surface reads this
// file to show findings per part of the article, and it should not have to know
// the Go field names to do it.
type Finding struct {
	// Check is which check found it.
	Check Check `json:"check"`

	// Field is which part of the artifact it was found in.
	Field Field `json:"field"`

	// Post is the 0-based post index, or -1 when the finding is not in a post.
	Post int `json:"post"`

	// Label names the part when an index alone would not ("The drive").
	Label string `json:"label,omitempty"`

	// Span is the text at the centre of the finding: the number, the
	// quantity, the name, the quotation.
	Span string `json:"span"`

	// Unit is the unit word when the check is about a quantity.
	Unit string `json:"unit,omitempty"`

	// Message explains the finding.
	Message string `json:"message"`
}

// String renders the finding as one line: what was found, and where.
func (f Finding) String() string {
	return f.Check.String() + ": " + f.Message + " " + f.where()
}

// where names the part of the artifact, for a log line or a warning.
func (f Finding) where() string {
	switch f.Field {
	case FieldTitle:
		return "[title]"
	case FieldSection:
		if f.Label == "" {
			return "[section]"
		}
		return fmt.Sprintf("[section %q]", f.Label)
	case FieldPost:
		// 1-based: an operator counts posts from one, and the artifact keeps
		// the 0-based index for indexing.
		return fmt.Sprintf("[post %d]", f.Post+1)
	default:
		return "[body]"
	}
}

// Findings is a run of the checks over one artifact.
type Findings []Finding

// IsEmpty reports whether nothing was found.
func (fs Findings) IsEmpty() bool { return len(fs) == 0 }

// ByCheck groups the findings by the check that produced them.
func (fs Findings) ByCheck() map[Check]Findings {
	out := map[Check]Findings{}
	for _, f := range fs {
		out[f.Check] = append(out[f.Check], f)
	}
	return out
}

var (
	// numberRe matches a number as it is written: decimals with either
	// separator, ranges and scores ("26-9"), and percentages with or without
	// the space.
	numberRe = regexp.MustCompile(`\d+(?:[.,]\d+)?(?:[-–]\d+(?:[.,]\d+)?)*(?:\s?%)?`)

	// scoreTeamRe matches a score written with the team between the numbers
	// ("DEN 3 - MIA 0", "Denver Broncos 41 - Miami Dolphins 10"), which the
	// number regex reads as two numbers and a name.
	scoreTeamRe = regexp.MustCompile(`(\d+)\s*[-–]\s*[A-Za-z][A-Za-z .']{0,24}?\s+(\d+)`)

	// isoDateRe matches a calendar date, which is not a claim.
	isoDateRe = regexp.MustCompile(`^\d{4}-\d{1,2}-\d{1,2}$`)

	// monthNames are the months in both languages, because the sources arrive
	// in English and the artifact may be written in either.
	monthNames = "enero|febrero|marzo|abril|mayo|junio|julio|agosto|septiembre|setiembre|octubre|noviembre|diciembre|" +
		"january|february|march|april|june|july|august|september|october|november|december"

	// monthAbbrs are the abbreviations, in both languages.
	monthAbbrs = "(?:ene|feb|mar|abr|may|jun|jul|ago|sep|sept|set|oct|nov|dic|" +
		"jan|feb|mar|apr|jun|jul|aug|sep|sept|oct|nov|dec)"

	// dateAfterRe is what follows a day number in a date ("de noviembre",
	// "November", "nov"). The "de" is Spanish; the month is either language.
	dateAfterRe = regexp.MustCompile(`(?i)^\s+(?:de\s+)?(?:` + monthNames + `|` + monthAbbrs + `)\b`)

	// yearBeforeRe is a year written after a month ("de noviembre de", "November").
	yearBeforeRe = regexp.MustCompile(`(?i)\b(?:` + monthNames + `)(?:\s+de)?\s+$`)

	// monthContext is a month name right after "de " or a day number.
	monthContext = regexp.MustCompile(`(?i)(?:\bde|\d)\s+$`)

	// monthWordRe is a bare month name.
	monthWordRe = regexp.MustCompile(`(?i)^(?:` + monthNames + `)$`)

	// wordRe matches a word, including the ones written with an internal
	// capital or an apostrophe ("K.McCord", "O'Brien").
	wordRe = regexp.MustCompile(`[\p{L}][\p{L}'’\-]*`)

	// quoteRes are the quotation marks, in the three styles a wire story uses.
	quoteRes = []*regexp.Regexp{
		regexp.MustCompile(`«([^»]+)»`),
		regexp.MustCompile(`“([^”]+)”`),
		regexp.MustCompile(`"([^"]+)"`),
	}
)

// minQuoteWords is the number of words below which a quoted passage is a term
// of art rather than a quotation. «night school» is a phrase in quotation
// marks; a source does not have to contain it.
const minQuoteWords = 3

// normNumber canonicalises a number so "3,5" and "3.5" are the same claim, and
// "4,038" and "4.038" are the same claim.
//
// A separator followed by exactly three digits is a thousands separator, which
// is what makes the Spanish «4.038 snaps» and the English «4,038 snaps» one
// number; anything else is a decimal comma. A score keeps its dash: "27-9" is
// one claim, not two.
func normNumber(s string) string {
	s = strings.ReplaceAll(s, "–", "-")
	s = strings.TrimSpace(s)
	s = strings.TrimSpace(strings.TrimSuffix(s, "%"))
	if strings.Contains(s, "-") {
		return s
	}
	sep := strings.LastIndexAny(s, ".,")
	if sep < 0 {
		return s
	}
	if strings.Count(s, ".")+strings.Count(s, ",") == 1 && len(s)-sep-1 == 3 {
		return s[:sep] + s[sep+1:]
	}
	return strings.ReplaceAll(s, ",", ".")
}

// addNumber records a number; each part of a range or score ("26-9") also
// counts as known, because an artifact may quote a single side of a score.
func addNumber(set map[string]bool, tok string) {
	n := normNumber(tok)
	set[n] = true
	if strings.Contains(n, "-") {
		for _, part := range strings.Split(n, "-") {
			set[part] = true
		}
	}
}

// numberSet is every number the sources state, plus both orders of every score
// they write ("0-3" backs "DEN 3 - MIA 0").
func numberSet(src Sources) map[string]bool {
	set := map[string]bool{}
	for _, t := range src.Texts {
		for _, m := range numberRe.FindAllString(t, -1) {
			addNumber(set, m)
		}
		for _, sm := range scoreTeamRe.FindAllStringSubmatch(t, -1) {
			addNumber(set, sm[1]+"-"+sm[2])
			addNumber(set, sm[2]+"-"+sm[1])
		}
	}
	return set
}

// skipNumber reports whether the number at post[start:end] is not a claim: a
// date, a time, a period label, or part of an identifier.
//
// These were found by tests that failed on correct text. A run record is
// labelled "claim-001", a report is due "by Q2", and a publication date is
// "2024-01-10"; none of them is a fact about the world.
func skipNumber(post string, start, end int) bool {
	// A time: 19:00.
	if end < len(post) && post[end] == ':' && end+1 < len(post) && isDigit(post[end+1]) {
		return true
	}
	if start > 1 && post[start-1] == ':' && isDigit(post[start-2]) {
		return true
	}
	// An identifier or a label: claim-001, issue-247, v0.4, Q2, H1.
	if start > 0 {
		if r, _ := utf8.DecodeLastRuneInString(post[:start]); unicode.IsLetter(r) || r == '-' || r == '–' {
			return true
		}
	}
	// A calendar date.
	if isoDateRe.MatchString(post[start:end]) {
		return true
	}
	if dateAfterRe.MatchString(post[end:]) {
		return true
	}
	return yearBeforeRe.MatchString(post[:start])
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

// CheckNumbers returns one finding per number of the text that is in no source.
//
// A source containing "126" does not back an artifact saying "26", even though
// "26" is inside "126": the check compares numbers, not substrings.
func CheckNumbers(text string, src Sources) Findings {
	known := numberSet(src)
	var out Findings
	seen := map[string]bool{}
	for _, loc := range numberRe.FindAllStringIndex(text, -1) {
		m := strings.TrimSpace(text[loc[0]:loc[1]])
		if skipNumber(text, loc[0], loc[1]) {
			continue
		}
		n := normNumber(m)
		if known[n] || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, Finding{
			Check:   Numbers,
			Span:    m,
			Message: fmt.Sprintf("%s does not appear in any source", m),
		})
	}
	return out
}

// unitGroups are the quantities a text states with a unit. Each group lists
// the words that name it in Spanish and in English, because the sources arrive
// in English and the artifact may be written in either.
//
// Only units whose word carries the quantity belong here. «2 conversiones»
// over a source reading «2 of 14 on third downs» is correct, and no word of
// that source says *conversion* — so conversions stay out of the check rather
// than being flagged every run. A check that cries wolf about a correct
// sentence gets ignored, and then the real findings are ignored too.
var unitGroups = []string{
	"punto puntos point points",
	"yarda yardas yard yards",
	"minuto minutos minute minutes",
	"plazaje plazajes placajes tacleada tacleadas tackle tackles",
	"intercepcion intercepciones interception interceptions INT pick picks",
	"captura capturas sack sacks",
	"caida caidas caída caídas drop drops",
	"snap snaps",
	"gol goles goal goals",
}

var (
	// unitWords maps every word of every group to its group.
	unitWords = func() map[string]int {
		m := map[string]int{}
		for g, words := range unitGroups {
			for _, w := range strings.Fields(words) {
				m[foldAccents(strings.ToLower(w))] = g
			}
		}
		return m
	}()

	// unitRe matches a quantity written with its unit: «53 placajes», «12
	// yardas», «3 goals». English hyphenates the unit onto the number («a
	// 12-yard pass»), so the separator is optional — and the span is the text
	// as written, with the hyphen rendered as a space.
	unitRe = regexp.MustCompile(`(?i)\b(\d+(?:[.,]\d+)?)\s*-?\s*(\p{L}+)\b`)

	// unitStateRe[i] matches the words of the group i in a source.
	unitStateRe = func() []*regexp.Regexp {
		out := make([]*regexp.Regexp, len(unitGroups))
		for i, words := range unitGroups {
			alts := make([]string, 0, len(strings.Fields(words)))
			for _, w := range strings.Fields(words) {
				alts = append(alts, regexp.QuoteMeta(w))
			}
			out[i] = regexp.MustCompile(`(?i)\b(?:` + strings.Join(alts, "|") + `)\b`)
		}
		return out
	}()
)

// foldAccents makes «caídas» and «caidas» one key.
func foldAccents(s string) string {
	return strings.NewReplacer("á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ñ", "n").Replace(s)
}

// maxSentence is how far from a number of a source the word naming the
// quantity may be, in bytes. It bounds the scan; the sentence boundary is what
// normally stops it first.
const maxSentence = 200

// CheckUnits returns one finding per quantity of the text that the sources give
// the number for but not as that quantity.
//
// This is the check the ticket exists for. «Miami trailed by 14 points» over a
// source that says «2 of 14 on third downs»: 14 IS in the source, so
// CheckNumbers is right to stay silent, and a model asked whether the two
// agree is persuaded that they do. Here the number is only good if a source
// states it as points.
func CheckUnits(text string, src Sources) Findings {
	var out Findings
	seen := map[string]bool{}
	for _, loc := range unitRe.FindAllStringSubmatchIndex(text, -1) {
		num, word := text[loc[2]:loc[3]], text[loc[4]:loc[5]]
		g, ok := unitWords[foldAccents(strings.ToLower(word))]
		if !ok || skipNumber(text, loc[2], loc[3]) {
			continue
		}
		n := normNumber(num)
		key := fmt.Sprintf("%s|%d", n, g)
		if seen[key] {
			continue
		}
		seen[key] = true
		if statesQuantity(src.Texts, n, unitStateRe[g]) {
			continue
		}
		span := strings.TrimSpace(num) + " " + strings.TrimSpace(word)
		out = append(out, Finding{
			Check:   Units,
			Span:    span,
			Unit:    strings.TrimSpace(word),
			Message: fmt.Sprintf("%s is not stated as that quantity in any source", span),
		})
	}
	return out
}

// statesQuantity reports whether a source gives n as a quantity of that kind:
// the number and one of the group's words in the same sentence.
//
// Sentences, not a byte window, because a source lists its figures in ONE
// sentence («the rookies played 4,038 snaps: Taaffe 580, Rodriguez 594,
// Johnson 576»). A byte window around 576 holds neither the word "snaps" nor
// enough of the sentence to find it, and would flag a figure the source states
// plainly.
//
// A number written inside a score backs any unit: a score is points whatever
// the sentence says.
func statesQuantity(texts []string, n string, re *regexp.Regexp) bool {
	for _, text := range texts {
		for _, sm := range scoreTeamRe.FindAllString(text, -1) {
			if strings.Contains(sm, n) {
				return true
			}
		}
		for _, loc := range numberRe.FindAllStringIndex(text, -1) {
			tok := text[loc[0]:loc[1]]
			if strings.Contains(tok, "-") {
				// A side of a score backs any unit.
				for _, part := range strings.Split(tok, "-") {
					if normNumber(part) == n {
						return true
					}
				}
				continue
			}
			if normNumber(tok) != n {
				continue
			}
			if re.MatchString(quantityContext(text, loc[0], loc[1])) {
				return true
			}
		}
	}
	return false
}

// quantityContext is the sentence around a number of a source, bounded by
// maxSentence bytes on each side.
func quantityContext(text string, start, end int) string {
	from := start - maxSentence
	if from < 0 {
		from = 0
	}
	for i := start - 1; i >= from; i-- {
		if isSentenceEnd(text[i]) {
			from = i + 1
			break
		}
	}
	to := end + maxSentence
	if to > len(text) {
		to = len(text)
	}
	for i := end; i < to; i++ {
		if isSentenceEnd(text[i]) {
			to = i
			break
		}
	}
	return text[from:to]
}

// isSentenceEnd reports whether b closes a sentence. A comma does not: the
// sources list their figures separated by commas inside one sentence, and
// cutting at a comma is exactly the byte window this check exists to avoid.
func isSentenceEnd(b byte) bool {
	return b == '.' || b == ';' || b == '!' || b == '?' || b == '\n'
}

// word is a word of a text with its offsets, so a run of capitalised words can
// be traced back to the sentence that produced it.
type word struct {
	text       string
	start, end int
}

// isCapital reports whether a word starts with a capital letter.
func isCapital(w string) bool {
	for _, r := range w {
		return unicode.IsUpper(r)
	}
	return false
}

// sentenceOpeners are capitalised words that open a sentence and may precede a
// name ("Según Hafley", "While Tua Tagovailoa"); they are not part of the name.
var sentenceOpeners = map[string]bool{}

func init() {
	for _, w := range strings.Fields("según además tras mientras con para durante después antes luego ayer hoy " +
		"por sin ante desde hasta entonces también pero aunque cuando como si el la los las un una gracias contra " +
		"sobre entre ahora así tampoco incluso solo apenas anoche mañana esta este estos estas " +
		"while after although as because before during for from in since unless until when while with according") {
		sentenceOpeners[strings.ToLower(w)] = true
	}
}

// defaultNameExceptions are capitalised phrases that are not people. Teams,
// stadiums, divisions, broadcasts and weekdays: the words a sports desk writes
// with capitals that no source lists as a person.
var defaultNameExceptions = []string{
	"Miami Dolphins", "Hard Rock Stadium", "Miami Gardens", "Nueva York", "New York",
	"Buffalo Bills", "New England Patriots", "New York Jets", "New York Giants",
	"Denver Broncos", "Kansas City Chiefs", "Las Vegas Raiders", "Los Angeles Chargers",
	"AFC Este", "AFC East", "AFC Norte", "AFC North", "AFC", "NFC", "NFL",
	"Super Bowl", "Pro Bowl", "Wild Card", "Monday Night Football", "Thursday Night Football",
	"Dolphins", "Bills", "Patriots", "Jets", "Giants", "Broncos", "Chiefs", "Raiders", "Chargers",
	"Miami", "Buffalo", "Denver", "Houston", "ESPN", "Fox", "CBS", "NBC", "ABC",
	"Lunes", "Martes", "Miércoles", "Jueves", "Viernes", "Sábado", "Domingo",
	"Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday",
}

// sentenceStart reports whether the word at byte offset start opens a sentence
// (or the text).
func sentenceStart(post string, start int) bool {
	prefix := strings.TrimRightFunc(post[:start], func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(`"«“'¿¡(`, r)
	})
	if prefix == "" {
		return true
	}
	switch prefix[len(prefix)-1] {
	case '.', '!', '?', ':', '\n':
		return true
	}
	return strings.HasSuffix(prefix, "…")
}

// CheckNames returns one finding per run of two or more capitalised words that
// is not an exception, not a name the run knows, and not the same name in the
// sources — including the way wire copy writes it, as an initial and a surname
// ("T. Hill" for "Tyreek Hill").
//
// A single capitalised word is never a person here: Miami, Monday and NFL are
// all single words, and a check that reported them would be switched off by
// the second run.
func CheckNames(text string, src Sources) Findings {
	exc := map[string]bool{}
	for _, e := range append(append([]string{}, defaultNameExceptions...), src.NameExceptions...) {
		exc[strings.ToLower(strings.TrimSpace(e))] = true
	}

	var words []word
	for _, loc := range wordRe.FindAllStringIndex(text, -1) {
		words = append(words, word{text: text[loc[0]:loc[1]], start: loc[0], end: loc[1]})
	}

	// Runs of capitalised words separated by a single space. A month name in
	// date position is not a word of a name.
	var runs [][]word
	var cur []word
	flush := func() {
		if len(cur) > 0 {
			runs = append(runs, cur)
		}
		cur = nil
	}
	for _, w := range words {
		if !isCapital(w.text) || (monthWordRe.MatchString(w.text) && monthContext.MatchString(text[:w.start])) {
			flush()
			continue
		}
		if len(cur) > 0 && text[cur[len(cur)-1].end:w.start] != " " {
			flush()
		}
		cur = append(cur, w)
	}
	flush()

	var out Findings
	seen := map[string]bool{}
	for _, run := range runs {
		for _, seg := range splitOnExceptions(run, exc) {
			if len(seg) < 2 || isAbbreviation(seg) {
				continue
			}
			name := joinWords(seg)
			if nameKnown(name, src) {
				continue
			}
			if sentenceStart(text, seg[0].start) && sentenceOpeners[strings.ToLower(seg[0].text)] {
				tail := joinWords(seg[1:])
				if nameKnown(tail, src) {
					continue
				}
				if len(seg) > 2 {
					name = tail
				}
			}
			if seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, Finding{
				Check:   Names,
				Span:    name,
				Message: fmt.Sprintf("%s does not appear in any source", name),
			})
		}
	}
	return out
}

// isAbbreviation reports whether a run holds an all-capitals word, which makes
// it a league, a division or a code rather than a person. "AFC East" is a
// division; "Jaylen Waddle" is not.
func isAbbreviation(seg []word) bool {
	for _, w := range seg {
		if len(w.text) < 2 {
			continue
		}
		if strings.ToUpper(w.text) == w.text && !unicode.IsLetter(rune(w.text[0])) {
			continue
		}
		if strings.ToUpper(w.text) == w.text {
			return true
		}
	}
	return false
}

// joinWords renders a run as the name it would be read as.
func joinWords(ws []word) string {
	parts := make([]string, len(ws))
	for i, w := range ws {
		parts[i] = w.text
	}
	return strings.Join(parts, " ")
}

// splitOnExceptions removes exception phrases (longest first) and single
// exception words from the run, returning what is left.
func splitOnExceptions(run []word, exc map[string]bool) [][]word {
	var segs [][]word
	var cur []word
	for i := 0; i < len(run); {
		matched := 0
		for n := len(run) - i; n >= 1; n-- {
			if exc[strings.ToLower(joinWords(run[i:i+n]))] {
				matched = n
				break
			}
		}
		if matched > 0 {
			if len(cur) > 0 {
				segs = append(segs, cur)
				cur = nil
			}
			i += matched
			continue
		}
		cur = append(cur, run[i])
		i++
	}
	if len(cur) > 0 {
		segs = append(segs, cur)
	}
	return segs
}

// containsWord reports whether needle occurs in haystack delimited by
// non-letter, non-digit characters, ignoring case.
func containsWord(haystack, needle string) bool {
	h, n := strings.ToLower(haystack), strings.ToLower(needle)
	for from := 0; from <= len(h); {
		i := strings.Index(h[from:], n)
		if i < 0 {
			return false
		}
		i += from
		j := i + len(n)
		before, after := true, true
		if i > 0 {
			if r, _ := utf8.DecodeLastRuneInString(h[:i]); unicode.IsLetter(r) || unicode.IsDigit(r) {
				before = false
			}
		}
		if j < len(h) {
			if r, _ := utf8.DecodeRuneInString(h[j:]); unicode.IsLetter(r) || unicode.IsDigit(r) {
				after = false
			}
		}
		if before && after {
			return true
		}
		from = i + 1
	}
	return false
}

// nameKnown reports whether the run knows this name: as a name it was told
// about, as a name written in a source, or as an initial and a surname — which
// is how wire copy writes a player it has already introduced.
func nameKnown(name string, src Sources) bool {
	for _, n := range src.Names {
		if containsWord(n, name) {
			return true
		}
	}
	for _, t := range src.Texts {
		if containsWord(t, name) {
			return true
		}
	}
	parts := strings.Fields(name)
	if len(parts) < 2 {
		return false
	}
	first, _ := utf8.DecodeRuneInString(parts[0])
	last := parts[len(parts)-1]
	re := regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])` + regexp.QuoteMeta(string(first)) + `\.\s*` +
		regexp.QuoteMeta(last) + `(?:$|[^\p{L}\p{N}])`)
	for _, t := range src.Texts {
		if re.MatchString(t) {
			return true
		}
	}
	return false
}

// normQuote reduces a quotation to what has to match: quote style, case and
// spacing all vary between a source and the article quoting it.
func normQuote(s string) string {
	s = strings.NewReplacer("“", `"`, "”", `"`, "«", `"`, "»", `"`, "’", "'", "‘", "'").Replace(s)
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// CheckQuotes returns one finding per quoted passage of more than minQuoteWords
// words that does not appear literally in the sources.
//
// Short quoted passages are skipped: «night school» is a term of art in
// quotation marks, not something anyone said, and requiring a source to contain
// it would be noise.
func CheckQuotes(text string, src Sources) Findings {
	texts := make([]string, len(src.Texts))
	for i, t := range src.Texts {
		texts[i] = normQuote(t)
	}
	var out Findings
	seen := map[string]bool{}
	for _, re := range quoteRes {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			q := strings.TrimSpace(m[1])
			if len(strings.Fields(q)) <= minQuoteWords || seen[q] {
				continue
			}
			seen[q] = true
			nq := strings.Trim(normQuote(q), ` .,;:!?`)
			var found bool
			for _, t := range texts {
				if strings.Contains(t, nq) {
					found = true
					break
				}
			}
			if !found {
				out = append(out, Finding{
					Check:   Quotes,
					Span:    q,
					Message: fmt.Sprintf("%s does not appear literally in any source", q),
				})
			}
		}
	}
	return out
}
