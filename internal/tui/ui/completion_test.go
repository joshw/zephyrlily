package ui

import (
	"testing"

	"charm.land/bubbles/v2/list"
	"github.com/charmbracelet/x/ansi"
	"github.com/joshw/zephyrlily/internal/lilytest"
	"github.com/joshw/zephyrlily/internal/proxy/api"
	"github.com/joshw/zephyrlily/internal/tui/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Tests for Tab completion (tabComplete, tabCompleteCommand) and the popup it
// opens when a name is ambiguous. '|' marks the cursor, as in editkeys_test.go.

var (
	entAlice    = api.EntityJSON{Handle: "#1", Name: "alice", Kind: "user"}
	entCarol    = api.EntityJSON{Handle: "#3", Name: "carol", Kind: "user"}
	entCafe     = api.EntityJSON{Handle: "#5", Name: "cafe", Kind: "disc"}
	entAlSmith  = api.EntityJSON{Handle: "#9", Name: "Al Smith", Kind: "user"}
	entCoffeeHs = api.EntityJSON{Handle: "#11", Name: "coffee house", Kind: "disc"}
)

// completionClient returns a client logged in to a proxy on a fake Lily whose
// world adds, to lilytest.DefaultWorld, a user whose name has a space and a
// second discussion starting "caf" that I'm a member of. sandbox remains a
// discussion I'm not in.
func completionClient(t *testing.T) *client.Client {
	t.Helper()
	world := lilytest.DefaultWorld()
	world.Setup = append(world.Setup,
		"%USER HANDLE=#9 NAME=8=Al Smith STATE=here",
		"%DISC HANDLE=#10 NAME=caffeine TITLE=4=Buzz CREATION=1700000003",
		"%GROUP NAME=friends MEMBERS=#1,#2",
	)
	world.WhereResponse = "You are a member of cafe, lobby, caffeine."
	fake := lilytest.Start(t, world)
	c := client.New(startReviewProxy(t, fake.Addr()))
	t.Cleanup(c.Close)
	require.NoError(t, c.Auth("alice", "password"))
	// Auth returns before the sync; the proxy fetches the startup memo once it
	// is done, so by then the entity state Expand searches is complete.
	fake.WaitCommand(t, "/memo me zlilyStartup")
	return c
}

func TestTabComplete(t *testing.T) {
	c := completionClient(t)

	tests := []struct {
		name      string
		line      string
		pastSends []string
		want      string
	}{
		// Names: a unique match replaces the token.
		{"a user", "ali|", nil, "alice|"},
		{"a discussion gets a leading -", "lob|", nil, "-lobby|"},
		{"a group completes by name", "fri|", nil, "friends|"},
		{"a leading - is ignored when matching", "-lob|", nil, "-lobby|"},
		{"case-insensitive", "ALI|", nil, "alice|"},
		{"only the token after the last comma", "bob,car|", nil, "bob,carol|"},
		{"_ matches a space, and a space becomes _", "al_s|", nil, "Al_Smith|"},
		{"text after the cursor is kept", "ali|xyz", nil, "alice|xyz"},
		{"a leading comma is kept", ",ali|", nil, ",alice|"},
		{"no match changes nothing", "zzz|", nil, "zzz|"},
		{"a discussion I'm not in is not offered", "sandb|", nil, "sandb|"},

		// At the start of the line: the most recent destination.
		{"start of line inserts the last destination", "|hello", []string{"bob", "cafe"}, "bob;|hello"},
		{"start of line with no past sends", "|hello", nil, "|hello"},

		// Right after "dest;" or "dest:": cycle through past destinations.
		{"cycles to the next destination", "bob;|", []string{"bob", "cafe", "carol"}, "cafe;|"},
		{"cycles from ':' too, writing ';'", "cafe:|", []string{"bob", "cafe", "carol"}, "carol;|"},
		{"wraps around", "carol;|", []string{"bob", "cafe", "carol"}, "bob;|"},
		{"an unknown destination starts over", "zed;|", []string{"bob", "cafe"}, "bob;|"},
		{"keeps the message being typed", "bob;| hi there", []string{"bob", "cafe"}, "cafe;| hi there"},
		{"no past sends changes nothing", "bob;|", nil, "bob;|"},
		{"a lone separator is not a destination", ";|", []string{"bob"}, ";|"},

		// A name argument to one of the slash commands that takes one.
		{"/who", "/who ali|", nil, "/who alice|"},
		{"/join a discussion", "/join lob|", nil, "/join -lobby|"},
		{"/who a group", "/who fri|", nil, "/who friends|"},
		{"command name is case-insensitive", "/WHO ali|", nil, "/WHO alice|"},
		{"extra spaces before the name", "/who   ali|", nil, "/who alice|"},
		{"a command that takes no name", "/review ali|", nil, "/review ali|"},
		{"only one argument is completed", "/who bob ali|", nil, "/who bob ali|"},
		{"only at the end of the line", "/who ali| x", nil, "/who ali| x"},
		{"command with no match", "/who zzz|", nil, "/who zzz|"},
		{"a command needs its /", "xwho ali|", nil, "xwho ali|"},

		// Anything else is left alone.
		{"text with a space", "hello the|", nil, "hello the|"},
		{"text with a quote", `say "ali|`, nil, `say "ali|`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := editModel(t, tt.line)
			m.client = c
			m.pastSends = tt.pastSends
			m = pressKeys(t, m, "tab")
			assert.Equal(t, tt.want, withCursor(m))
			assert.False(t, m.completionActive, "a unique or absent match opens no popup")
		})
	}

	t.Run("an ambiguous name opens the popup", func(t *testing.T) {
		m := editModel(t, "bob,ca|")
		m.client = c
		m = pressKeys(t, m, "tab")
		require.True(t, m.completionActive)
		assert.Equal(t, "bob,ca|", withCursor(m), "the input is unchanged until a choice is made")
		assert.Equal(t, "ca", m.completionToken)
		assert.Equal(t, "bob,", m.completionFore)
		assert.ElementsMatch(t, []string{"carol", "-cafe", "-caffeine"}, popupTitles(m))
	})

	t.Run("an ambiguous command argument opens the popup", func(t *testing.T) {
		m := editModel(t, "/finger ca|")
		m.client = c
		m = pressKeys(t, m, "tab")
		require.True(t, m.completionActive)
		assert.Equal(t, "ca", m.completionToken)
		assert.Equal(t, "/finger ", m.completionFore)
		assert.ElementsMatch(t, []string{"carol", "-cafe", "-caffeine"}, popupTitles(m))
	})

	t.Run("paste mode turns Tab completion off", func(t *testing.T) {
		m := editModel(t, "ali|")
		m.client = c
		m.pasteMode = true
		m = m.tabComplete()
		assert.Equal(t, "ali|", withCursor(m))
	})
}

