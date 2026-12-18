package integration

import (
	"testing"
	"time"

	"github.com/joshw/zephyrlily/internal/lilytest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The entity state is updated before an event is worded, so an event that
// overwrites or removes a name must still be announced with the name as it was.
func TestE2E_EventTextUsesNamesFromBeforeTheEvent(t *testing.T) {
	c, fake := startStack(t)

	// Pushed together, so later events can already be applied to the state by
	// the time the earlier ones are worded.
	fake.Push(
		lilytest.NotifyLine("rename", lilytest.HandleAlice, nil, "Grugg"),
		lilytest.NotifyLine("rename", lilytest.HandleAlice, nil, "alice"),
		lilytest.NotifyLine("drename", lilytest.HandleAlice, []string{lilytest.HandleCafe}, "bistro"),
		lilytest.NotifyLine("destroy", lilytest.HandleAlice, []string{lilytest.HandleCafe}, ""),
	)
	want := []string{
		"*** alice is now named Grugg ***",
		"*** Grugg is now named alice ***",
		"*** Discussion -cafe is now named -bistro ***",
		"*** alice has destroyed discussion bistro ***",
	}

	var got []string
	deadline := time.After(5 * time.Second)
	for len(got) < len(want) {
		select {
		case msg, ok := <-c.Events:
			require.True(t, ok, "events channel closed early")
			if msg.Type != "event" {
				continue
			}
			d, _ := msg.Data.(map[string]interface{})
			text, _ := d["text"].(string)
			got = append(got, text)
		case <-deadline:
			t.Fatalf("timed out; got %q", got)
		}
	}
	assert.Equal(t, want, got)
}
