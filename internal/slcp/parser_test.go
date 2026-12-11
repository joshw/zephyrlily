package slcp

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParse_Dispatch(t *testing.T) {
	tests := []struct {
		name     string
		line     string
		wantType MsgType
		wantText string // empty means not checked / expected empty
	}{
		{name: "login prompt", line: "login:", wantType: MsgLoginPrompt},
		{name: "password prompt", line: "password:", wantType: MsgPassPrompt},
		{name: "connected", line: "%connected #123", wantType: MsgConnected},
		{name: "pong", line: "%pong", wantType: MsgPong},
		{name: "sync begin", line: "%SLCP-SYNC START", wantType: MsgSyncBegin},
		{name: "sync end", line: "%SLCP-SYNC END", wantType: MsgSyncEnd},
		// Delimiter token is matched tolerantly, so the older beginning/ending
		// wording still classifies correctly rather than falling through to raw.
		{name: "sync begin legacy", line: "%SLCP-SYNC beginning", wantType: MsgSyncBegin},
		{name: "sync end legacy", line: "%SLCP-SYNC ending", wantType: MsgSyncEnd},
		{name: "prompt", line: "%prompt -> ", wantType: MsgPrompt, wantText: "-> "},
		{name: "options", line: "%options +prompt +connected", wantType: MsgOptions, wantText: "+prompt +connected"},
		{name: "export_file", line: "%export_file OKAY", wantType: MsgExportFile, wantText: "OKAY"},
		{name: "raw fallback", line: "hello world", wantType: MsgRaw, wantText: "hello world"},
		{name: "empty line is raw", line: "", wantType: MsgRaw, wantText: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg, err := Parse(tt.line)
			require.NoError(t, err)
			require.NotNil(t, msg)
			assert.Equal(t, tt.wantType, msg.Type)
			assert.Equal(t, tt.line, msg.Raw)
			if tt.wantText != "" {
				assert.Equal(t, tt.wantText, msg.Text)
			}
		})
	}
}

func TestParse_RoutesToParseParams(t *testing.T) {
	tests := []struct {
		line     string
		wantType MsgType
	}{
		{"%NOTIFY EVENT=connect", MsgNotify},
		{"%USER HANDLE=#1", MsgUser},
		{"%DISC HANDLE=#2", MsgDisc},
		{"%GROUP NAME=friends", MsgGroup},
		{"%DATA NAME=whoami VALUE=#1", MsgData},
		{"%server version=2.0", MsgServer},
	}
	for _, tt := range tests {
		t.Run(tt.line, func(t *testing.T) {
			msg, err := Parse(tt.line)
			require.NoError(t, err)
			assert.Equal(t, tt.wantType, msg.Type)
			assert.NotNil(t, msg.Params)
		})
	}
}

func TestParse_CmdBound(t *testing.T) {
	t.Run("begin with label", func(t *testing.T) {
		msg, err := Parse("%begin [42] /who")
		require.NoError(t, err)
		assert.Equal(t, MsgCmdBegin, msg.Type)
		assert.Equal(t, 42, msg.CmdID)
		assert.Equal(t, "/who", msg.Text)
	})

	t.Run("end without label", func(t *testing.T) {
		msg, err := Parse("%end [42]")
		require.NoError(t, err)
		assert.Equal(t, MsgCmdEnd, msg.Type)
		assert.Equal(t, 42, msg.CmdID)
		assert.Equal(t, "", msg.Text)
	})

	t.Run("non-numeric id is an error", func(t *testing.T) {
		// "%begin [" prefix matches, but the id "x" fails to parse.
		_, err := Parse("%begin [x] foo")
		require.Error(t, err)
	})
}

func TestParseCmdBound_MissingBracket(t *testing.T) {
	// parseCmdBound is reachable directly to exercise the missing-"]" path,
	// which Parse's prefix guard otherwise hides.
	_, err := parseCmdBound("%begin [42 oops", MsgCmdBegin)
	require.Error(t, err)
}

func TestParseParams_SimpleValue(t *testing.T) {
	msg, err := parseParams("HANDLE=#123 NAME=alice", MsgUser)
	require.NoError(t, err)
	assert.Equal(t, "#123", msg.Params["HANDLE"])
	assert.Equal(t, "alice", msg.Params["NAME"])
}

func TestParseParams_LengthPrefixed(t *testing.T) {
	// BLURB has length 11 and its data contains spaces.
	msg, err := parseParams("HANDLE=#1 BLURB=11=hello world NAME=bob", MsgUser)
	require.NoError(t, err)
	assert.Equal(t, "#1", msg.Params["HANDLE"])
	assert.Equal(t, "hello world", msg.Params["BLURB"])
	assert.Equal(t, "bob", msg.Params["NAME"])
}

