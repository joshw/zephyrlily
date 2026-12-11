package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/joshw/zephyrlily/internal/lilytest"
	"github.com/stretchr/testify/require"
)

// Tests for the /expand, /fetch and /store endpoints, run against a real proxy
// session on a fake Lily server.

type httpResult struct {
	status int
	body   string
}

// call makes an HTTP request to the proxy, sending token (if any) as a bearer
// token, and returns the status and body.
func call(t *testing.T, method, rawURL, token string, body io.Reader) httpResult {
	t.Helper()
	req, err := http.NewRequest(method, rawURL, body)
	require.NoError(t, err)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return httpResult{resp.StatusCode, string(b)}
}

// callAsync is call in a goroutine, for requests that wait on the Lily server.
func callAsync(t *testing.T, method, rawURL, token string, body io.Reader) <-chan httpResult {
	ch := make(chan httpResult, 1)
	go func() {
		req, err := http.NewRequest(method, rawURL, body)
		if err != nil {
			ch <- httpResult{-1, err.Error()}
			return
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			ch <- httpResult{-1, err.Error()}
			return
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		ch <- httpResult{resp.StatusCode, string(b)}
	}()
	return ch
}

func await(t *testing.T, ch <-chan httpResult) httpResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("request did not finish")
		return httpResult{}
	}
}

// startContentTest starts a fake Lily and a proxy, logs in, and waits until
// the proxy's own login-time fetch of the zlilyStartup memo has finished, so a
// test's first fetch or store neither reaches the fake before its sync is done
// nor collides with that fetch. It returns the fake, the proxy address and the
// session token.
func startContentTest(t *testing.T, world lilytest.Options) (*lilytest.Server, string, string) {
	t.Helper()
	fake := lilytest.Start(t, world)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := New(Config{LilyAddr: fake.Addr()})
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
	addr := l.Addr().String()
	token := authTestSession(t, addr)

	fake.WaitCommand(t, "/memo me "+startupMemoName)
	v, ok := srv.sessions.Load(token)
	require.True(t, ok)
	sess := v.(*Session)
	require.Eventually(t, func() bool {
		sess.fetchMu.Lock()
		defer sess.fetchMu.Unlock()
		return sess.fetchResultCh == nil
	}, 5*time.Second, 5*time.Millisecond, "the startup memo fetch never finished")
	return fake, addr, token
}

func shortReplyTimeout(t *testing.T) {
	contentReplyTimeoutOverride.Store(int64(300 * time.Millisecond))
	t.Cleanup(func() { contentReplyTimeoutOverride.Store(0) })
}

func TestContentEndpointsRequireASession(t *testing.T) {
	_, addr, _ := startContentTest(t, lilytest.DefaultWorld())

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/expand?q=alice"},
		{http.MethodGet, "/fetch?type=info"},
		{http.MethodPost, "/store"},
	} {
		for _, token := range []string{"", "not-a-session"} {
			r := call(t, tc.method, "http://"+addr+tc.path, token, strings.NewReader(`{"type":"info"}`))
			require.Equal(t, http.StatusUnauthorized, r.status, "%s %s token %q", tc.method, tc.path, token)
		}
	}
}

func TestExpand(t *testing.T) {
	world := lilytest.DefaultWorld()
	// A user whose name is a prefix of a discussion's ("sandbox"), and that
	// discussion is one "me" is not a member of.
	world.Setup = append(world.Setup, "%USER HANDLE=#8 NAME=sand STATE=here",
		"%GROUP NAME=friends MEMBERS=#1,#2")
	_, addr, token := startContentTest(t, world)

	expand := func(q string, validDestOnly bool) []EntityJSON {
		t.Helper()
		u := "http://" + addr + "/expand?q=" + url.QueryEscape(q)
		if validDestOnly {
			u += "&valid_dest_only=1"
		}
		r := call(t, http.MethodGet, u, token, nil)
		require.Equal(t, http.StatusOK, r.status, r.body)
		var er ExpandResponse
		require.NoError(t, json.Unmarshal([]byte(r.body), &er))
		require.NotNil(t, er.Matches, "matches must be a JSON array, never null: %s", r.body)
		return er.Matches
	}
	names := func(es []EntityJSON) []string {
		out := make([]string, len(es))
		for i, e := range es {
			out[i] = e.Name
		}
		return out
	}

	cases := []struct {
		name          string
		q             string
		validDestOnly bool
		want          []string
	}{
		{"empty query", "", false, []string{}},
		{"no match", "zed", false, []string{}},
		{"exact match, case-insensitive", "ALICE", false, []string{"alice"}},
		{"an exact match hides prefix matches", "sand", false, []string{"sand"}},
		{"prefix matches, case-insensitive", "SA", false, []string{"sand", "sandbox"}},
		{"prefix matches users and discussions", "ca", false, []string{"carol", "cafe"}},
		{"valid_dest_only drops discussions I'm not in", "sa", true, []string{"sand"}},
		{"valid_dest_only keeps discussions I'm in", "ca", true, []string{"carol", "cafe"}},
		{"valid_dest_only applies to exact matches", "sandbox", true, []string{}},
		{"exact match on a discussion I'm not in", "sandbox", false, []string{"sandbox"}},
		{"groups match too", "FRI", true, []string{"friends"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.ElementsMatch(t, tc.want, names(expand(tc.q, tc.validDestOnly)))
		})
	}

	t.Run("matches carry the entity's details", func(t *testing.T) {
		got := expand("cafe", false)
		require.Len(t, got, 1)
		require.Equal(t, lilytest.HandleCafe, got[0].Handle)
		require.Equal(t, "disc", got[0].Kind)
		require.Equal(t, "The Cafe", got[0].Title)
		require.EqualValues(t, 1700000000, got[0].Creation)

		got = expand("friends", false)
		require.Len(t, got, 1)
		require.Equal(t, "group", got[0].Kind)
		require.Equal(t, []string{"#1", "#2"}, got[0].Members)

		got = expand("bob", false)
		require.Len(t, got, 1)
		require.Equal(t, "user", got[0].Kind)
		require.Equal(t, "busy", got[0].Blurb)
		require.Equal(t, "away", got[0].State)
	})
}

