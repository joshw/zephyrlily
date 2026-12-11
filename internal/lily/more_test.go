package lily

import (
	"strings"
	"testing"
	"time"

	"github.com/joshw/zephyrlily/internal/lilytest"
	"github.com/joshw/zephyrlily/internal/slcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A destroy event names the destroyed discussions in Recips; anything else
// listed there is left alone.
func TestApplyNotify_DestroyOnlyRemovesDiscussions(t *testing.T) {
	s := NewState()
	s.ApplyUser(&slcp.UserRecord{Handle: "#1", Name: "alice"})
	s.ApplyDisc(&slcp.DiscRecord{Handle: "#5", Name: "cafe"})
	s.JoinDisc("#5")

	s.ApplyNotify(&slcp.NotifyEvent{Event: "destroy", Source: "#1", Recips: []string{"#1", "#404", "#5"}})

	assert.Nil(t, s.LookupHandle("#5"))
	assert.Nil(t, s.LookupName("cafe"))
	assert.False(t, s.IsDiscMember("#5"))
	require.NotNil(t, s.LookupHandle("#1"), "a user in Recips is not destroyed")
	assert.Equal(t, "alice", s.LookupName("alice").Name)
}

// nextClientLine returns the next "#$# client" line the fake receives.
func nextClientLine(t *testing.T, fake *lilytest.Server) string {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case l := <-fake.Commands:
			if strings.HasPrefix(l, "#$# client ") {
				return l
			}
		case <-deadline:
			t.Fatal("no #$# client line sent")
			return ""
		}
	}
}

// The version is told to Lily once per change, never repeated.
func TestSetClientVersionSendsOnlyChanges(t *testing.T) {
	fake := lilytest.Start(t, lilytest.DefaultWorld())
	conn := NewConn(fake.Addr(), "alice", "password", false, false)
	conn.SetClientVersion("v1") // before login: held until the announcement
	require.NoError(t, conn.Connect())
	t.Cleanup(conn.Close)

	assert.Equal(t, `#$# client zlily "v1"`, nextClientLine(t, fake))
	conn.SetClientVersion("v1")
	conn.SetClientVersion("v2")
	assert.Equal(t, `#$# client zlily "v2"`, nextClientLine(t, fake),
		"setting the same version again sends nothing")
}

func TestAllEntities_IncludesGroups(t *testing.T) {
	s := NewState()
	s.ApplyUser(&slcp.UserRecord{Handle: "#1", Name: "alice"})
	s.ApplyDisc(&slcp.DiscRecord{Handle: "#5", Name: "cafe"})
	s.ApplyGroup(&slcp.GroupRecord{Name: "friends", Members: []string{"#1", "#2"}})

	var group *Entity
	names := map[string]EntityKind{}
	for _, e := range s.AllEntities() {
		names[e.Name] = e.Kind
		if e.Kind == KindGroup {
			group = e
		}
	}
	assert.Equal(t, map[string]EntityKind{"alice": KindUser, "cafe": KindDisc, "friends": KindGroup}, names,
		"each entity once, groups included")
	require.NotNil(t, group)
	assert.Equal(t, []string{"#1", "#2"}, group.Members)

	// The snapshot is a copy, member list included.
	group.Members[0] = "#tampered"
	assert.Equal(t, []string{"#1", "#2"}, s.LookupName("friends").Members)
}
