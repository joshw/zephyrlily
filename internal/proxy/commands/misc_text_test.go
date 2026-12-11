package commands

import (
	"testing"

	"github.com/joshw/zephyrlily/internal/lily"
	"github.com/joshw/zephyrlily/internal/slcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func debugState() *lily.State {
	s := lily.NewState()
	s.Whoami = "#me"
	// Added out of order, to show the listing sorts by name.
	s.ApplyUser(&slcp.UserRecord{Handle: "#2", Name: "carol", State: "away", Blurb: "lunch"})
	s.ApplyUser(&slcp.UserRecord{Handle: "#1", Name: "alice", State: "here"})
	s.ApplyUser(&slcp.UserRecord{Handle: "#3", Name: "bob", State: "here"})
	s.ApplyDisc(&slcp.DiscRecord{Handle: "#6", Name: "tea"})
	s.ApplyDisc(&slcp.DiscRecord{Handle: "#5", Name: "cafe"})
	s.JoinDisc("#5")
	s.ApplyGroup(&slcp.GroupRecord{Name: "friends", Members: []string{"#1", "#3"}})
	return s
}

func TestDebugOutputText(t *testing.T) {
	var out []string
	handleDebug(debugState(), []string{"all"}, collect(&out))
	assert.Equal(t, []string{
		"Whoami: #me",
		"",
		"Discussions (2 total, member of 1):",
		"  cafe                  #5            member",
		"  tea                   #6            non-member",
		"",
		"Users (3):",
		"  alice                 #1            here",
		"  bob                   #3            here",
		"  carol                 #2            away  [lunch]",
		"",
		"Groups (1):",
		"  friends               2 members",
		"",
	}, out)

	// With no subcommand, just the discussions.
	var discs []string
	handleDebug(debugState(), nil, collect(&discs))
	assert.Equal(t, out[:6], discs)
}

func TestDebugOutputWhenEmpty(t *testing.T) {
	s := lily.NewState()
	s.Whoami = "#me"
	var out []string
	handleDebug(s, []string{"all"}, collect(&out))
	assert.Equal(t, []string{
		"Whoami: #me", "",
		"Discussions (0 total, member of 0):", "  (none)", "",
		"Users (0):", "  (none)", "",
		"Groups (0):", "  (none)", "",
	}, out)
}

func TestHelpWithNoTopicListsCommands(t *testing.T) {
	var out []string
	handleHelp(onState(), nil, collect(&out))
	require.NotEmpty(t, out)
	var withTopic []string
	handleHelp(onState(), []string{"on"}, collect(&withTopic))
	assert.NotEqual(t, out, withTopic, "no topic gives the overview, not a topic's help")
}

func TestAliasNineArguments(t *testing.T) {
	a := NewAliasTable()
	a.HandleCommand([]string{"rev", "$9$8$7$6$5$4$3$2$1:$0"}, collect(new([]string)))
	got, ok := a.Expand("%rev a b c d e f g h i")
	require.True(t, ok)
	assert.Equal(t, []string{"ihgfedcba:rev"}, got)
}

func TestCronIdsCountUp(t *testing.T) {
	c := NewCronTable((&recorder{}).fire, (&recorder{}).announce)
	t.Cleanup(c.StopAll)
	var out []string
	c.HandleCommand("after", []string{"1h", ";a"}, collect(&out))
	c.HandleCommand("after", []string{"1h", ";b"}, collect(&out))
	require.Len(t, out, 2)
	assert.Contains(t, out[0], "[id 0]")
	assert.Contains(t, out[1], "[id 1]")
}