func TestTabCompleteWithoutAProxy(t *testing.T) {
	// No session: Expand fails, and Tab leaves the name alone.
	m := editModel(t, "ali|")
	m.client = client.New("127.0.0.1:1")
	m = pressKeys(t, m, "tab")
	assert.Equal(t, "ali|", withCursor(m))
	assert.False(t, m.completionActive)
}

func popupTitles(m Model) []string {
	var out []string
	for _, it := range m.completionList.Items() {
		out = append(out, it.(completionItem).Title())
	}
	return out
}

// popupModel is a model showing the completion popup for matches, as Tab
// would after an ambiguous token at the cursor in line.
func popupModel(t *testing.T, line, token, fore string, matches ...api.EntityJSON) Model {
	t.Helper()
	m := editModel(t, line)
	return m.showCompletionPopup(matches, token, fore)
}

func TestCompletionPopupKeys(t *testing.T) {
	matches := []api.EntityJSON{entCarol, entCafe, entAlSmith}
	tests := []struct {
		name       string
		keys       []string
		want       string
		wantActive bool
	}{
		{"enter takes the first choice", []string{"enter"}, "bob,carol|;hi", false},
		{"tab accepts too", []string{"tab"}, "bob,carol|;hi", false},
		{"ctrl+m accepts", []string{"ctrl+m"}, "bob,carol|;hi", false},
		{"ctrl+j accepts", []string{"ctrl+j"}, "bob,carol|;hi", false},
		{"down then enter: a discussion gets a -", []string{"down", "enter"}, "bob,-cafe|;hi", false},
		{"ctrl+n moves down", []string{"ctrl+n", "ctrl+n", "enter"}, "bob,Al_Smith|;hi", false},
		{"down stops at the last choice", []string{"down", "down", "down", "down", "enter"}, "bob,Al_Smith|;hi", false},
		{"up moves back", []string{"down", "down", "up", "enter"}, "bob,-cafe|;hi", false},
		{"ctrl+p moves back", []string{"down", "ctrl+p", "enter"}, "bob,carol|;hi", false},
		{"up stops at the first choice", []string{"up", "enter"}, "bob,carol|;hi", false},
		{"navigating keeps the popup open", []string{"down", "up"}, "bob,ca|;hi", true},
		{"esc cancels", []string{"esc"}, "bob,ca|;hi", false},
		{"ctrl+g cancels", []string{"ctrl+g"}, "bob,ca|;hi", false},
		{"ctrl+c cancels", []string{"ctrl+c"}, "bob,ca|;hi", false},
		{"any other key closes the popup and is typed", []string{"r"}, "bob,car|;hi", false},
		{"another editing key closes it and edits", []string{"ctrl+a"}, "|bob,ca;hi", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := popupModel(t, "bob,ca|;hi", "ca", "bob,", matches...)
			m = pressKeys(t, m, tt.keys...)
			assert.Equal(t, tt.want, withCursor(m))
			assert.Equal(t, tt.wantActive, m.completionActive)
		})
	}
}

