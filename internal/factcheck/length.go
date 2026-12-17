package factcheck

import (
	"fmt"
	"unicode/utf8"

	"github.com/rivo/uniseg"
)

// GraphemeCount counts the user-visible characters of a text: a flag, a family
// emoji or a combined letter counts once, however many code points it took.
//
// This is the unit a posting platform measures its limit in, so a newsroom
// checking "is this post too long" has to count the same way. Counting runes
// instead over-counts every emoji and under-serves non-Latin scripts.
func GraphemeCount(text string) int {
	return uniseg.GraphemeClusterCount(text)
}

// RuneCount is the code point count, kept for callers that compare against a
// limit expressed in runes.
func RuneCount(text string) int {
	return utf8.RuneCountInString(text)
}

// CheckLength returns one finding per text over the ceiling, and nothing at
// all when the ceiling is not positive.
//
// The ceiling of zero or less means "not configured", which is not the same as
// "no limit is allowed": a run with no ceiling configured is not making a
// claim about length, and flagging every post would be noise.
func CheckLength(text string, ceiling int, field Field, post int, label string) Findings {
	if ceiling <= 0 {
		return nil
	}
	n := GraphemeCount(text)
	if n <= ceiling {
		return nil
	}
	f := Finding{
		Check: Length,
		Field: field,
		Post:  post,
		Label: label,
		Span:  fmt.Sprintf("%d graphemes", n),
	}
	f.Message = fmt.Sprintf("%s is %d graphemes, over the ceiling of %d", f.where(), n, ceiling)
	return Findings{f}
}
