package api

import (
	"testing"

	"github.com/joshw/zephyrlily/internal/slcp"
	"github.com/stretchr/testify/assert"
)

func TestFormatEventText(t *testing.T) {
	entities := map[string]EntityJSON{
		"#1": {Handle: "#1", Kind: "user", Name: "Alice", Blurb: "busy"},
		"#2": {Handle: "#2", Kind: "user", Name: "Bob"},
		"#5": {Handle: "#5", Kind: "disc", Name: "cafe"},
	}

	tests := []struct {
		name   string
		ev     *slcp.NotifyEvent
		whoami string
		want   string
	}{
		{
			name: "connect includes blurb",
			ev:   &slcp.NotifyEvent{Event: "connect", Source: "#1"},
			want: "*** Alice [busy] has entered lily ***",
		},
		{
			name: "disconnect with reason",
			ev:   &slcp.NotifyEvent{Event: "disconnect", Source: "#2", Value: "timeout"},
			want: "*** Bob has left lily (timeout) ***",
		},
		{
			name:   "rename other user",
			ev:     &slcp.NotifyEvent{Event: "rename", Source: "#1", Value: "Alicia"},
			whoami: "#2",
			want:   "*** Alice is now named Alicia ***",
		},
		{
			name:   "rename self uses parenthetical",
			ev:     &slcp.NotifyEvent{Event: "rename", Source: "#1", Value: "Alicia"},
			whoami: "#1",
			want:   "(you are now named Alicia)",
		},
		{
			name: "blurb cleared by other",
			ev:   &slcp.NotifyEvent{Event: "blurb", Source: "#2", Value: ""},
			want: "*** Bob has turned their blurb off ***",
		},
		{
			name: "public message summary with recip name resolved",
			ev:   &slcp.NotifyEvent{Event: "public", Source: "#1", Recips: []string{"#5"}, Value: "hello"},
			want: "From Alice [busy] to cafe: hello",
		},
		{
			name: "private message summary",
			ev:   &slcp.NotifyEvent{Event: "private", Source: "#2", Value: "psst"},
			want: "Private from Bob: psst",
		},
		{
			name: "emote",
			ev:   &slcp.NotifyEvent{Event: "emote", Source: "#1", Value: " waves"},
			want: "Alice waves",
		},
		{
			name:   "permit grants privileges to me",
			ev:     &slcp.NotifyEvent{Event: "permit", Source: "#1", Recips: []string{"#5"}, Targets: []string{"#2"}, SubEvt: "speaker"},
			whoami: "#2",
			want:   "*** Alice has given you speaker privileges to discussion cafe ***",
		},
		{
			name:   "appoint owner offered to me",
			ev:     &slcp.NotifyEvent{Event: "appoint", Source: "#1", Recips: []string{"#5"}, Targets: []string{"#2"}, SubEvt: "owner"},
			whoami: "#2",
			want:   "*** Alice has offered you ownership of discussion cafe ***",
		},
		{
			name: "unknown event falls through to generic format",
			ev:   &slcp.NotifyEvent{Event: "wibble", Source: "#1", Value: "x"},
			want: "[wibble] #1 x",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := formatEventText(tt.ev, entities, tt.whoami)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestFormatEventText_UnknownHandleFallsBackToHandle(t *testing.T) {
	// With no entity for the source, its handle is used verbatim.
	got := formatEventText(&slcp.NotifyEvent{Event: "connect", Source: "#99"}, map[string]EntityJSON{}, "")
	assert.Equal(t, "*** #99 has entered lily ***", got)
}

// TestFormatEventText_EveryBranch pins the text of each event and each
// self / me-as-target / other-user variant, since any client without its own
// formatting shows this text verbatim.
//
// Bob (#2) is "me" wherever whoami is set; Alice (#1, blurb "busy") and Carol
// (#3) are other users; cafe (#5, titled) and tea (#6) are discussions.
func TestFormatEventText_EveryBranch(t *testing.T) {
	entities := map[string]EntityJSON{
		"#1": {Handle: "#1", Kind: "user", Name: "Alice", Blurb: "busy"},
		"#2": {Handle: "#2", Kind: "user", Name: "Bob"},
		"#3": {Handle: "#3", Kind: "user", Name: "Carol"},
		"#5": {Handle: "#5", Kind: "disc", Name: "cafe", Title: "Coffee talk"},
		"#6": {Handle: "#6", Kind: "disc", Name: "tea"},
	}
	const me, alice = "#2", "#1"
	cafe := []string{"#5"}
	carol := []string{"#3"}
	mine := []string{"#2"}

	type ev = slcp.NotifyEvent
	tests := []struct {
		name   string
		whoami string
		ev     ev
		want   string
	}{
		// Messages.
		{"public with no recipients", "", ev{Event: "public", Source: alice, Value: "hi"}, "From Alice [busy]: hi"},
		{"public to several", "", ev{Event: "public", Source: alice, Recips: []string{"#5", "#3"}, Value: "hi"}, "From Alice [busy] to cafe, Carol: hi"},
		{"pa", "", ev{Event: "pa", Source: alice, Value: "hi"}, "Public address from Alice [busy]: hi"},

		// Presence.
		{"disconnect without reason", "", ev{Event: "disconnect", Source: me}, "*** Bob has left lily ***"},
		{"attach", "", ev{Event: "attach", Source: alice}, "*** Alice [busy] has reattached ***"},
		{"detach with reason", "", ev{Event: "detach", Source: alice, Value: "due to idleness"}, "*** Alice [busy] has been detached due to idleness ***"},
		{"detach", "", ev{Event: "detach", Source: alice}, "*** Alice [busy] has detached ***"},
		{"here, other", me, ev{Event: "here", Source: alice}, `*** Alice is now "here" ***`},
		{"here, self", me, ev{Event: "here", Source: me}, "(you are now here)"},
		{"here, self with blurb", alice, ev{Event: "here", Source: alice}, "(you are now here with the blurb [busy])"},
		{"away by idling", alice, ev{Event: "away", Source: alice, Value: "idle"}, `*** Alice has idled "away" ***`},
		{"away, self", alice, ev{Event: "away", Source: alice}, "(you are now away with the blurb [busy])"},
		{"away, other", me, ev{Event: "away", Source: alice}, `*** Alice is now "away" ***`},
		{"unidle", "", ev{Event: "unidle", Source: alice}, "*** Alice is now unidle ***"},

		// Identity.
		{"blurb set, self", me, ev{Event: "blurb", Source: me, Value: "napping"}, "(your blurb has been set to [napping])"},
		{"blurb off, self", me, ev{Event: "blurb", Source: me}, "(your blurb has been turned off)"},
		{"blurb set, other", me, ev{Event: "blurb", Source: alice, Value: "napping"}, "*** Alice has changed their blurb to [napping] ***"},
		{"disc info cleared, self", me, ev{Event: "info", Source: me, Recips: cafe}, "(you have cleared the info for cafe)"},
		{"disc info changed, self", me, ev{Event: "info", Source: me, Recips: cafe, Value: "x"}, "(you have changed the info for cafe)"},
		{"info cleared, self", me, ev{Event: "info", Source: me}, "(your info has been cleared)"},
		{"info changed, self", me, ev{Event: "info", Source: me, Value: "x"}, "(your info has been changed)"},
		{"disc info cleared, other", me, ev{Event: "info", Source: alice, Recips: cafe}, "*** Alice has cleared the info for discussion cafe ***"},
		{"disc info changed, other", me, ev{Event: "info", Source: alice, Recips: cafe, Value: "x"}, "*** Alice has changed the info for discussion cafe ***"},
		{"info cleared, other", me, ev{Event: "info", Source: alice}, "*** Alice has cleared their info ***"},
		{"info changed, other", me, ev{Event: "info", Source: alice, Value: "x"}, "*** Alice has changed their info ***"},

		// Discussion membership.
		{"create unnamed, self", me, ev{Event: "create", Source: me}, "(you have created a discussion)"},
		{"create unnamed, other", me, ev{Event: "create", Source: alice}, "*** Alice has created a discussion ***"},
		{"create titled, self", me, ev{Event: "create", Source: me, Recips: cafe}, `(you have created discussion cafe "Coffee talk")`},
		{"create untitled, other", me, ev{Event: "create", Source: alice, Recips: []string{"#6"}}, "*** Alice has created discussion tea ***"},
		{"destroy unnamed, self", me, ev{Event: "destroy", Source: me}, "(you have destroyed a discussion)"},
		{"destroy unnamed, other", me, ev{Event: "destroy", Source: alice}, "*** Alice has destroyed a discussion (server didn't say which) ***"},
		{"destroy, self", me, ev{Event: "destroy", Source: me, Recips: cafe}, "(you have destroyed discussion cafe)"},
		{"destroy, other", me, ev{Event: "destroy", Source: alice, Recips: cafe}, "*** Alice has destroyed discussion cafe ***"},
		{"join unnamed, self", me, ev{Event: "join", Source: me}, "(you have joined a discussion)"},
		{"join unnamed, other", me, ev{Event: "join", Source: alice}, "*** Alice has joined a discussion ***"},
		{"join, self", me, ev{Event: "join", Source: me, Recips: cafe}, "(you have joined cafe)"},
		{"join, other", me, ev{Event: "join", Source: alice, Recips: cafe}, "*** Alice is now a member of cafe ***"},
		{"quit unnamed, self", me, ev{Event: "quit", Source: me}, "(you have quit a discussion)"},
		{"quit unnamed, other", me, ev{Event: "quit", Source: alice}, "*** Alice has quit a discussion ***"},
		{"quit, self", me, ev{Event: "quit", Source: me, Recips: cafe}, "(you have quit cafe)"},
		{"quit, other", me, ev{Event: "quit", Source: alice, Recips: cafe}, "*** Alice is no longer a member of cafe ***"},
		{"retitle, self", me, ev{Event: "retitle", Source: me, Recips: cafe, Value: "New"}, `(you have changed the title of cafe to "New")`},
		{"retitle unnamed, self", me, ev{Event: "retitle", Source: me, Value: "New"}, `(you have changed a discussion title to "New")`},
		{"retitle, other", me, ev{Event: "retitle", Source: alice, Recips: cafe, Value: "New"}, `*** Alice has changed the title of cafe to "New" ***`},
		{"retitle unnamed, other", me, ev{Event: "retitle", Source: alice, Value: "New"}, `*** Alice has changed a discussion title to "New" ***`},
		{"drename", "", ev{Event: "drename", Source: alice, Recips: cafe, Value: "bistro"}, "*** Discussion -cafe is now named -bistro ***"},
		{"drename unnamed", "", ev{Event: "drename", Source: alice, Value: "bistro"}, "*** A discussion is now named -bistro ***"},

		// permit.
		{"permit with no discussion", me, ev{Event: "permit", Source: alice}, "*** Alice has changed permissions ***"},
		{"permit: I accept ownership", me, ev{Event: "permit", Source: me, Recips: cafe, Targets: mine, SubEvt: "owner"}, "(you have accepted ownership of discussion cafe)"},
		{"permit: I offer ownership", me, ev{Event: "permit", Source: me, Recips: cafe, Targets: carol, SubEvt: "owner"}, "(you have offered Carol ownership of discussion cafe)"},
		{"permit: I grant privileges", me, ev{Event: "permit", Source: me, Recips: cafe, Targets: carol, SubEvt: "speaker"}, "(you have given Carol speaker privileges to discussion cafe)"},
		{"permit: I unmoderate", me, ev{Event: "permit", Source: me, Recips: cafe, SubEvt: "speaker"}, "(cafe is no longer moderated)"},
		{"permit: offered me ownership", me, ev{Event: "permit", Source: alice, Recips: cafe, Targets: mine, SubEvt: "owner"}, "*** Alice has offered you ownership of discussion cafe ***"},
		{"permit: permitted me", me, ev{Event: "permit", Source: alice, Recips: cafe, Targets: mine}, "*** Alice has permitted you to discussion cafe ***"},
		{"permit: other offers ownership", me, ev{Event: "permit", Source: alice, Recips: cafe, Targets: carol, SubEvt: "owner"}, "*** Alice has offered Carol ownership of discussion cafe ***"},
		{"permit: other accepts ownership", me, ev{Event: "permit", Source: "#3", Recips: cafe, Targets: carol, SubEvt: "owner"}, "*** Carol has taken ownership of discussion cafe ***"},
		{"permit: other grants privileges", me, ev{Event: "permit", Source: alice, Recips: cafe, Targets: carol, SubEvt: "author"}, "*** Alice has given Carol author privileges to discussion cafe ***"},
		{"permit: other permits someone", me, ev{Event: "permit", Source: alice, Recips: cafe, Targets: carol}, "*** Alice has permitted Carol to discussion cafe ***"},
		{"permit: other unmoderates", me, ev{Event: "permit", Source: alice, Recips: cafe, SubEvt: "speaker"}, "*** Alice has unmoderated discussion cafe ***"},
		{"permit: nothing else said", me, ev{Event: "permit", Source: alice, Recips: cafe}, "*** Alice has changed permissions for discussion cafe ***"},

		// depermit.
		{"depermit with no discussion", me, ev{Event: "depermit", Source: alice}, "*** Alice has changed permissions ***"},
		{"depermit: I rescind ownership offer", me, ev{Event: "depermit", Source: me, Recips: cafe, Targets: carol, SubEvt: "owner"}, "(you have rescinded your offer to Carol for ownership of discussion cafe)"},
		{"depermit: I remove privileges", me, ev{Event: "depermit", Source: me, Recips: cafe, Targets: carol, SubEvt: "speaker"}, "(you have removed Carol's speaker privileges on discussion cafe)"},
		{"depermit: I moderate", me, ev{Event: "depermit", Source: me, Recips: cafe, SubEvt: "speaker"}, "(cafe is now moderated)"},
		{"depermit: my ownership offer rescinded", me, ev{Event: "depermit", Source: alice, Recips: cafe, Targets: mine, SubEvt: "owner"}, "*** Alice has rescinded their ownership offer of discussion cafe ***"},
		{"depermit: my privileges removed", me, ev{Event: "depermit", Source: alice, Recips: cafe, Targets: mine, SubEvt: "speaker"}, "*** Alice has removed your speaker privileges on discussion cafe ***"},
		{"depermit: me depermitted", me, ev{Event: "depermit", Source: alice, Recips: cafe, Targets: mine}, "*** Alice has depermitted you from discussion cafe ***"},
		{"depermit: other loses privileges", me, ev{Event: "depermit", Source: alice, Recips: cafe, Targets: carol, SubEvt: "author"}, "*** Alice has removed Carol's author privileges on discussion cafe ***"},
		{"depermit: other depermitted", me, ev{Event: "depermit", Source: alice, Recips: cafe, Targets: carol}, "*** Alice has depermitted Carol from discussion cafe ***"},
		{"depermit: other moderates", me, ev{Event: "depermit", Source: alice, Recips: cafe, SubEvt: "speaker"}, "*** Alice has moderated discussion cafe ***"},
		{"depermit: nothing else said", me, ev{Event: "depermit", Source: alice, Recips: cafe}, "*** Alice has changed permissions for discussion cafe ***"},

		// appoint.
		{"appoint: I accept ownership", me, ev{Event: "appoint", Source: me, Recips: cafe, Targets: mine, SubEvt: "owner"}, "(you have accepted ownership of discussion cafe)"},
		{"appoint: I offer ownership", me, ev{Event: "appoint", Source: me, Recips: cafe, Targets: carol, SubEvt: "owner"}, "(you have offered Carol ownership of discussion cafe)"},
		{"appoint: other owner", me, ev{Event: "appoint", Source: alice, Recips: cafe, Targets: carol, SubEvt: "owner"}, "*** Alice is now the owner of discussion cafe ***"},
		{"appoint: moderated", me, ev{Event: "appoint", Source: alice, Recips: cafe, SubEvt: "speaker"}, "*** discussion cafe is now moderated ***"},
		{"appoint: me speaker", me, ev{Event: "appoint", Source: alice, Recips: cafe, Targets: mine, SubEvt: "speaker"}, "*** you have been made a speaker for discussion cafe ***"},
		{"appoint: other speaker", me, ev{Event: "appoint", Source: alice, Recips: cafe, Targets: carol, SubEvt: "speaker"}, "*** Carol is now a speaker for discussion cafe ***"},
		{"appoint: me author", me, ev{Event: "appoint", Source: alice, Recips: cafe, Targets: mine, SubEvt: "author"}, "*** you have been made an author for discussion cafe ***"},
		{"appoint: other author", me, ev{Event: "appoint", Source: alice, Recips: cafe, Targets: carol, SubEvt: "author"}, "*** Carol is now an author for discussion cafe ***"},
		{"appoint: me other role", me, ev{Event: "appoint", Source: alice, Recips: cafe, Targets: mine, SubEvt: "host"}, "*** you are now a host for cafe ***"},
		{"appoint: other role", me, ev{Event: "appoint", Source: alice, Recips: cafe, Targets: carol, SubEvt: "host"}, "*** Carol is now a host for cafe ***"},
		{"appoint: no role", me, ev{Event: "appoint", Source: alice, Recips: cafe}, "*** Alice made an appointment for discussion cafe ***"},

		// unappoint.
		{"unappoint: I rescind ownership", me, ev{Event: "unappoint", Source: me, Recips: cafe, Targets: carol, SubEvt: "owner"}, "(you have rescinded your ownership offer to Carol of discussion cafe)"},
		{"unappoint: my ownership offer rescinded", me, ev{Event: "unappoint", Source: alice, Recips: cafe, Targets: mine, SubEvt: "owner"}, "*** Alice has rescinded their offer of ownership of discussion cafe ***"},
		{"unappoint: unmoderated", me, ev{Event: "unappoint", Source: alice, Recips: cafe, SubEvt: "speaker"}, "*** discussion cafe is no longer moderated ***"},
		{"unappoint: me speaker", me, ev{Event: "unappoint", Source: alice, Recips: cafe, Targets: mine, SubEvt: "speaker"}, "*** you are no longer a speaker for discussion cafe ***"},
		{"unappoint: other speaker", me, ev{Event: "unappoint", Source: alice, Recips: cafe, Targets: carol, SubEvt: "speaker"}, "*** Carol is no longer a speaker for discussion cafe ***"},
		{"unappoint: me author", me, ev{Event: "unappoint", Source: alice, Recips: cafe, Targets: mine, SubEvt: "author"}, "*** you are no longer an author for discussion cafe ***"},
		{"unappoint: other author", me, ev{Event: "unappoint", Source: alice, Recips: cafe, Targets: carol, SubEvt: "author"}, "*** Carol is no longer an author for discussion cafe ***"},
		{"unappoint: me other role", me, ev{Event: "unappoint", Source: alice, Recips: cafe, Targets: mine, SubEvt: "host"}, "*** you are no longer a host for cafe ***"},
		{"unappoint: other role", me, ev{Event: "unappoint", Source: alice, Recips: cafe, Targets: carol, SubEvt: "host"}, "*** Carol is no longer a host for cafe ***"},
		{"unappoint: no role", me, ev{Event: "unappoint", Source: alice, Recips: cafe}, "*** Alice changed an appointment for discussion cafe ***"},

		// Ignore, review, system.
		{"ignore with nothing said means unignored", me, ev{Event: "ignore", Source: alice}, "*** Alice is no longer ignoring you ***"},
		{"ignore with a scope", me, ev{Event: "ignore", Source: alice, Value: "publicly"}, "*** Alice is now ignoring you publicly ***"},
		{"ignore without a scope", me, ev{Event: "ignore", Source: alice, SubEvt: "x"}, "*** Alice is now ignoring you ***"},
		{"unignore", me, ev{Event: "unignore", Source: alice}, "*** Alice is no longer ignoring you ***"},
		{"review of a discussion", me, ev{Event: "review", Source: alice, Recips: cafe}, "*** Alice has cleared the review for discussion cafe ***"},
		{"review", me, ev{Event: "review", Source: alice}, "*** Alice has cleared a review ***"},
		{"sysmsg", "", ev{Event: "sysmsg", Value: "Server going down"}, "*** Server going down ***"},

		// With no whoami nothing is "self", even an event with no source.
		{"no whoami is never self", "", ev{Event: "here"}, `***  is now "here" ***`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := tt.ev
			assert.Equal(t, tt.want, formatEventText(&e, entities, tt.whoami))
		})
	}
}
