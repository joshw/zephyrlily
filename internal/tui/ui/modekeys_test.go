package ui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/joshw/zephyrlily/internal/tui/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Tests for the keys of the modal input states: incremental search, the
// reconnect prompt, and bracketed paste in each mode.

// dispatchKeys feeds keys through the same mode routing Update uses for key
// presses, so a key that ends a mode is followed by keys in the next one.
func dispatchKeys(t *testing.T, m Model, keys ...string) (Model, tea.Cmd) {
	t.Helper()
	var cmd tea.Cmd
	for _, k := range keys {
		var upd tea.Model
		switch {
		case m.reconnectPrompt:
			upd, cmd = m.handleReconnectKey(keyMsg(t, k))
		case m.searchMode:
			upd, cmd = m.handleSearchKey(keyMsg(t, k))
		default:
			upd, cmd = m.handleNormalKey(keyMsg(t, k))
		}
		m = upd.(Model)
	}
	return m, cmd
}

func chars(s string) []string {
	out := make([]string, len(s))
	for i := range s {
		out[i] = s[i : i+1]
	}
	return out
}

func TestSearchKeys(t *testing.T) {
	history := []string{"alpha one", "beta two", "alpha three"}
	keys := func(groups ...[]string) []string {
		var out []string
		for _, g := range groups {
			out = append(out, g...)
		}
		return out
	}
	k := func(ks ...string) []string { return ks }

	tests := []struct {
		name       string
		keys       []string
		want       string
		wantSearch bool
	}{
		{"C-r finds the newest match", keys(k("ctrl+r"), chars("al")), "|alpha three", true},
		{"matching ignores case", keys(k("ctrl+r"), chars("BETA")), "|beta two", true},
		{"C-r again finds an older one", keys(k("ctrl+r"), chars("al"), k("ctrl+r")), "|alpha one", true},
		{"C-r stops at the oldest", keys(k("ctrl+r"), chars("al"), k("ctrl+r", "ctrl+r")), "|alpha one", true},
		{"C-s goes back toward newer", keys(k("ctrl+r"), chars("al"), k("ctrl+r", "ctrl+s")), "|alpha three", true},
		{"C-r with no pattern does nothing", k("ctrl+r", "ctrl+r"), "draft|", true},
		{"C-s searches forward from the oldest line", keys(k("ctrl+s"), chars("a")), "dr|aft", true},
		{"a failing pattern keeps the last match", keys(k("ctrl+r"), chars("alx")), "|alpha three", true},
		{"backspace widens the pattern again", keys(k("ctrl+r"), chars("bez"), k("backspace")), "|beta two", true},
		{"ctrl+h is backspace", keys(k("ctrl+r"), chars("bez"), k("ctrl+h")), "|beta two", true},
		{"backspace to empty restores the line", keys(k("ctrl+r"), chars("b"), k("backspace")), "draft|", true},
		{"backspace with no pattern does nothing", k("ctrl+r", "backspace"), "draft|", true},
		{"space is part of the pattern", keys(k("ctrl+r"), chars("a"), k("space"), chars("o")), "alph|a one", true},
		{"alt chords are not typed into the pattern", keys(k("ctrl+r"), chars("be"), k("alt+x")), "|beta two", true},
		{"enter accepts the match", keys(k("ctrl+r"), chars("beta"), k("enter")), "|beta two", false},
		{"ctrl+j accepts", keys(k("ctrl+r"), chars("beta"), k("ctrl+j")), "|beta two", false},
		{"esc restores the line", keys(k("ctrl+r"), chars("beta"), k("esc")), "draft|", false},
		{"C-g restores the line", keys(k("ctrl+r"), chars("beta"), k("ctrl+g")), "draft|", false},
		{"keys after accepting edit the match", keys(k("ctrl+r"), chars("beta"), k("enter", "ctrl+k")), "|", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := editModel(t, "draft|")
			m.history = history
			m, _ = dispatchKeys(t, m, tt.keys...)
			assert.Equal(t, tt.want, withCursor(m))
			assert.Equal(t, tt.wantSearch, m.searchMode)
		})
	}
}

func TestSearchMatchingHelpers(t *testing.T) {
	assert.Equal(t, 0, firstMatchAtLeast("abcabc", "abc", -5), "a negative start is the start")
	assert.Equal(t, 3, firstMatchAtLeast("abcabc", "abc", 1))
	assert.Equal(t, -1, firstMatchAtLeast("abcabc", "abc", 4))
	assert.Equal(t, -1, firstMatchAtLeast("abc", "abc", 4), "a start past the end finds nothing")
	assert.Equal(t, 3, firstMatchAtLeast("abcABC", "abc", 1), "text is matched case-insensitively")

	assert.Equal(t, 3, lastMatchAtMost("abcabc", "abc", 99), "a limit past the end is the end")
	assert.Equal(t, 0, lastMatchAtMost("abcabc", "abc", 2))
	assert.Equal(t, -1, lastMatchAtMost("abcabc", "abc", -1))
	assert.Equal(t, -1, lastMatchAtMost("xyz", "abc", 3))
	assert.Equal(t, 0, lastMatchAtMost("ABC", "abc", 0))
}

