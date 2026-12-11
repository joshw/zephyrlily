package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// msgEvent builds a notify event the way the proxy delivers it, proxy text
// included, so the tests show that message events take the TUI's own rich
// rendering rather than the proxy's plain summary.
func msgEvent(event, source, value string, recips ...string) map[string]interface{} {
	rs := make([]interface{}, len(recips))
	for i, r := range recips {
		rs[i] = r
	}
	return map[string]interface{}{
		"event":  event,
		"source": source,
		"value":  value,
		"recips": rs,
		"text":   "proxy summary, which must not be shown",
		"entities": map[string]interface{}{
			"#1": map[string]interface{}{"name": "Alice", "blurb": "busy"},
			"#2": map[string]interface{}{"name": "Bob"},
			"#3": map[string]interface{}{"name": "Carol"},
			"#5": map[string]interface{}{"name": "cafe"},
		},
	}
}

func stamped(d map[string]interface{}, epoch int64) map[string]interface{} {
	d["stamp"] = true
	d["time"] = float64(epoch)
	return d
}

func TestFormatEvent_Messages(t *testing.T) {
	const epoch = int64(1700000000)
	lt := time.Unix(epoch, 0) // formatEvent shows local time
	hhmm := fmt.Sprintf("%02d:%02d", lt.Hour(), lt.Minute())

	tests := []struct {
		name string
		d    map[string]interface{}
		want string
	}{
		{"public to a discussion",
			msgEvent("public", "#1", "hello", "#5"),
			"\n -> From Alice [busy], to cafe:\n - hello"},
		{"public with no recipients",
			msgEvent("public", "#1", "hello"),
			"\n -> From Alice [busy]:\n - hello"},
		{"public, stamped",
			stamped(msgEvent("public", "#2", "hello", "#5", "#3"), epoch),
			"\n -> (" + hhmm + ") From Bob, to cafe, Carol:\n - hello"},
		{"public trims the message",
			msgEvent("public", "#1", "  hello  ", "#5"),
			"\n -> From Alice [busy], to cafe:\n - hello"},
		{"public from an unknown user shows the handle",
			msgEvent("public", "#9", "hello", "#5"),
			"\n -> From #9, to cafe:\n - hello"},
		{"one-on-one private does not list the recipient",
			msgEvent("private", "#1", "psst", "#2"),
			"\n >> Private message from Alice [busy]:\n - psst"},
		{"group private lists everyone",
			msgEvent("private", "#1", "psst", "#2", "#3"),
			"\n >> Private message from Alice [busy], to Bob, Carol:\n - psst"},
		{"private, stamped",
			stamped(msgEvent("private", "#3", "psst", "#2"), epoch),
			"\n >> (" + hhmm + ") Private message from Carol:\n - psst"},
		{"pa",
			msgEvent("pa", "#1", "hear ye"),
			"** Public address message from Alice [busy]: hear ye **"},
		{"emote",
			msgEvent("emote", "#3", " waves", "#5"),
			"> (to cafe) Carol waves"},
		{"emote, stamped",
			stamped(msgEvent("emote", "#3", " waves", "#5"), epoch),
			"> (" + hhmm + ", to cafe) Carol waves"},
		{"emote with nothing after the name",
			msgEvent("emote", "#3", "  ", "#5"),
			"> (to cafe) Carol"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, stripStyle(formatEvent(tt.d, 80)))
		})
	}
}

// A long message wraps to the width, and every continuation line keeps the
// message prefix so it still reads as part of the same message.
func TestFormatEvent_LongMessagesWrapWithPrefix(t *testing.T) {
	words := strings.Repeat("lorem ipsum dolor ", 12)
	const width = 30

	for _, tc := range []struct {
		event, prefix string
	}{
		{"public", " - "},
		{"private", " - "},
		{"emote", "> "},
	} {
		t.Run(tc.event, func(t *testing.T) {
			out := stripStyle(formatEvent(msgEvent(tc.event, "#3", " "+words, "#5"), width))
			lines := strings.Split(strings.TrimPrefix(out, "\n"), "\n")
			// Line 0 is the header (public, private) or the header plus the
			// start of the text (emote); every line after it is message text.
			body := lines[1:]
			assert.Greater(t, len(body), 2, "the message must have wrapped")
			for _, l := range body {
				assert.LessOrEqual(t, len(l), width, "line overflows: %q", l)
				assert.True(t, strings.HasPrefix(l, tc.prefix), "continuation %q lacks %q", l, tc.prefix)
			}
			for _, w := range []string{"lorem", "ipsum", "dolor"} {
				assert.Equal(t, 12, strings.Count(out, w), "wrapping lost or split %q", w)
			}
		})
	}
}

// Events the proxy has already worded are shown as it worded them, wrapped to
// the width.
func TestFormatEvent_ProxyTextWrapsToWidth(t *testing.T) {
	d := map[string]interface{}{
		"event": "retitle",
		"text":  `*** Alice has changed the title of cafe to "a rather long title that will not fit" ***`,
	}
	const width = 30
	out := stripStyle(formatEvent(d, width))
	lines := strings.Split(out, "\n")
	assert.Greater(t, len(lines), 1, "the text must have wrapped")
	for _, l := range lines {
		assert.LessOrEqual(t, len(l), width-2, "line overflows: %q", l)
	}
	assert.Equal(t, strings.Fields(d["text"].(string)), strings.Fields(out), "no words lost or changed")
}

// An event that arrives without proxy text (an unknown type, or a proxy older
// than 2cbad9c) is shown raw rather than dropped.
func TestFormatEvent_UnknownEventWithoutText(t *testing.T) {
	d := map[string]interface{}{"event": "wibble", "source": "#1", "value": "x"}
	assert.Equal(t, "[wibble] #1 x", stripStyle(formatEvent(d, 80)))
}