func TestCompletionPopupForACommandArgument(t *testing.T) {
	m := popupModel(t, "/who ca|", "ca", "/who ", entCarol, entCafe)
	m = pressKeys(t, m, "down", "enter")
	assert.Equal(t, "/who -cafe|", withCursor(m))
}

func TestAcceptCompletionWithoutThePopup(t *testing.T) {
	m := editModel(t, "ca|")
	assert.Equal(t, "ca|", withCursor(m.acceptCompletion()))

	// A popup with nothing to choose just closes.
	m = popupModel(t, "ca|", "ca", "")
	m = m.acceptCompletion()
	assert.Equal(t, "ca|", withCursor(m))
	assert.False(t, m.completionActive)
}

func TestCompletionItem(t *testing.T) {
	tests := []struct {
		ent                 api.EntityJSON
		title, desc, filter string
	}{
		{entAlice, "alice", "user", "alice"},
		{entCafe, "-cafe", "disc", "cafe"},
		{entAlSmith, "Al_Smith", "user", "Al Smith"},
		{entCoffeeHs, "-coffee_house", "disc", "coffee house"},
	}
	for _, tt := range tests {
		i := completionItem{entity: tt.ent}
		assert.Equal(t, tt.title, i.Title())
		assert.Equal(t, tt.desc, i.Description())
		assert.Equal(t, tt.filter, i.FilterValue())
	}
}

func TestCompletionListHeight(t *testing.T) {
	many := make([]api.EntityJSON, 15)
	for i := range many {
		many[i] = entAlice
	}
	for _, tt := range []struct{ n, want int }{{2, 2}, {10, 10}, {15, 10}} {
		l := newCompletionList(many[:tt.n], 30)
		assert.Equal(t, tt.want, l.Height(), "%d matches", tt.n)
		assert.Len(t, l.Items(), tt.n)
	}
}

func TestRenderCompletionPopup(t *testing.T) {
	m := editModel(t, "ca|")
	assert.Empty(t, m.renderCompletionPopup(), "nothing is drawn without the popup")

	m = popupModel(t, "ca|", "ca", "", entCarol, entCafe, entAlSmith)
	m = pressKeys(t, m, "down")
	out := ansi.Strip(m.renderCompletionPopup())
	assert.Contains(t, out, "  carol (user)")
	assert.Contains(t, out, "> -cafe (disc)", "the selection is marked")
	assert.Contains(t, out, "  Al_Smith (user)")
	assert.NotContains(t, out, "> carol")
	assert.Contains(t, out, "╭", "the popup has a border")
}

