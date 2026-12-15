package ui

import (
	"testing"
	"testing/synctest"
	"time"
)

// An idle session gets no messages, and without a message nothing is redrawn,
// so the status bar clock depends on each tick landing on the minute and
// arming the next one.
func TestClockTickRearmsOnTheMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(20 * time.Second) // start partway through a minute

		cmd := clockTickCmd()
		for i := range 3 {
			want := time.Now().Truncate(time.Minute).Add(time.Minute)
			msg := cmd()
			if _, ok := msg.(clockTickMsg); !ok {
				t.Fatalf("tick %d: got %T, want clockTickMsg", i, msg)
			}
			if now := time.Now(); !now.Equal(want) {
				t.Fatalf("tick %d arrived at %v, want %v", i, now, want)
			}
			_, cmd = Model{}.update(msg)
			if cmd == nil {
				t.Fatalf("tick %d did not arm the next one", i)
			}
		}
	})
}
