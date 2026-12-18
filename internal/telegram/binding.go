package telegram

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Binding is one row of the chat → profile table.
//
// It is the whole isolation rule in one value: a chat that resolves to a
// binding runs under that binding's profile and no other, so the voice, the
// curated examples and the recipes a run uses are the ones that author layer
// wrote.
type Binding struct {
	// ChatID is the conversation this row serves.
	ChatID string
	// UserID narrows the row to one person when several share a chat. Empty
	// means the whole chat matches.
	UserID string
	// Profile is the profile spec every run from this chat carries.
	Profile string
	// DefaultRecipe is the recipe used when the chat does not name one.
	DefaultRecipe string
	// DefaultFormat is the output format used when neither the binding nor the
	// command names one.
	DefaultFormat string
	// Language is the output language for runs from this chat.
	Language string
}

// Scoped reports whether this row is narrowed to one person.
func (b Binding) Scoped() bool { return strings.TrimSpace(b.UserID) != "" }

// Describe names the row without the profile, which the caller already has.
func (b Binding) Describe() string {
	if b.Scoped() {
		return fmt.Sprintf("chat %s, user %s", b.ChatID, b.UserID)
	}
	return "chat " + b.ChatID
}

// ErrAmbiguousChat is a table two rows of one chat both match.
var ErrAmbiguousChat = errors.New("telegram: the binding table is ambiguous")

// Table is the chat → profile table.
//
// # Why resolution has a rule
//
// A group with one binding and a person with another is the reason user_id
// exists, and the two rows can describe the same chat. Which one wins is
// therefore a rule and not an accident of list order: the row that names the
// person wins for that person, and the row that names nobody is the chat's
// default for everyone else. A table that could be read two ways would make a
// chat's runs depend on the order of a list an operator edits.
type Table struct {
	// rows is ordered most specific first: a row that names a person before a
	// row that names nobody.
	rows []Binding
}

// NewTable builds the table. It refuses a table that cannot be read one way:
// two rows for the same chat and person, or two rows for the same chat with
// neither narrowed to a person.
func NewTable(rows []Binding) (*Table, error) {
	if len(rows) == 0 {
		return &Table{}, nil
	}
	// The key is who the row serves, not what it says: two rows for the same
	// chat and person are ambiguous even when they name different profiles,
	// and "the last one wins" would make a run depend on list order.
	seen := make(map[Binding]bool, len(rows))
	out := make([]Binding, 0, len(rows))
	for _, r := range rows {
		r.ChatID = strings.TrimSpace(r.ChatID)
		r.UserID = strings.TrimSpace(r.UserID)
		r.Profile = strings.TrimSpace(r.Profile)
		r.DefaultRecipe = strings.TrimSpace(r.DefaultRecipe)
		r.DefaultFormat = strings.TrimSpace(r.DefaultFormat)
		r.Language = strings.TrimSpace(r.Language)

		switch {
		case r.ChatID == "":
			return nil, fmt.Errorf("telegram: a binding with no chat_id matches no chat")
		case r.Profile == "":
			return nil, fmt.Errorf("telegram: the binding for %s names no profile", r.Describe())
		}
		key := Binding{ChatID: r.ChatID, UserID: r.UserID}
		if seen[key] {
			return nil, fmt.Errorf("%w: %s appears twice; give each row a distinct user_id or remove one of them",
				ErrAmbiguousChat, r.Describe())
		}
		seen[key] = true
		out = append(out, r)
	}

	// Two unqualified rows for one chat are the ambiguity that cannot be
	// resolved by specificity: both match everybody in the chat.
	byChat := make(map[string][]Binding, len(out))
	for _, r := range out {
		if !r.Scoped() {
			byChat[r.ChatID] = append(byChat[r.ChatID], r)
		}
	}
	for chat, matches := range byChat {
		if len(matches) > 1 {
			return nil, fmt.Errorf("%w: chat %s has %d rows and none is narrowed to a person; "+
				"give one of them a user_id so the chat resolves to one profile", ErrAmbiguousChat, chat, len(matches))
		}
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].Scoped() && !out[j].Scoped() })
	return &Table{rows: out}, nil
}

// Len is how many rows the table holds.
func (t *Table) Len() int {
	if t == nil {
		return 0
	}
	return len(t.rows)
}

// Rows returns the table in resolution order.
func (t *Table) Rows() []Binding {
	if t == nil {
		return nil
	}
	out := make([]Binding, len(t.rows))
	copy(out, t.rows)
	return out
}

// Profiles lists the distinct profiles the table binds, sorted.
//
// It is what the dry run reports and what a refusal points at: an operator who
// asks "which profiles can this bot serve" is asking about the table, not about
// the profiles directory.
func (t *Table) Profiles() []string {
	seen := make(map[string]bool, t.Len())
	out := make([]string, 0, t.Len())
	for _, r := range t.Rows() {
		if seen[r.Profile] {
			continue
		}
		seen[r.Profile] = true
		out = append(out, r.Profile)
	}
	sort.Strings(out)
	return out
}

// ChatBound reports whether any row serves this chat, whoever it is narrowed
// to. It is the question a button press asks: a press does not pick a profile,
// it acts on a run the newsroom already started, so it needs the chat to be
// served and not a particular row.
func (t *Table) ChatBound(chatID string) bool {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" || t == nil {
		return false
	}
	for _, r := range t.rows {
		if r.ChatID == chatID {
			return true
		}
	}
	return false
}

// Resolve finds the row that governs a message.
//
// A row that names the person wins; otherwise the chat's unqualified row is the
// answer. A chat with no row at all resolves to nothing, and the caller refuses
// the message rather than running it under the newsroom's own default profile —
// which is the one outcome the table exists to prevent.
func (t *Table) Resolve(chatID, userID string) (Binding, bool) {
	chatID = strings.TrimSpace(chatID)
	userID = strings.TrimSpace(userID)
	if chatID == "" || t == nil {
		return Binding{}, false
	}
	var fallback Binding
	haveFallback := false
	for _, r := range t.rows {
		if r.ChatID != chatID {
			continue
		}
		if r.Scoped() {
			if r.UserID == userID && userID != "" {
				return r, true
			}
			continue
		}
		fallback, haveFallback = r, true
	}
	return fallback, haveFallback
}