func TestCompletionDelegateIgnoresOtherItems(t *testing.T) {
	var b []byte
	w := writerFunc(func(p []byte) (int, error) { b = append(b, p...); return len(p), nil })
	l := newCompletionList([]api.EntityJSON{entAlice}, 30)
	completionDelegate{}.Render(w, l, 0, otherItem{})
	assert.Empty(t, b)
	assert.Equal(t, 1, completionDelegate{}.Height())
	assert.Equal(t, 0, completionDelegate{}.Spacing())
	assert.Nil(t, completionDelegate{}.Update(nil, &l))
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

type otherItem struct{}

func (otherItem) FilterValue() string { return "" }

var _ list.Item = otherItem{}

// The recipient keys (',' ':' ';' '=') expand the names typed before them.
func TestExpandKeys(t *testing.T) {
	c := completionClient(t)

	tests := []struct {
		name   string
		line   string
		key    string
		recall func(*Model)
		want   string
	}{
		// Expanding the destination list.
		{"a unique name expands", "ali|", ";", nil, "alice;|"},
		{"each name in a list expands", "ali,lob|", ":", nil, "alice,-lobby:|"},
		{"a group expands", "fri|", ";", nil, "friends;|"},
		{"names around spaces in a list", "ali, car|", ",", nil, "alice,carol,|"},
		{"an ambiguous name is left as typed", "ca|", ";", nil, "ca;|"},
		{"an unknown name is left as typed", "zzz|", ";", nil, "zzz;|"},
		{"a discussion I'm not in is left as typed", "sandb|", ";", nil, "sandb;|"},
		{"text after the cursor is kept", "ali| hello", ";", nil, "alice;| hello"},

		// Past the destination, or in a command, the key is just typed.
		{"after the separator", "alice;hi ali|", ",", nil, "alice;hi ali,|"},
		{"in a slash command", "/who ali|", ",", nil, "/who ali,|"},
		{"in a $ command", "$ali|", ";", nil, "$ali;|"},
		{"in a ? command", "?ali|", ";", nil, "?ali;|"},
		{"in a % command", " %ali|", ";", nil, " %ali;|"},
		{"= is typed when not at the start", "ali|", "=", nil, "ali=|"},

		// At the start of the line: recall a destination.
		{": recalls who last sent to me", "|hi", ":", func(m *Model) { m.expandSender = "bob" }, "bob:|hi"},
		{"; recalls where I last sent", "|hi", ";", func(m *Model) { m.expandRecips = "cafe" }, "cafe;|hi"},
		{"= recalls the last group, sending with ;", "|hi", "=", func(m *Model) { m.expandSendgroup = "bob,carol" }, "bob,carol;|hi"},
		{": with nothing to recall is typed", "|hi", ":", nil, ":|hi"},
		{"= with nothing to recall is typed", "|hi", "=", nil, "=|hi"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := editModel(t, tt.line)
			m.client = c
			if tt.recall != nil {
				tt.recall(&m)
			}
			m = pressKeys(t, m, tt.key)
			assert.Equal(t, tt.want, withCursor(m))
		})
	}

	t.Run("paste mode types the key", func(t *testing.T) {
		m := editModel(t, "ali|")
		m.client = c
		m.pasteMode = true
		m = m.handleExpandKey(";")
		assert.Equal(t, "ali;|", withCursor(m))
	})
}

func TestPastSendsRing(t *testing.T) {
	var m Model
	for _, d := range []string{"a", "b", "c", "b", "", "d", "e", "f"} {
		m = m.pushPastSend(d)
	}
	// Most recent first, a repeat moves to the front, "" is ignored, and only
	// the last five are kept.
	assert.Equal(t, []string{"f", "e", "d", "b", "c"}, m.pastSends)
}

func TestTrackOutgoingSend(t *testing.T) {
	var m Model
	m = m.trackOutgoingSend("bob, carol;hello")
	assert.Equal(t, "bob, carol", m.expandRecips)
	assert.Equal(t, []string{"bob, carol"}, m.pastSends)

	// A command is not a send.
	m = m.trackOutgoingSend("/who cafe")
	assert.Equal(t, "bob, carol", m.expandRecips)
	assert.Equal(t, []string{"bob, carol"}, m.pastSends)
}

func TestTrackIncomingPrivateGroups(t *testing.T) {
	entities := map[string]interface{}{
		"#1": map[string]interface{}{"name": "Alice"},
		"#3": map[string]interface{}{"name": "Carol Ann"},
	}
	msg := func(source string, recips ...interface{}) map[string]interface{} {
		return map[string]interface{}{"source": source, "recips": recips, "entities": entities}
	}
	base := Model{state: &api.StateResponse{Whoami: "#me"}}

	m := base.trackIncomingPrivate(msg("#1", "#me"))
	assert.Equal(t, "Alice", m.expandSender)
	assert.Empty(t, m.expandSendgroup, "a one-on-one message is not a group")

	// The group is the sender and the other recipients, never me.
	m = base.trackIncomingPrivate(msg("#1", "#me", "#3"))
	assert.Equal(t, "Alice", m.expandSender)
	assert.Equal(t, "Alice,Carol_Ann", m.expandSendgroup)

	// My own sends, and sends with no source, change nothing.
	for _, source := range []string{"#me", ""} {
		m = base.trackIncomingPrivate(msg(source, "#1", "#3"))
		assert.Empty(t, m.expandSender, "source %q", source)
		assert.Empty(t, m.expandSendgroup, "source %q", source)
		assert.Empty(t, m.pastSends, "source %q", source)
	}
}