func TestFetch(t *testing.T) {
	world := lilytest.DefaultWorld()
	world.CommandReplies["/info me"] = []string{"* first line", "* ", "not content", "*no space"}
	world.CommandReplies["/info bob"] = []string{}
	world.CommandReplies["/memo bob notes"] = []string{"* the memo"}
	world.CommandReplies["/memo me todo"] = []string{"* mine"}
	_, addr, token := startContentTest(t, world)

	fetch := func(query string) httpResult {
		t.Helper()
		return call(t, http.MethodGet, "http://"+addr+"/fetch?"+query, token, nil)
	}
	lines := func(r httpResult) []string {
		t.Helper()
		require.Equal(t, http.StatusOK, r.status, r.body)
		var fr FetchResponse
		require.NoError(t, json.Unmarshal([]byte(r.body), &fr))
		require.NotNil(t, fr.Lines, "lines must be a JSON array, never null: %s", r.body)
		return fr.Lines
	}

	// Only "* "-prefixed lines are content, with the prefix stripped.
	require.Equal(t, []string{"first line", ""}, lines(fetch("type=info&target=me")))
	// type defaults to info and target to me.
	require.Equal(t, []string{"first line", ""}, lines(fetch("")))
	require.Equal(t, []string{}, lines(fetch("type=info&target=bob")))
	require.Equal(t, []string{"the memo"}, lines(fetch("type=memo&target=bob&name=notes")))
	require.Equal(t, []string{"mine"}, lines(fetch("type=memo&name=todo")))

	r := fetch("type=blurb")
	require.Equal(t, http.StatusBadRequest, r.status)
	require.Contains(t, r.body, "unknown type")
}

// A fetch the server never answers times out; a second fetch while one is in
// flight is refused; and the session can fetch again once the first gives up.
func TestFetchTimeoutAndConflict(t *testing.T) {
	shortReplyTimeout(t)
	world := lilytest.DefaultWorld()
	world.CommandReplies["/info me"] = []string{"* back again"}
	fake, addr, token := startContentTest(t, world)
	base := "http://" + addr + "/fetch?type=info&target="

	first := callAsync(t, http.MethodGet, base+"nobody", token, nil)
	fake.WaitCommand(t, "/info nobody")

	r := call(t, http.MethodGet, base+"me", token, nil)
	require.Equal(t, http.StatusConflict, r.status, r.body)
	require.Contains(t, r.body, "fetch already in progress")

	r = await(t, first)
	require.Equal(t, http.StatusGatewayTimeout, r.status, r.body)
	require.Contains(t, r.body, "fetch timeout")

	r = call(t, http.MethodGet, base+"me", token, nil)
	require.Equal(t, http.StatusOK, r.status, r.body)
	require.Contains(t, r.body, "back again")
}

