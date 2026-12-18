package telegram

import (
	"errors"
	"strings"
	"testing"
)

func TestTable_ResolvesTheChatAndItsPerson(t *testing.T) {
	table, err := NewTable([]Binding{
		{ChatID: "100", Profile: "mundodolphins"},
		{ChatID: "100", UserID: "42", Profile: "javi"},
	})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}

	// The row that names the person wins for that person: that is the whole
	// reason user_id exists, and the alternative is a rule about list order.
	got, ok := table.Resolve("100", "42")
	if !ok {
		t.Fatal("the person in a bound chat did not resolve")
	}
	if got.Profile != "javi" {
		t.Errorf("profile = %q, want the row that names them", got.Profile)
	}

	// Everyone else in the same chat gets the chat's own row.
	got, ok = table.Resolve("100", "7")
	if !ok {
		t.Fatal("the rest of the chat did not resolve")
	}
	if got.Profile != "mundodolphins" {
		t.Errorf("profile = %q, want the chat's default row", got.Profile)
	}

	// A private message with no user id at all still resolves to the default.
	got, ok = table.Resolve("100", "")
	if !ok || got.Profile != "mundodolphins" {
		t.Errorf("resolve = %+v (%v), want the chat's default row", got, ok)
	}
}

func TestTable_OrderDoesNotDecideAnything(t *testing.T) {
	rows := []Binding{
		{ChatID: "100", UserID: "42", Profile: "javi"},
		{ChatID: "100", Profile: "mundodolphins"},
	}
	first, err := NewTable(rows)
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	// The same table, written the other way round.
	second, err := NewTable([]Binding{rows[1], rows[0]})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	for _, user := range []string{"42", "7", ""} {
		a, _ := first.Resolve("100", user)
		b, _ := second.Resolve("100", user)
		if a.Profile != b.Profile {
			t.Errorf("user %q: %q and %q — the answer depends on the order of a list",
				user, a.Profile, b.Profile)
		}
	}
}

func TestTable_RefusesAChatItCannotResolveOneWay(t *testing.T) {
	cases := map[string]struct{ rows []Binding }{
		"two rows, one chat, neither narrowed": {
			rows: []Binding{
				{ChatID: "100", Profile: "a"},
				{ChatID: "100", Profile: "b"},
			},
		},
		"the same chat and person twice": {
			rows: []Binding{
				{ChatID: "100", UserID: "42", Profile: "a"},
				{ChatID: "100", UserID: "42", Profile: "b"},
			},
		},
		"a row with no chat":    {rows: []Binding{{Profile: "a"}}},
		"a row with no profile": {rows: []Binding{{ChatID: "100"}}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := NewTable(tc.rows); err == nil {
				t.Fatal("expected the table to be refused")
			}
		})
	}
}

func TestTable_AmbiguityIsNamed(t *testing.T) {
	_, err := NewTable([]Binding{{ChatID: "100", Profile: "a"}, {ChatID: "100", Profile: "b"}})
	if !errors.Is(err, ErrAmbiguousChat) {
		t.Fatalf("err = %v, want it to be the package's ambiguity", err)
	}
	if !strings.Contains(err.Error(), "user_id") {
		t.Errorf("err = %v, want it to say what would fix it", err)
	}
}

func TestTable_AnEmptyTableBindsNoChat(t *testing.T) {
	table, err := NewTable(nil)
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	if table.Len() != 0 {
		t.Errorf("len = %d, want 0", table.Len())
	}
	if _, ok := table.Resolve("100", "42"); ok {
		t.Error("an empty table resolved a chat")
	}
	if table.ChatBound("100") {
		t.Error("an empty table bound a chat")
	}
}

func TestTable_ChatBoundIgnoresWhoTheRowNames(t *testing.T) {
	table, err := NewTable([]Binding{{ChatID: "100", UserID: "42", Profile: "javi"}})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	// A button press does not pick a profile, so a chat any row serves is a
	// chat the surface answers — even when this particular person has no row.
	if !table.ChatBound("100") {
		t.Error("a chat with a row did not count as bound")
	}
	if table.ChatBound("200") {
		t.Error("a chat with no row counted as bound")
	}
}

func TestTable_ListsTheProfilesItBinds(t *testing.T) {
	table, err := NewTable([]Binding{
		{ChatID: "100", Profile: "zeta"},
		{ChatID: "200", Profile: "alpha"},
		{ChatID: "300", Profile: "zeta"},
	})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	got := table.Profiles()
	want := []string{"alpha", "zeta"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("profiles = %v, want %v (sorted, without repeats)", got, want)
	}
}