func reconnectModel(t *testing.T) Model {
	t.Helper()
	logChan, _ := NewLogger()
	m := New(client.New(""), logChan)
	m.authMode = false
	m = sizeTo(t, m, 80, 24)
	m.reconnectPrompt = true
	m.reconnectAttempt = 3
	return m
}

func TestReconnectPromptKeys(t *testing.T) {
	for _, k := range []string{"y", "Y", "enter", "ctrl+m", "ctrl+j"} {
		t.Run("yes "+k, func(t *testing.T) {
			m, cmd := dispatchKeys(t, reconnectModel(t), k)
			assert.False(t, m.reconnectPrompt)
			assert.True(t, m.authInProgress)
			assert.Equal(t, autoReconnectAttempts, m.reconnectAttempt,
				"after asking once, a failure comes straight back to the user")
			require.NotEmpty(t, m.output)
			assert.Equal(t, "(reconnecting…)", m.output[len(m.output)-1].Data)
			assert.NotNil(t, cmd, "a reconnect is started")
		})
	}
	for _, k := range []string{"n", "N", "esc", "ctrl+c"} {
		t.Run("no "+k, func(t *testing.T) {
			_, cmd := dispatchKeys(t, reconnectModel(t), k)
			require.NotNil(t, cmd)
			assert.IsType(t, tea.QuitMsg{}, cmd())
		})
	}
	t.Run("other keys are ignored", func(t *testing.T) {
		before := reconnectModel(t)
		m, cmd := dispatchKeys(t, before, "x", "ctrl+r", "up")
		assert.Nil(t, cmd)
		assert.True(t, m.reconnectPrompt)
		assert.Equal(t, before.reconnectAttempt, m.reconnectAttempt)
		assert.Len(t, m.output, len(before.output))
	})
}

func paste(m Model, text string) Model {
	upd, _ := m.handlePaste(tea.PasteMsg{Content: text})
	return upd.(Model)
}

func TestPasteByMode(t *testing.T) {
	t.Run("into the input line at the cursor", func(t *testing.T) {
		m := paste(editModel(t, "ab|cd"), "XY")
		assert.Equal(t, "abXY|cd", withCursor(m))
	})

	t.Run("control characters are dropped", func(t *testing.T) {
		m := paste(editModel(t, "|"), "a\x01b\x7fc\x1bd")
		assert.Equal(t, "abcd|", withCursor(m))
	})

	t.Run("a pasted ; does not expand the name before it", func(t *testing.T) {
		m := editModel(t, "ali|")
		m.client = completionClient(t)
		m = paste(m, ";")
		assert.Equal(t, "ali;|", withCursor(m))
		// …while a typed one does.
		m = pressKeys(t, editModelWithClient(t, "ali|", m.client), ";")
		assert.Equal(t, "alice;|", withCursor(m))
	})

	t.Run("into the search pattern", func(t *testing.T) {
		m := editModel(t, "draft|")
		m.history = []string{"alpha one", "beta two"}
		m, _ = dispatchKeys(t, m, "ctrl+r")
		m = paste(m, "ta t")
		assert.Equal(t, "ta t", m.searchBuf)
		assert.Equal(t, "be|ta two", withCursor(m))
		assert.True(t, m.searchMode)
	})

	t.Run("ignored at the reconnect prompt", func(t *testing.T) {
		m := reconnectModel(t)
		before := m.inputValue
		m = paste(m, "hello")
		assert.Equal(t, before, m.inputValue)
		assert.True(t, m.reconnectPrompt)
	})

	t.Run("into the focused login field", func(t *testing.T) {
		logChan, _ := NewLogger()
		m := New(client.New(""), logChan)
		require.True(t, m.authMode)
		m = paste(m, "kiwi")
		assert.Equal(t, "kiwi", m.usernameInput.Value())
		assert.Empty(t, m.passwordInput.Value())
	})
}

func editModelWithClient(t *testing.T, line string, c *client.Client) Model {
	t.Helper()
	m := editModel(t, line)
	m.client = c
	return m
}

func TestStripControl(t *testing.T) {
	assert.Equal(t, "plain text", stripControl("plain text"))
	assert.Equal(t, "ab", stripControl("a\tb"))
	assert.Equal(t, "ab", stripControl("\x00a\x1fb\x7f"))
	assert.Equal(t, " ~", stripControl(" ~"), "space and ~ are the printable ends")
	assert.Equal(t, "", stripControl("\n\r"))
}