func TestStore(t *testing.T) {
	fake, addr, token := startContentTest(t, lilytest.DefaultWorld())

	cases := []struct {
		name       string
		req        StoreRequest
		wantExport string
	}{
		{"my info", StoreRequest{Type: "info", Target: "me", Lines: []string{"one", "two"}},
			"#$# export_file info 2"},
		{"an empty target is me", StoreRequest{Type: "info", Lines: []string{"one"}},
			"#$# export_file info 1"},
		{"someone else's info", StoreRequest{Type: "info", Target: "cafe", Lines: []string{"x"}},
			"#$# export_file info 1 cafe"},
		// A memo gives its size in bytes (newlines not counted) as well as lines.
		{"my memo", StoreRequest{Type: "memo", Target: "me", Name: "todo", Lines: []string{"ab", "cde"}},
			"#$# export_file memo 5 2 todo"},
		{"someone else's memo", StoreRequest{Type: "memo", Target: "cafe", Name: "rules", Lines: []string{"be nice"}},
			"#$# export_file memo 7 1 rules cafe"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, _ := json.Marshal(tc.req)
			done := callAsync(t, http.MethodPost, "http://"+addr+"/store", token, bytes.NewReader(body))
			fake.WaitCommand(t, tc.wantExport)
			// The lines are sent only once the server has accepted the export.
			select {
			case got := <-fake.Commands:
				t.Fatalf("sent %q before the server accepted the export", got)
			case <-time.After(50 * time.Millisecond):
			}
			fake.Push("%export_file OKAY")
			for _, l := range tc.req.Lines {
				fake.WaitCommand(t, l)
			}
			r := await(t, done)
			require.Equal(t, http.StatusNoContent, r.status, r.body)
		})
	}
}

func TestStoreRejected(t *testing.T) {
	fake, addr, token := startContentTest(t, lilytest.DefaultWorld())

	body := `{"type":"info","target":"me","lines":["secret"]}`
	done := callAsync(t, http.MethodPost, "http://"+addr+"/store", token, strings.NewReader(body))
	fake.WaitCommand(t, "#$# export_file info 1")
	fake.Push("%export_file ERROR")
	r := await(t, done)
	require.Equal(t, http.StatusBadGateway, r.status)
	require.Contains(t, r.body, "server rejected store: ERROR")

	// The content of a rejected store is never sent.
	select {
	case got := <-fake.Commands:
		t.Fatalf("sent %q after the server rejected the export", got)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestStoreBadRequests(t *testing.T) {
	_, addr, token := startContentTest(t, lilytest.DefaultWorld())
	u := "http://" + addr + "/store"

	r := call(t, http.MethodGet, u, token, nil)
	require.Equal(t, http.StatusMethodNotAllowed, r.status)

	r = call(t, http.MethodPost, u, token, strings.NewReader("{not json"))
	require.Equal(t, http.StatusBadRequest, r.status)
	require.Contains(t, r.body, "bad request")

	r = call(t, http.MethodPost, u, token, strings.NewReader(`{"type":"blurb","lines":["x"]}`))
	require.Equal(t, http.StatusBadRequest, r.status)
	require.Contains(t, r.body, "unknown type")
}

func TestStoreTimeoutAndConflict(t *testing.T) {
	shortReplyTimeout(t)
	fake, addr, token := startContentTest(t, lilytest.DefaultWorld())
	u := "http://" + addr + "/store"
	body := `{"type":"info","lines":["x"]}`

	first := callAsync(t, http.MethodPost, u, token, strings.NewReader(body))
	fake.WaitCommand(t, "#$# export_file info 1")

	r := call(t, http.MethodPost, u, token, strings.NewReader(body))
	require.Equal(t, http.StatusConflict, r.status, r.body)
	require.Contains(t, r.body, "store already in progress")

	r = await(t, first)
	require.Equal(t, http.StatusGatewayTimeout, r.status, r.body)
	require.Contains(t, r.body, "store timeout")

	// The session can store again once the first has given up.
	again := callAsync(t, http.MethodPost, u, token, strings.NewReader(body))
	fake.WaitCommand(t, "#$# export_file info 1")
	fake.Push("%export_file OKAY")
	fake.WaitCommand(t, "x")
	require.Equal(t, http.StatusNoContent, await(t, again).status)
}

// /state keeps groups out: clients key its entity list by handle, and a group
// has none.
func TestStateLeavesOutGroups(t *testing.T) {
	world := lilytest.DefaultWorld()
	world.Setup = append(world.Setup, "%GROUP NAME=friends MEMBERS=#1,#2")
	_, addr, token := startContentTest(t, world)

	r := call(t, http.MethodGet, "http://"+addr+"/state", token, nil)
	require.Equal(t, http.StatusOK, r.status, r.body)
	var st StateResponse
	require.NoError(t, json.Unmarshal([]byte(r.body), &st))
	require.NotEmpty(t, st.Entities)
	for _, e := range st.Entities {
		require.NotEqual(t, "group", e.Kind, "%+v", e)
		require.NotEmpty(t, e.Handle, "%+v", e)
	}
}