func TestTable_TrimsWhatItWasGiven(t *testing.T) {
	table, err := NewTable([]Binding{{ChatID: " 100 ", UserID: " 42 ", Profile: " javi "}})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	got, ok := table.Resolve("100", "42")
	if !ok {
		t.Fatal("a padded row did not resolve")
	}
	if got.Profile != "javi" || got.ChatID != "100" || got.UserID != "42" {
		t.Errorf("row = %+v, want it trimmed", got)
	}
}

func TestTable_RowsAreACopy(t *testing.T) {
	table, err := NewTable([]Binding{{ChatID: "100", Profile: "javi"}})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	rows := table.Rows()
	rows[0].Profile = "somebody else"
	if table.Rows()[0].Profile == "somebody else" {
		t.Error("Rows handed out the table's own slice")
	}
}

func TestTable_ToleratesANilReceiver(t *testing.T) {
	// A newsroom with no telegram section has no table, and the nil check is
	// what keeps "not configured" from being a panic on the first message.
	var table *Table
	if table.Len() != 0 {
		t.Error("a nil table reported rows")
	}
	if _, ok := table.Resolve("100", "42"); ok {
		t.Error("a nil table resolved a chat")
	}
	if table.ChatBound("100") {
		t.Error("a nil table bound a chat")
	}
	if got := table.Rows(); got != nil {
		t.Errorf("rows = %v, want nil", got)
	}
}

func TestBinding_DescribeNamesWhoItServes(t *testing.T) {
	if got := (Binding{ChatID: "100"}).Describe(); got != "chat 100" {
		t.Errorf("describe = %q", got)
	}
	if got := (Binding{ChatID: "100", UserID: "42"}).Describe(); got != "chat 100, user 42" {
		t.Errorf("describe = %q", got)
	}
}

func TestNewTable_RefusesTwoRowsForOneChatWhenNeitherNamesAPerson(t *testing.T) {
	// Two rows for one chat and no user id on either is a chat that resolves to
	// two profiles, and which one a run uses would depend on the order of the
	// table. The refusal is the whole point: the operator has to be told to
	// narrow one of them to a person.
	_, err := NewTable([]Binding{
		{ChatID: "100", Profile: "javi"},
		{ChatID: "100", Profile: "sports"},
	})
	if !errors.Is(err, ErrAmbiguousChat) {
		t.Fatalf("NewTable err = %v, want the ambiguity", err)
	}
	if !strings.Contains(err.Error(), "100") {
		t.Errorf("err = %v, want it to name the chat", err)
	}
}

func TestNewTable_AcceptsAChatWithARowForTheGroupAndARowForOnePerson(t *testing.T) {
	// That is not a collision and not refusing it is deliberate: the person who
	// asked gets the row narrowed to them and everybody else gets the chat's own
	// row. /profiles lists both rows and marks the one a run would use, so the
	// resolution is visible rather than implied by the order of the table.
	table, err := NewTable([]Binding{
		{ChatID: "100", Profile: "javi"},
		{ChatID: "100", UserID: "42", Profile: "sports"},
	})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	if b, ok := table.Resolve("100", "42"); !ok || b.Profile != "sports" {
		t.Errorf("Resolve(100, 42) = %v, %v, want the row narrowed to the person", b, ok)
	}
	if b, ok := table.Resolve("100", "77"); !ok || b.Profile != "javi" {
		t.Errorf("Resolve(100, 77) = %v, %v, want the chat's own row", b, ok)
	}
}

func TestNewTable_PutsTheRowsNarrowedToAPersonFirst(t *testing.T) {
	// /profiles lists a chat's rows in the order the table holds them, so the
	// row a run from that chat would use has to come first: an operator reading
	// a list where the row that matters is second reads the first one.
	table, err := NewTable([]Binding{
		{ChatID: "100", Profile: "javi"},
		{ChatID: "100", UserID: "42", Profile: "sports"},
		{ChatID: "200", Profile: "ops"},
	})
	if err != nil {
		t.Fatalf("NewTable: %v", err)
	}
	rows := table.Rows()
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	if !rows[0].Scoped() {
		t.Errorf("rows[0] = %v, want the row narrowed to a person first", rows[0])
	}
}
