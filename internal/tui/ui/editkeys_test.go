package ui

import (
	"strings"
	"testing"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/assert"
)

// editModel builds a bare model holding line, with the cursor where line has
// a '|' (the '|' itself is not part of the input).
func editModel(t *testing.T, line string) Model {
	t.Helper()
	cur := strings.IndexByte(line, '|')
	if cur < 0 {
		t.Fatalf("editModel: %q has no '|' cursor mark", line)
	}
	return Model{
		keys:        NewKeyMap(),
		input:       textarea.New(),
		width:       80,
		height:      24,
		historyPos:  -1,
		inputValue:  line[:cur] + line[cur+1:],
		inputCursor: cur,
	}
}

// withCursor renders the input line with a '|' at the cursor, the inverse of
// editModel, so a failure shows both text and cursor at a glance.
func withCursor(m Model) string {
	return m.inputValue[:m.inputCursor] + "|" + m.inputValue[m.inputCursor:]
}

// keyMsg turns "ctrl+k", "alt+d", a named key such as "delete" or "tab", or
// a single printable character into the key press a terminal would deliver.
func keyMsg(t *testing.T, spec string) tea.KeyPressMsg {
	t.Helper()
	switch spec {
	case "delete":
		return tea.KeyPressMsg{Code: tea.KeyDelete}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	case "space":
		return tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	}
	if len(spec) == 1 {
		return tea.KeyPressMsg{Code: rune(spec[0]), Text: spec}
	}
	mod, ch, ok := strings.Cut(spec, "+")
	if !ok || len(ch) != 1 {
		t.Fatalf("keyMsg: unsupported key %q", spec)
	}
	switch mod {
	case "ctrl":
		return tea.KeyPressMsg{Code: rune(ch[0]), Mod: tea.ModCtrl}
	case "alt":
		return tea.KeyPressMsg{Code: rune(ch[0]), Mod: tea.ModAlt}
	}
	t.Fatalf("keyMsg: unsupported modifier in %q", spec)
	return tea.KeyPressMsg{}
}

func pressKeys(t *testing.T, m Model, keys ...string) Model {
	t.Helper()
	for _, k := range keys {
		upd, _ := m.handleNormalKey(keyMsg(t, k))
		m = upd.(Model)
	}
	return m
}