func TestParseParams_BooleanFlag(t *testing.T) {
	msg, err := parseParams("EVENT=public EMPTY NOTIFY", MsgNotify)
	require.NoError(t, err)
	assert.Equal(t, "public", msg.Params["EVENT"])
	assert.Equal(t, "1", msg.Params["EMPTY"])
	assert.Equal(t, "1", msg.Params["NOTIFY"])
}

func TestParseParams_Errors(t *testing.T) {
	t.Run("truncated length-prefixed data", func(t *testing.T) {
		_, err := parseParams("BLURB=20=too short", MsgUser)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "truncated")
	})
}

func TestParseNotify(t *testing.T) {
	t.Run("flags and lowercasing", func(t *testing.T) {
		m, err := parseParams("EVENT=CONNECT SOURCE=#1 STAMP TIME=1700000000", MsgNotify)
		require.NoError(t, err)
		ev, err := ParseNotify(m)
		require.NoError(t, err)
		assert.Equal(t, "connect", ev.Event)
		assert.Equal(t, "#1", ev.Source)
		assert.True(t, ev.Stamp)
		assert.Equal(t, int64(1700000000), ev.Time)
	})

	t.Run("message events force notify on", func(t *testing.T) {
		m, err := parseParams("EVENT=emote SOURCE=#1 VALUE=5=waves", MsgNotify)
		require.NoError(t, err)
		ev, err := ParseNotify(m)
		require.NoError(t, err)
		assert.True(t, ev.Notify, "emote should force Notify on even without NOTIFY flag")
		assert.Equal(t, "waves", ev.Value)
	})

	t.Run("recips and targets split on comma", func(t *testing.T) {
		m, err := parseParams("EVENT=permit SOURCE=#1 RECIPS=#2,#3 TARGETS=#4", MsgNotify)
		require.NoError(t, err)
		ev, err := ParseNotify(m)
		require.NoError(t, err)
		assert.Equal(t, []string{"#2", "#3"}, ev.Recips)
		assert.Equal(t, []string{"#4"}, ev.Targets)
	})

	t.Run("empty recips yield nil", func(t *testing.T) {
		m, err := parseParams("EVENT=connect SOURCE=#1", MsgNotify)
		require.NoError(t, err)
		ev, err := ParseNotify(m)
		require.NoError(t, err)
		assert.Nil(t, ev.Recips)
		assert.Nil(t, ev.Targets)
	})

	t.Run("wrong type guard", func(t *testing.T) {
		_, err := ParseNotify(&Message{Type: MsgUser})
		require.Error(t, err)
	})
}

func TestParseUser(t *testing.T) {
	m, err := parseParams("HANDLE=#1 NAME=alice BLURB=2=hi STATE=here PRONOUN=they", MsgUser)
	require.NoError(t, err)
	u, err := ParseUser(m)
	require.NoError(t, err)
	assert.Equal(t, "#1", u.Handle)
	assert.Equal(t, "alice", u.Name)
	assert.Equal(t, "hi", u.Blurb)
	assert.Equal(t, "here", u.State)
	assert.Equal(t, "they", u.Pronoun)

	_, err = ParseUser(&Message{Type: MsgDisc})
	require.Error(t, err)
}

func TestParseDisc(t *testing.T) {
	m, err := parseParams("HANDLE=#9 NAME=cafe TITLE=5=Hello CREATION=1700000000", MsgDisc)
	require.NoError(t, err)
	d, err := ParseDisc(m)
	require.NoError(t, err)
	assert.Equal(t, "#9", d.Handle)
	assert.Equal(t, "cafe", d.Name)
	assert.Equal(t, "Hello", d.Title)
	assert.Equal(t, int64(1700000000), d.Creation)

	_, err = ParseDisc(&Message{Type: MsgUser})
	require.Error(t, err)
}

func TestParseGroup(t *testing.T) {
	m, err := parseParams("NAME=friends MEMBERS=#1,#2,#3", MsgGroup)
	require.NoError(t, err)
	g, err := ParseGroup(m)
	require.NoError(t, err)
	assert.Equal(t, "friends", g.Name)
	assert.Equal(t, []string{"#1", "#2", "#3"}, g.Members)

	_, err = ParseGroup(&Message{Type: MsgUser})
	require.Error(t, err)
}

