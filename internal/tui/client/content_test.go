package client

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/joshw/zephyrlily/internal/lilytest"
	"github.com/joshw/zephyrlily/internal/proxy/api"
	"github.com/stretchr/testify/require"
)

// Tests for Expand, FetchContent and StoreContent against a real proxy on a
// fake Lily server: they check that each call reaches the right endpoint with
// its arguments intact, and turns the proxy's answer or error into its result.

// startProxy runs a proxy against fake and returns its address.
func startProxy(t *testing.T, fake *lilytest.Server) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := api.New(api.Config{LilyAddr: fake.Addr()})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.RunWithListener(ctx, l); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("proxy did not shut down in time")
		}
	})
	return l.Addr().String()
}

// loggedIn returns a client with a proxy session on fake, once the proxy has
// sent its login-time fetch of the zlilyStartup memo (so the fake's sync is
// done and later commands get answered).
func loggedIn(t *testing.T, fake *lilytest.Server) *Client {
	t.Helper()
	c := New(startProxy(t, fake))
	t.Cleanup(c.Close)
	require.NoError(t, c.Auth("alice", "password"))
	fake.WaitCommand(t, "/memo me zlilyStartup")
	return c
}

// fetchContent is FetchContent, retried while the proxy's own startup fetch
// still holds the session's single fetch slot (HTTP 409).
func fetchContent(t *testing.T, c *Client, contentType, target, name string) ([]string, error) {
	t.Helper()
	var lines []string
	var err error
	require.Eventually(t, func() bool {
		lines, err = c.FetchContent(contentType, target, name)
		return err == nil || !strings.Contains(err.Error(), "409")
	}, 5*time.Second, 10*time.Millisecond)
	return lines, err
}

func TestExpandThroughProxy(t *testing.T) {
	c := loggedIn(t, lilytest.Start(t, lilytest.DefaultWorld()))

	names := func(partial string, validDestOnly bool) []string {
		t.Helper()
		es, err := c.Expand(partial, validDestOnly)
		require.NoError(t, err)
		out := []string{}
		for _, e := range es {
			out = append(out, e.Name)
		}
		return out
	}

	require.ElementsMatch(t, []string{"carol", "cafe"}, names("ca", false))
	require.Equal(t, []string{"sandbox"}, names("sandbox", false))
	// validDestOnly reaches the proxy: I'm not a member of sandbox.
	require.Empty(t, names("sandbox", true))
	// The partial is escaped, not spliced into the query.
	require.Empty(t, names("sandbox&valid_dest_only=0", true))
	require.Empty(t, names("x&q=alice", false))

	es, err := c.Expand("bob", false)
	require.NoError(t, err)
	require.Len(t, es, 1)
	require.Equal(t, lilytest.HandleBob, es[0].Handle)
	require.Equal(t, "busy", es[0].Blurb)
}

func TestFetchContentThroughProxy(t *testing.T) {
	world := lilytest.DefaultWorld()
	world.CommandReplies["/info me"] = []string{"* line one", "* line two"}
	world.CommandReplies["/memo bob my notes"] = []string{"* a note"}
	c := loggedIn(t, lilytest.Start(t, world))

	lines, err := fetchContent(t, c, "info", "me", "")
	require.NoError(t, err)
	require.Equal(t, []string{"line one", "line two"}, lines)

	// A memo name with a space arrives whole.
	lines, err = fetchContent(t, c, "memo", "bob", "my notes")
	require.NoError(t, err)
	require.Equal(t, []string{"a note"}, lines)

	_, err = fetchContent(t, c, "blurb", "me", "")
	require.ErrorContains(t, err, "fetch: HTTP 400")
}

func TestStoreContentThroughProxy(t *testing.T) {
	fake := lilytest.Start(t, lilytest.DefaultWorld())
	c := loggedIn(t, fake)

	store := func(contentType, target, name string, lines []string) <-chan error {
		ch := make(chan error, 1)
		go func() { ch <- c.StoreContent(contentType, target, name, lines) }()
		return ch
	}
	await := func(ch <-chan error) error {
		t.Helper()
		select {
		case err := <-ch:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("StoreContent did not return")
			return nil
		}
	}

	done := store("memo", "me", "my todo", []string{"ab", "cde"})
	fake.WaitCommand(t, "#$# export_file memo 5 2 my todo")
	fake.Push("%export_file OKAY")
	fake.WaitCommand(t, "ab")
	fake.WaitCommand(t, "cde")
	require.NoError(t, await(done))

	// nil lines are sent as an empty list, not rejected.
	done = store("info", "me", "", nil)
	fake.WaitCommand(t, "#$# export_file info 0")
	fake.Push("%export_file OKAY")
	require.NoError(t, await(done))

	done = store("info", "cafe", "", []string{"x"})
	fake.WaitCommand(t, "#$# export_file info 1 cafe")
	fake.Push("%export_file ERROR")
	require.ErrorContains(t, await(done), "store: HTTP 502")

	require.ErrorContains(t, c.StoreContent("blurb", "me", "", []string{"x"}), "store: HTTP 400")
}

func TestContentCallsWithoutASession(t *testing.T) {
	c := New(startProxy(t, lilytest.Start(t, lilytest.DefaultWorld())))
	t.Cleanup(c.Close)

	_, err := c.Expand("alice", false)
	require.ErrorContains(t, err, "expand: HTTP 401")
	_, err = c.FetchContent("info", "me", "")
	require.ErrorContains(t, err, "fetch: HTTP 401")
	require.ErrorContains(t, c.StoreContent("info", "me", "", []string{"x"}), "store: HTTP 401")
}

func TestContentCallsWithNoProxy(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())

	c := New(addr)
	t.Cleanup(c.Close)
	_, err = c.Expand("alice", false)
	require.ErrorContains(t, err, "expand request")
	_, err = c.FetchContent("info", "me", "")
	require.ErrorContains(t, err, "fetch request")
	require.ErrorContains(t, c.StoreContent("info", "me", "", nil), "store request")
}