// The readline-style editing keys, each pinned to the exact line, cursor and
// kill ring it must leave. '|' marks the cursor.
func TestEditingKeys(t *testing.T) {
	tests := []struct {
		name     string
		line     string
		keys     []string
		want     string
		killRing string
	}{
		// Deleting characters.
		{"delete removes the char under the cursor", "ab|cd", []string{"delete"}, "ab|d", ""},
		{"delete at end of line does nothing", "abc|", []string{"delete"}, "abc|", ""},
		{"C-d on a non-empty line deletes forward", "ab|cd", []string{"ctrl+d"}, "ab|d", ""},

		// Killing to the ends of the line.
		{"C-k kills to end of line", "foo |bar", []string{"ctrl+k"}, "foo |", "bar"},
		{"C-k at end of line kills nothing", "foo|", []string{"ctrl+k"}, "foo|", ""},
		{"C-u kills to start of line", "foo |bar", []string{"ctrl+u"}, "|bar", "foo "},
		{"C-u at start of line kills nothing", "|foo", []string{"ctrl+u"}, "|foo", ""},

		// Killing words.
		{"M-d kills the next word", "|foo bar", []string{"alt+d"}, "| bar", "foo"},
		{"M-d from inside a word kills its rest", "f|oo bar", []string{"alt+d"}, "f| bar", "oo"},
		{"C-w kills the previous word", "foo bar|", []string{"ctrl+w"}, "foo |", "bar"},
		{"C-w takes the spaces before the cursor with the word", "foo bar  |", []string{"ctrl+w"}, "foo |", "bar  "},

		// Consecutive kills accumulate in the kill ring, in line order.
		{"repeated M-d appends", "|foo bar baz", []string{"alt+d", "alt+d"}, "| baz", "foo bar"},
		{"repeated C-w prepends", "foo bar baz|", []string{"ctrl+w", "ctrl+w"}, "foo |", "bar baz"},
		{"C-u then C-k joins both halves", "ab|cd", []string{"ctrl+u", "ctrl+k"}, "|", "abcd"},
		{"a motion between kills starts a fresh ring", "|foo bar baz",
			[]string{"alt+d", "ctrl+f", "alt+d"}, " | baz", "bar"},

		// Yanking.
		{"C-y inserts the kill ring at the cursor", "foo |bar",
			[]string{"ctrl+k", "ctrl+a", "ctrl+y"}, "bar|foo ", "bar"},
		{"C-y with an empty kill ring does nothing", "ab|c", []string{"ctrl+y"}, "ab|c", ""},
		{"C-y twice inserts twice", "|x", []string{"ctrl+k", "ctrl+y", "ctrl+y"}, "xx|", "x"},

		// Transposing characters.
		{"C-t swaps the chars around the cursor", "ab|cd", []string{"ctrl+t"}, "acb|d", ""},
		{"C-t at end of line swaps the last two", "abc|", []string{"ctrl+t"}, "acb|", ""},
		{"C-t at start of line does nothing", "|abc", []string{"ctrl+t"}, "|abc", ""},
		{"C-t on a one-char line does nothing", "a|", []string{"ctrl+t"}, "a|", ""},

		// Transposing words, as readline does it: the word at or after the
		// cursor swaps with the one before it, and the cursor ends after both.
		{"M-t between words", "foo |bar", []string{"alt+t"}, "bar foo|", ""},
		{"M-t inside the second word", "foo ba|r", []string{"alt+t"}, "bar foo|", ""},
		{"M-t at end of line swaps the last two", "one two three|", []string{"alt+t"}, "one three two|", ""},
		{"M-t keeps what lies between the words", "foo,  |bar baz", []string{"alt+t"}, "bar,  foo| baz", ""},
		{"M-t in the first word does nothing", "f|oo", []string{"alt+t"}, "f|oo", ""},
		{"M-t at start of line does nothing", "|foo bar", []string{"alt+t"}, "|foo bar", ""},

		// Changing case.
		{"M-c capitalizes the next word", "|hELLO world", []string{"alt+c"}, "Hello| world", ""},
		{"M-c skips leading punctuation", "|  ..wORLD", []string{"alt+c"}, "  ..World|", ""},
		{"M-c from inside a word starts there", "hE|LLO", []string{"alt+c"}, "hELlo|", ""},
		{"M-u upcases the next word", "|hello world", []string{"alt+u"}, "HELLO| world", ""},
		{"M-l downcases the next word", "|HELLO WORLD", []string{"alt+l"}, "hello| WORLD", ""},
		{"M-u steps word by word", "|a b c", []string{"alt+u", "alt+u"}, "A B| c", ""},
		{"M-c with no word left does nothing", "foo|  ", []string{"alt+c"}, "foo|  ", ""},
		{"M-u with no word left does nothing", "foo|  ", []string{"alt+u"}, "foo|  ", ""},
		{"M-l with no word left does nothing", "FOO|  ", []string{"alt+l"}, "FOO|  ", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := pressKeys(t, editModel(t, tt.line), tt.keys...)
			assert.Equal(t, tt.want, withCursor(m))
			assert.Equal(t, tt.killRing, m.killRing, "kill ring")
		})
	}
}

// Up and Down walk the history and come back to the line being typed.
func TestHistoryKeys(t *testing.T) {
	m := editModel(t, "draft|")
	m.history = []string{"one", "two"}

	steps := []struct {
		key  string
		want string
	}{
		{"up", "two|"},
		{"up", "one|"},
		{"up", "one|"}, // the oldest entry is a floor
		{"down", "two|"},
		{"down", "draft|"}, // past the newest, the unsent line comes back
		{"down", "draft|"}, // and Down there does nothing
		{"ctrl+p", "two|"}, // the Emacs spellings do the same
		{"ctrl+n", "draft|"},
	}
	for i, s := range steps {
		m = pressKeys(t, m, s.key)
		assert.Equal(t, s.want, withCursor(m), "step %d (%s)", i+1, s.key)
	}
}

func TestHistoryKeysWithNoHistory(t *testing.T) {
	m := pressKeys(t, editModel(t, "dra|ft"), "up", "down")
	assert.Equal(t, "dra|ft", withCursor(m), "with no history Up and Down leave the line alone")
}

func TestAddHistoryEntrySkipsRepeats(t *testing.T) {
	var m Model
	for _, l := range []string{"a", "a", "b", "a"} {
		m = m.addHistoryEntry(l)
	}
	assert.Equal(t, []string{"a", "b", "a"}, m.history)
}
