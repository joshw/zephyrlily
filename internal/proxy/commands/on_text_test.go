package commands

import (
	"testing"
	"time"

	"github.com/joshw/zephyrlily/internal/slcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// on runs an %on command and returns what it printed.
func on(o *OnTable, raw string) []string {
	var out []string
	o.HandleCommand(raw, onState(), collect(&out))
	return out
}

func TestOnConfirmationText(t *testing.T) {
	tests := []struct{ cmd, want string }{
		{`public ";hi"`, `(on public events, I will run ";hi" [id 0].)`},
		{`PRIVATE from alice ;hi`, `(on private events from Alice, I will run ";hi" [id 0].)`},
		{`public to BAR ;hi`, `(on public events to bar, I will run ";hi" [id 0].)`},
		{`public like "Ping (.*)" ;hi`, `(on public events like "Ping (.*)", I will run ";hi" [id 0].)`},
		{`public value foo ;hi`, `(on public events with value "foo", I will run ";hi" [id 0].)`},
		{`public once 2h ;hi`, `(on public events no more than once per 2h0m0s, I will run ";hi" [id 0].)`},
		{`public once every 5m ;hi`, `(on public events no more than once per 5m0s, I will run ";hi" [id 0].)`},
		{`public once a 1d ;hi`, `(on public events no more than once per 24h0m0s, I will run ";hi" [id 0].)`},
		{`public random 3 ;hi`, `(on public events randomly, I will run ";hi" [id 0].)`},
		{`public FROM Alice TO bar LIKE x VALUE v ONCE 1h RANDOM 2 Bob;hi there`,
			`(on public events from Alice to bar like "x" with value "v" no more than once per 1h0m0s randomly, I will run "Bob;hi there" [id 0].)`},
	}
	for _, tt := range tests {
		o, _ := newOn()
		assert.Equal(t, []string{tt.want}, on(o, tt.cmd), tt.cmd)
	}
}

func TestOnIdsCountUp(t *testing.T) {
	o, _ := newOn()
	on(o, "public ;a")
	assert.Equal(t, []string{`(on public events, I will run ";b" [id 1].)`}, on(o, "public ;b"))
	on(o, "clear 0")
	assert.Equal(t, []string{`(on public events, I will run ";c" [id 2].)`}, on(o, "public ;c"),
		"ids are never reused")
}

func TestOnListText(t *testing.T) {
	o, _ := newOn()
	assert.Equal(t, []string{"(no %on handlers are registered)"}, on(o, ""))

	on(o, `public ;plain`)
	on(o, `emote ;gone`)
	on(o, `public from Alice to bar like "a b" value v random 2 once 1h ;all`)
	on(o, "clear 1")

	want := []string{
		" Id  Trigger",
		"  0  TYPE public",
		"     => ;plain",
		`  2  TYPE public FROM Alice TO bar LIKE "a b" VALUE "v" RANDOM 2 ONCE 1h0m0s`,
		"     => ;all",
	}
	assert.Equal(t, want, on(o, "list"))
	assert.Equal(t, want, on(o, "LIST"))
	assert.Equal(t, want, on(o, "  "))
}

func TestOnCommandErrors(t *testing.T) {
	tests := []struct{ cmd, want string }{
		{"clear", onUsage},
		{"clear 1 2", onUsage},
		{"clear abc", "(not a handler id: abc)"},
		{"clear 7", "(%on handler id 7 not found)"},
		{"public", onUsage},
		{"public from", onUsage},
		{"public from Alice", onUsage},
		{"public like x", onUsage},
		{"public once", onUsage},
		{"public once a", onUsage},
		{"public once every", onUsage},
		{"public once soon ;x", `(bad interval "soon"; see %help interval)`},
		{"public to Nobody ;x", "(Nobody not found)"},
		{"public random 0 ;x", `(random needs a positive number, got "0")`},
		{"public random many ;x", `(random needs a positive number, got "many")`},
	}
	for _, tt := range tests {
		o, _ := newOn()
		assert.Equal(t, []string{tt.want}, on(o, tt.cmd), tt.cmd)
		assert.Equal(t, 0, o.Count(), "%q registers nothing", tt.cmd)
	}

	o, _ := newOn()
	out := on(o, "public like ( ;x")
	require.Len(t, out, 1)
	assert.Contains(t, out[0], `(bad regexp "(":`)
}

// The shortest valid spec: an event and an action, nothing else.
func TestOnTwoWordSpec(t *testing.T) {
	o, r := newOn()
	on(o, "public ;hi")
	o.Dispatch(&slcp.NotifyEvent{Event: "public", Source: "#1"}, onState())
	assert.Equal(t, []string{";hi"}, r.firedCopy())
}

func TestOnEventTypeMustMatch(t *testing.T) {
	o, r := newOn()
	on(o, "Public ;hi")
	o.Dispatch(&slcp.NotifyEvent{Event: "private", Source: "#1"}, onState())
	assert.Empty(t, r.firedCopy())
	o.Dispatch(&slcp.NotifyEvent{Event: "public", Source: "#1"}, onState())
	assert.Equal(t, []string{";hi"}, r.firedCopy(), "the event type is case-insensitive")
}

func TestOnLikeIgnoresCase(t *testing.T) {
	o, r := newOn()
	on(o, `public like PING ;pong`)
	o.Dispatch(&slcp.NotifyEvent{Event: "public", Source: "#1", Value: "a ping"}, onState())
	assert.Equal(t, []string{";pong"}, r.firedCopy())
}

func TestOnRandomOneAlwaysFires(t *testing.T) {
	o, r := newOn()
	on(o, "public random 1 ;hi")
	for range 5 {
		o.Dispatch(&slcp.NotifyEvent{Event: "public", Source: "#1"}, onState())
	}
	assert.Len(t, r.firedCopy(), 5)
}

// once N fires again as soon as N has passed, and not a moment before.
func TestOnOnceThrottleBoundary(t *testing.T) {
	o, _ := newOn()
	on(o, "public once 1h ;hi")
	h := o.handlers[0]
	ev := &slcp.NotifyEvent{Event: "public", Source: "#1"}
	s := onState()
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	require.True(t, h.matches(ev, s, t0))
	assert.False(t, h.matches(ev, s, t0.Add(time.Hour-time.Nanosecond)))
	assert.True(t, h.matches(ev, s, t0.Add(time.Hour)))
	assert.False(t, h.matches(ev, s, t0.Add(time.Hour+time.Minute)), "the hour restarts at each fire")
}

func TestOnSubstitutions(t *testing.T) {
	s := onState()
	s.ApplyUser(&slcp.UserRecord{Handle: "#4", Name: "Sue D Nymme"})

	tests := []struct {
		name, spec string
		ev         slcp.NotifyEvent
		want       string
	}{
		{"all nine groups", `public like "(a)(b)(c)(d)(e)(f)(g)(h)(i)" "$9$8$7$6$5$4$3$2$1"`,
			slcp.NotifyEvent{Value: "abcdefghi"}, "ihgfedcba"},
		{"unmatched groups are empty", `public like "x(y)?" "[$1][$2]"`,
			slcp.NotifyEvent{Value: "x"}, "[][]"},
		{"$1 without like is left alone", `public "$1 $value"`,
			slcp.NotifyEvent{Value: "v"}, "$1 v"},
		{"a sender's spaces become _", `public "$sender;hi"`,
			slcp.NotifyEvent{Source: "#4"}, "Sue_D_Nymme;hi"},
		{"an unknown sender is its handle", `public "$sender;hi"`,
			slcp.NotifyEvent{Source: "#99"}, "#99;hi"},
		{"targets are a list", `public "$target;hi"`,
			slcp.NotifyEvent{Source: "#1", Recips: []string{"#2", "#4", "#98"}}, "Bob,Sue_D_Nymme,#98;hi"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o, r := newOn()
			o.HandleCommand(tt.spec, s, collect(new([]string)))
			ev := tt.ev
			ev.Event = "public"
			if ev.Source == "" {
				ev.Source = "#1"
			}
			o.Dispatch(&ev, s)
			assert.Equal(t, []string{tt.want}, r.firedCopy())
		})
	}
}