func TestSplitCommandPrefix(t *testing.T) {
	tests := []struct {
		name     string
		line     string
		wantID   int
		wantRest string
		wantOK   bool
	}{
		{name: "tagged line", line: "%command [42] hello", wantID: 42, wantRest: "hello", wantOK: true},
		{name: "tagged empty rest", line: "%command [7] ", wantID: 7, wantRest: "", wantOK: true},
		{name: "rest containing brackets", line: "%command [9] a [b] c", wantID: 9, wantRest: "a [b] c", wantOK: true},
		{name: "untagged line", line: "hello world", wantRest: "hello world"},
		{name: "no closing bracket", line: "%command [42 hello", wantRest: "%command [42 hello"},
		{name: "non-numeric id", line: "%command [x] hello", wantRest: "%command [x] hello"},
		{name: "no trailing space", line: "%command [42]", wantRest: "%command [42]"},
		{name: "empty line", line: "", wantRest: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, rest, ok := SplitCommandPrefix(tt.line)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantID, id)
			assert.Equal(t, tt.wantRest, rest)
		})
	}
}

// Edge cases of the parameter syntax, each pinned to the exact result.
func TestParseParams_EdgeCases(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want map[string]string
	}{
		// A length with a 9 in it: every digit counts toward the length.
		{"length containing 9", "VALUE=9=abc defgh NEXT=1", map[string]string{"VALUE": "abc defgh", "NEXT": "1"}},
		{"length of 19", "VALUE=19=0123456789 12345678", map[string]string{"VALUE": "0123456789 12345678"}},
		// Length-prefixed data may run to the very end of the line.
		{"data ending the line", "NAME=bob BLURB=5=a b c", map[string]string{"NAME": "bob", "BLURB": "a b c"}},
		{"zero-length data", "BLURB=0= NAME=bob", map[string]string{"BLURB": "", "NAME": "bob"}},
		// A plain value ending the line, all digits.
		{"digits ending the line", "TIME=1799999999", map[string]string{"TIME": "1799999999"}},
		// '=' with no digits before it is part of a plain value, not a length.
		{"value starting with =", "KEY==foo NEXT=x", map[string]string{"KEY": "=foo", "NEXT": "x"}},
		{"digits not followed by = are a plain value", "KEY=123abc", map[string]string{"KEY": "123abc"}},
		{"empty plain value", "RECIPS= NAME=bob", map[string]string{"RECIPS": "", "NAME": "bob"}},
		// Spacing.
		{"trailing space", "A=1 ", map[string]string{"A": "1"}},
		{"extra spaces", "  A=1   B=2  ", map[string]string{"A": "1", "B": "2"}},
		{"only spaces", "   ", map[string]string{}},
		{"empty", "", map[string]string{}},
		{"flag ending the line", "A=1 FLAG", map[string]string{"A": "1", "FLAG": "1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg, err := parseParams(tt.in, MsgUser)
			require.NoError(t, err)
			assert.Equal(t, tt.want, msg.Params)
			assert.Equal(t, tt.in, msg.Raw)
			assert.Equal(t, MsgUser, msg.Type)
		})
	}
}

func TestParseParams_TruncationErrorSaysWhatIsMissing(t *testing.T) {
	_, err := parseParams("BLURB=20=too short", MsgUser)
	require.EqualError(t, err, `param "BLURB" data truncated (need 20 bytes, have 9)`)
}

func TestParseNotify_NotifyFlag(t *testing.T) {
	parse := func(s string) *NotifyEvent {
		t.Helper()
		m, err := parseParams(s, MsgNotify)
		require.NoError(t, err)
		ev, err := ParseNotify(m)
		require.NoError(t, err)
		return ev
	}
	assert.False(t, parse("EVENT=connect SOURCE=#1").Notify)
	assert.True(t, parse("EVENT=connect SOURCE=#1 NOTIFY").Notify)
	assert.False(t, parse("EVENT=connect SOURCE=#1").Stamp)
	assert.False(t, parse("EVENT=connect SOURCE=#1").Empty)
	assert.True(t, parse("EVENT=public SOURCE=#1 EMPTY").Empty)
	for _, e := range []string{"public", "private", "emote"} {
		assert.True(t, parse("EVENT="+e+" SOURCE=#1").Notify, e)
	}
	// An empty list is no list, not one empty entry.
	ev := parse("EVENT=permit SOURCE=#1 RECIPS= TARGETS=")
	assert.Nil(t, ev.Recips)
	assert.Nil(t, ev.Targets)
}

func TestParseGroup_EmptyMembers(t *testing.T) {
	m, err := parseParams("NAME=friends MEMBERS=", MsgGroup)
	require.NoError(t, err)
	g, err := ParseGroup(m)
	require.NoError(t, err)
	assert.Nil(t, g.Members)
}
