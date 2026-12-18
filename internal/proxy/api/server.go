package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/joshw/zephyrlily/internal/cmdarg"
	"github.com/joshw/zephyrlily/internal/lily"
	"github.com/joshw/zephyrlily/internal/proxy/commands"
	"github.com/joshw/zephyrlily/internal/slcp"
	"github.com/joshw/zephyrlily/internal/version"
)

const (
	keepalivePingInterval = 150 * time.Second
	keepalivePongTimeout  = 5 * time.Second
)

// WebSocket keepalive for the client leg (browser or native TUI <-> proxy).
//
// Nothing else keeps that socket busy: it carries Lily traffic and nothing
// more, and the Lily-side keepalive above is answered with a pong that fanOut
// consumes rather than forwarding. A quiet channel therefore means a TCP
// connection with no bytes on it for as long as the quiet lasts, which
// Traefik, NAT tables and mobile carriers all eventually reap -- leaving a
// client that looks connected until the next thing it tries to send.
//
// A ping every wsPingInterval keeps the connection warm and, when it has died
// anyway, makes that fact arrive as a read error the client can act on instead
// of as silence.
const (
	defaultWSPingInterval = 30 * time.Second
	wsPingTimeout         = 10 * time.Second
)

// maxClientMessage bounds one inbound message from a client. The library
// default is 32KiB, which a long paste can exceed — and exceeding it does not
// reject the message, it closes the connection, which is another way for the
// socket to die for reasons the user never sees. (The client leg in the other
// direction is already unlimited: see SetReadLimit in internal/tui/client,
// where command results can legitimately be enormous.)
//
// A megabyte is far past any command a person types or pastes, while still
// bounding what an unfriendly client can make the proxy allocate — which
// matters now that serving a browser build means being reachable off-host.
const maxClientMessage = 1 << 20

// Config holds proxy server configuration.
type Config struct {
	ListenAddr      string // e.g. ":7888"
	LilyAddr        string // e.g. "rpi.lily.org:7777"
	LilyTLS         bool   // connect to Lily over TLS
	LilyTLSInsecure bool   // skip TLS certificate verification

	// Exposure controls. Defaults apply when these are zero; see ratelimit.go.
	TrustProxyHeaders bool // believe X-Forwarded-For (only behind a trusted reverse proxy)
	MaxSessions       int  // cap on concurrent sessions, and so on Lily connections
	AuthMaxFailures   int  // failed /auth attempts per client before a lockout

	// WSPingInterval is how often to ping a connected client; see the note on
	// defaultWSPingInterval, which applies when this is zero. Shorten it in
	// front of something that reaps idle connections faster than that.
	WSPingInterval time.Duration

	// Web UI
	ServeWeb    bool   // serve the embedded browser client
	WebTLS      bool   // serve the web interface over HTTPS
	WebCertFile string // path to TLS cert PEM (empty = self-signed)
	WebKeyFile  string // path to TLS key PEM (empty = self-signed)
}

const maxEventBuf = 5000

// Server is the proxy HTTP/WebSocket server.
type Server struct {
	cfg        Config
	sessions   sync.Map // token -> *Session
	userTokens sync.Map // username -> token (for finding an existing session by username)

	// sessionCount tracks len(sessions), which sync.Map will not report.
	sessionCount atomic.Int64

	// authLimit throttles failed logins; see ratelimit.go.
	authLimit *authLimiter
}

// Session represents an authenticated proxy session for one Lily user.
type Session struct {
	token    string
	username string
	conn     *lily.Conn

	// Verifier for the password that opened this session, so a later /auth for
	// the same username can be checked before its token is handed back.
	auth *authVerifier

	subsMu      sync.Mutex
	subscribers map[*wsClient]struct{}

	// verMu serializes version reports to Lily; see reportClientVersion.
	verMu sync.Mutex

	// Per-session command aliases (see %alias / commands.AliasTable).
	aliases *commands.AliasTable

	// Per-session scheduled tasks (%after / %every / %cron).
	cron *commands.CronTable

	// Per-session event triggers (%on).
	on *commands.OnTable

	// Command output buffering
	cmdMu     sync.Mutex
	cmdBuffer map[int]*cmdCapture // cmdID -> output collected between %begin and %end

	// Message ID counter
	nextMsgID atomic.Int64

	// Event history buffer
	eventBufMu sync.RWMutex
	eventBuf   []*WSServerMsg // capped circular buffer of recent events
	lastSeenID atomic.Int64   // last seen ID reported by a TUI client

	// Keepalive: unix nanoseconds of the most recent %pong received from Lily.
	// Written by fanOut, read by runKeepalive. Zero until the first pong arrives.
	lastPongReceivedAt atomic.Int64

	// The %prompt Lily is currently waiting on, and the ID of the message that
	// carried it; empty once answered. This is live interactive state, not
	// history, so /state reports it separately: a client that attaches after
	// the prompt was published would otherwise never learn about it, because
	// clients deliberately ignore prompts arriving in the /events replay (a
	// replayed prompt has normally been answered already).
	promptMu      sync.Mutex
	currentPrompt string
	promptID      int64

	// Fetch coordination: an HTTP handler sets fetchResultCh before sending
	// the fetch command to Lily; fanOut routes the first command result that
	// arrives while the channel is set back through it instead of broadcasting.
	fetchMu       sync.Mutex
	fetchResultCh chan []string
	fetchCmdID    int
	fetchCmd      string // command sent for the pending fetch; pins only a matching %begin

	// Store coordination: set before sending #$# export_file; fanOut routes
	// the %export_file OKAY/ERROR message back through the channel.
	storeMu       sync.Mutex
	storeResultCh chan string
}

// setPrompt records the prompt Lily is now waiting on, along with the ID of the
// message that carried it so clients can tell it apart from one they already saw.
func (sess *Session) setPrompt(text string, id int64) {
	sess.promptMu.Lock()
	sess.currentPrompt, sess.promptID = text, id
	sess.promptMu.Unlock()
}

// clearPrompt retires the pending prompt. Called when a line is forwarded to
// Lily: at the protocol level that line is what answers the prompt.
func (sess *Session) clearPrompt() {
	sess.promptMu.Lock()
	sess.currentPrompt, sess.promptID = "", 0
	sess.promptMu.Unlock()
}

// pendingPrompt returns the unanswered prompt and the ID of the message that
// delivered it, or ("", 0) if Lily is not waiting on one.
func (sess *Session) pendingPrompt() (string, int64) {
	sess.promptMu.Lock()
	defer sess.promptMu.Unlock()
	return sess.currentPrompt, sess.promptID
}

// cmdCapture accumulates the output lines of one leafed command (between
// %begin and %end). started allows abandoned captures — a %begin whose %end
// never arrives — to be detected and flushed.
type cmdCapture struct {
	lines   []string
	started time.Time
}

// cmdCaptureMaxAge is how long a command capture may stay open before it is
// flushed as a command result. Lily answers commands promptly (the fetch path
// gives up after 10s), so a capture this old means its %end was lost; without
// the flush it would swallow and accumulate every subsequent raw line for the
// rest of the session.
const cmdCaptureMaxAge = 60 * time.Second

// maxClientBacklog is the most outbound messages a client may have queued
// before it is forcibly disconnected. It matches maxEventBuf: a client this
// far behind can recover everything the ring still holds by reconnecting and
// fetching /events, so disconnecting loses nothing that was recoverable.
const maxClientBacklog = maxEventBuf

// wsClient is a single WebSocket connection to the proxy.
type wsClient struct {
	ws  *websocket.Conn
	ctx context.Context

	// ident is how this client named itself, as reported to Lily in the
	// session's version string; see clientIdent.
	ident string

	// Outbound queue. Unbounded (up to maxClientBacklog) so a slow reader
	// never causes silent message loss — the queue holds the same pointers as
	// the session event ring, so a deep backlog costs pointers, not payload
	// copies. A client that exceeds maxClientBacklog is disconnected with a
	// logged warning rather than being fed a stream with invisible gaps; its
	// reconnect recovers the backlog from the ring via GET /events.
	mu     sync.Mutex
	queue  []*WSServerMsg
	closed bool
	wake   chan struct{} // 1-buffered nudge: queue went non-empty

	pingInterval time.Duration // keepalive period; see defaultWSPingInterval
}

// enqueue appends msg to the client's outbound queue and nudges writeLoop.
// It never blocks and never silently drops: if the client has fallen
// maxClientBacklog behind it is disconnected instead, which surfaces in the
// proxy log and to the client as a connection loss it recovers from.
func (c *wsClient) enqueue(msg *WSServerMsg) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.queue = append(c.queue, msg)
	overflow := len(c.queue) > maxClientBacklog
	if overflow {
		c.closed = true
		c.queue = nil
	}
	c.mu.Unlock()
	if overflow {
		slog.Warn("ws client too slow, disconnecting so it refetches instead of losing messages",
			"backlog", maxClientBacklog)
		_ = c.ws.CloseNow()
		return
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// shutdown stops writeLoop and makes any further enqueue a no-op. Safe to
// call concurrently with broadcasters that still hold a reference.
func (c *wsClient) shutdown() {
	c.mu.Lock()
	c.closed = true
	c.queue = nil
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// assignID assigns the next message ID to a WSServerMsg.
func (s *Session) assignID(msg *WSServerMsg) {
	msg.ID = s.nextMsgID.Add(1)
}

// bufferableType reports whether a message type is retained in the event history
// buffer for catch-up by clients that connect after it was sent.
func bufferableType(t string) bool {
	switch t {
	case "event", "text", "input", "commandresult", "clientcommand", "prompt":
		return true
	}
	return false
}

// publish assigns msg an ID, retains it in the event buffer when appropriate, and
// broadcasts it to every current subscriber.
func (s *Session) publish(msg *WSServerMsg) {
	s.assignID(msg)
	if bufferableType(msg.Type) {
		s.eventBufMu.Lock()
		s.eventBuf = append(s.eventBuf, msg)
		if len(s.eventBuf) > maxEventBuf {
			s.eventBuf = s.eventBuf[len(s.eventBuf)-maxEventBuf:]
		}
		s.eventBufMu.Unlock()
	}
	s.broadcast(msg)
}

// broadcast sends msg to every current subscriber. Delivery is queued per
// client and never silently dropped; a client too slow to keep up is
// disconnected by enqueue so it can recover via refetch.
func (s *Session) broadcast(msg *WSServerMsg) {
	s.subsMu.Lock()
	for client := range s.subscribers {
		client.enqueue(msg)
	}
	s.subsMu.Unlock()
}

// New creates a Server.
func New(cfg Config) *Server {
	return &Server{
		cfg:       cfg,
		authLimit: newAuthLimiter(cfg.AuthMaxFailures, defaultAuthWindow, defaultAuthLockout),
	}
}

// wsPingInterval is the configured client keepalive period, or the default
// when unset.
func (s *Server) wsPingInterval() time.Duration {
	if s.cfg.WSPingInterval > 0 {
		return s.cfg.WSPingInterval
	}
	return defaultWSPingInterval
}

// maxSessions is the configured session cap, or the default when unset.
func (s *Server) maxSessions() int {
	if s.cfg.MaxSessions > 0 {
		return s.cfg.MaxSessions
	}
	return defaultMaxSessions
}

// Run starts the HTTP server bound to ListenAddr and blocks until ctx is cancelled.
func (s *Server) Run(ctx context.Context) error {
	l, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", s.cfg.ListenAddr, err)
	}
	return s.RunWithListener(ctx, l)
}

// registerAPIRoutes mounts all proxy API endpoints on mux.
func (s *Server) registerAPIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/info", s.handleInfo)
	mux.HandleFunc("/auth", s.handleAuth)
	mux.HandleFunc("/state", s.handleState)
	mux.HandleFunc("/session", s.handleSession)
	mux.HandleFunc("/ws", s.handleWS)
	mux.HandleFunc("/events", s.handleEvents)
	mux.HandleFunc("/seen", s.handleSeen)
	mux.HandleFunc("/expand", s.handleExpand)
	mux.HandleFunc("/fetch", s.handleFetch)
	mux.HandleFunc("/store", s.handleStore)
	// Outbound web fetches made on a client's behalf; see weburl.go.
	mux.HandleFunc("/urlpreview", s.handleURLPreview)
	mux.HandleFunc("/urlexpand", s.handleURLExpand)
	mux.HandleFunc("/shorten", s.handleShorten)
}

// RunWithListener starts the HTTP server using the provided listener and blocks
// until ctx is cancelled.  Use this to start on an OS-assigned ephemeral port
// by passing a listener created with net.Listen("tcp", "127.0.0.1:0").
func (s *Server) RunWithListener(ctx context.Context, l net.Listener) error {
	mux := http.NewServeMux()
	s.registerAPIRoutes(mux)

	// Mount the web UI catch-all last so API routes take priority.
	if s.cfg.ServeWeb {
		if err := addWebHandler(mux); err != nil {
			return fmt.Errorf("web handler: %w", err)
		}
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slog.Debug("request", "method", r.Method, "path", r.URL.Path, "remote", r.RemoteAddr)
		mux.ServeHTTP(w, r)
	})

	if s.cfg.WebTLS {
		tlsCfg, err := s.buildTLSConfig()
		if err != nil {
			return fmt.Errorf("TLS config: %w", err)
		}
		l = tls.NewListener(l, tlsCfg)
		slog.Debug("zlily-proxy listening (TLS)", "addr", l.Addr())
	} else {
		slog.Debug("zlily-proxy listening", "addr", l.Addr())
	}

	srv := &http.Server{Handler: handler}
	go func() {
		<-ctx.Done()
		_ = srv.Shutdown(context.Background())
	}()

	if err := srv.Serve(l); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

// handleInfo reports the facts a client needs before it can authenticate.
// Unauthenticated by necessity — the caller has no token yet — and safe to be:
// the Lily address is public knowledge, and is exactly what a client needs to
// find the right saved password for the server it is about to log in to.
func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, InfoResponse{LilyAddr: s.cfg.LilyAddr, Version: version.String()})
}

// handleAuth authenticates a user against the Lily server and returns a token.
func (s *Server) handleAuth(w http.ResponseWriter, r *http.Request) {
	slog.Debug("handleAuth", "method", r.Method, "path", r.URL.Path)
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Throttle before reading the body, so a locked-out client cannot keep
	// this proxy busy talking to Lily on its behalf.
	who := clientIP(r, s.cfg.TrustProxyHeaders)
	if ok, retryAfter := s.authLimit.allow(who, time.Now()); !ok {
		slog.Warn("handleAuth: rate limited", "client", who, "retry_after", retryAfter)
		w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())+1))
		http.Error(w, "too many failed login attempts; try again later", http.StatusTooManyRequests)
		return
	}

	var req AuthRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.Username == "" || req.Password == "" {
		http.Error(w, "username and password required", http.StatusBadRequest)
		return
	}

	// Return the existing session token if this user is already connected — but
	// only to a caller who proves they know the password that opened it. The
	// check runs here rather than against Lily because a second login for the
	// same handle does not fail: the server redirects the session to the new
	// connection ("*** Redirecting old connection to this port ***"), so
	// verifying that way would detach the very session being verified.
	if existing, ok := s.userTokens.Load(req.Username); ok {
		if v, ok := s.sessions.Load(existing.(string)); ok {
			// A mismatch leaves the live session untouched: tearing it down here
			// would turn a wrong password into a way to knock the user offline.
			if !v.(*Session).auth.matches(req.Password) {
				slog.Warn("handleAuth: rejected wrong password for live session", "user", req.Username)
				s.authLimit.recordFailure(who, time.Now())
				http.Error(w, lily.ErrAuthFailed.Error(), http.StatusUnauthorized)
				return
			}
			// Rejoining an existing session opens no new Lily connection, so it
			// is not subject to the session cap.
			s.authLimit.recordSuccess(who)
			writeJSON(w, AuthResponse{Token: existing.(string)})
			return
		}
	}

	// Refuse before dialing: past the cap, a new login would open a Lily
	// connection this proxy has already decided it will not carry.
	if int(s.sessionCount.Load()) >= s.maxSessions() {
		slog.Warn("handleAuth: session cap reached", "max", s.maxSessions(), "user", req.Username)
		http.Error(w, "server at capacity; try again later", http.StatusServiceUnavailable)
		return
	}

	conn := lily.NewConn(s.cfg.LilyAddr, req.Username, req.Password, s.cfg.LilyTLS, s.cfg.LilyTLSInsecure)
	if err := conn.Connect(); err != nil {
		if errors.Is(err, lily.ErrAuthFailed) {
			s.authLimit.recordFailure(who, time.Now())
			http.Error(w, lily.ErrAuthFailed.Error(), http.StatusUnauthorized)
			return
		}
		http.Error(w, "lily connect failed: "+err.Error(), http.StatusUnauthorized)
		return
	}

	token, err := generateToken()
	if err != nil {
		http.Error(w, "token generation failed", http.StatusInternalServerError)
		return
	}

	verifier, err := newAuthVerifier(req.Password)
	if err != nil {
		http.Error(w, "token generation failed", http.StatusInternalServerError)
		return
	}

	sess := &Session{
		token:       token,
		username:    req.Username,
		conn:        conn,
		auth:        verifier,
		subscribers: make(map[*wsClient]struct{}),
		cmdBuffer:   make(map[int]*cmdCapture),
		aliases:     commands.NewAliasTable(),
	}

	// Timer- and event-driven commands re-inject their actions through
	// dispatchInput and publish their output to every client (they fire outside
	// any single client's request), mirroring how %startup replays the memo.
	sessFire := func(line string) { _ = sess.dispatchInput(line, sess.publish) }
	sessAnnounce := func(lines []string) {
		for _, line := range lines {
			sess.publish(&WSServerMsg{Type: "text", Data: TextData{Text: line}})
		}
	}
	sess.cron = commands.NewCronTable(sessFire, sessAnnounce)
	sess.on = commands.NewOnTable(sessFire, sessAnnounce)

	// A (re)connect always starts a fresh session: a new Lily login replays the
	// full login sequence (banner, blurb/review prompts, entity sync), and the
	// TUI's existing scrollback is preserved client-side. Carrying over the prior
	// event buffer / last-seen ID here would mismatch the new session's restarted
	// message-ID counter and suppress the very prompts (e.g. "enter a blurb") the
	// user must answer to finish logging in — so reconnect is just login again.

	s.sessions.Store(token, sess)
	s.userTokens.Store(req.Username, token)
	s.sessionCount.Add(1)
	s.authLimit.recordSuccess(who)

	go s.fanOut(sess)
	go s.runStartup(sess)

	writeJSON(w, AuthResponse{Token: token})
}

// handleSession reports whether the caller's token still names a live session.
// It is deliberately cheap: no Lily traffic, no state snapshot, just a yes or
// no and the identity behind the token.
func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFromRequest(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	writeJSON(w, SessionResponse{Username: sess.username, LilyAddr: s.cfg.LilyAddr})
}

// handleState returns the current Lily state snapshot for the authenticated session.
func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFromRequest(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// Block until the initial SLCP sync completes so the caller receives fully-
	// populated entity data. Login can include interactive prompts (e.g. "enter a
	// blurb", "review now?") that gate the sync until the user answers, so the
	// timeout is generous; it only fires if the server or user never proceeds.
	select {
	case <-sess.conn.SyncComplete():
	case <-time.After(60 * time.Second):
		slog.Debug("handleState: sync timeout", "user", sess.username)
	}

	st := sess.conn.State()
	entities := st.AllEntities()
	sess.eventBufMu.RLock()
	eventBufSize := len(sess.eventBuf)
	sess.eventBufMu.RUnlock()

	prompt, promptID := sess.pendingPrompt()
	resp := StateResponse{
		Whoami:       st.Whoami,
		Version:      st.Version,
		Server:       st.Name,
		Entities:     make([]EntityJSON, 0, len(entities)),
		LastSeenID:   sess.lastSeenID.Load(),
		EventBufSize: eventBufSize,
		Prompt:       prompt,
		PromptID:     promptID,
	}
	for _, e := range entities {
		// Clients key this list by handle, which groups don't have.
		if e.Kind == lily.KindGroup {
			continue
		}
		j := entityToJSON(e)
		if e.Kind == lily.KindDisc {
			j.Member = st.IsDiscMember(e.Handle)
		}
		resp.Entities = append(resp.Entities, j)
	}
	writeJSON(w, resp)
}

// handleWS upgrades the connection to WebSocket and wires up the session.
func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFromRequest(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// Origin is left at the library default, which accepts a request whose
	// Origin host matches the Host header, and one carrying no Origin at all.
	// That covers both real clients: the browser build is served by this same
	// listener, and the native TUI is not a browser so it sends no Origin.
	//
	// It used to pass InsecureSkipVerify, which disables the check entirely.
	// That was defensible while the proxy only ever listened on loopback, but
	// serving a browser client means being reachable off-host, and then any
	// page the user visits could open an authenticated socket to this proxy.
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		slog.Debug("ws accept error", "err", err)
		return
	}
	defer func() { _ = ws.CloseNow() }()
	ws.SetReadLimit(maxClientMessage)

	ctx := r.Context()
	client := &wsClient{
		ws:           ws,
		ctx:          ctx,
		ident:        clientIdent(r.URL.Query()),
		wake:         make(chan struct{}, 1),
		pingInterval: s.wsPingInterval(),
	}

	sess.subsMu.Lock()
	sess.subscribers[client] = struct{}{}
	sess.subsMu.Unlock()
	sess.reportClientVersion()

	// For fresh sessions (no prior history), replay the buffered event ring
	// immediately so the subscriber receives messages — including interactive
	// prompts and raw server text — that arrived before it connected.
	// Reconnecting sessions retrieve missed history via GET /events instead.
	if sess.lastSeenID.Load() == 0 {
		sess.eventBufMu.RLock()
		snapshot := make([]*WSServerMsg, len(sess.eventBuf))
		copy(snapshot, sess.eventBuf)
		sess.eventBufMu.RUnlock()
		for _, msg := range snapshot {
			client.enqueue(msg)
		}
	}

	go client.writeLoop()
	client.readLoop(sess) // blocks until client disconnects

	// Unsubscribe, then stop writeLoop. Broadcasters that raced the unsubscribe
	// and still hold a reference hit the closed flag inside enqueue, which is
	// always safe.
	sess.subsMu.Lock()
	delete(sess.subscribers, client)
	sess.subsMu.Unlock()
	client.shutdown()
	time.AfterFunc(clientGoneGrace, sess.reportClientVersion)

	_ = ws.Close(websocket.StatusNormalClosure, "")
}

// fanOut reads from sess.conn.Events and broadcasts to all WebSocket subscribers.
// It also handles command output buffering, collecting all output between
// %begin and %end into a single message.
func (s *Server) fanOut(sess *Session) {
	doneCh := make(chan struct{})
	defer close(doneCh)

	go s.runKeepalive(sess, doneCh)

	for msg := range sess.conn.Events {
		// Flush any capture whose %end never arrived; left in place it would
		// swallow (and accumulate) every raw line for the rest of the session.
		sess.flushStaleCaptures()

		// Pong responses update keepalive state and are not forwarded to clients.
		if msg.Type == slcp.MsgPong {
			sess.lastPongReceivedAt.Store(time.Now().UnixNano())
			continue
		}

		// %export_file OKAY/ERROR — route to a waiting store handler.
		if msg.Type == slcp.MsgExportFile {
			sess.storeMu.Lock()
			if sess.storeResultCh != nil {
				select {
				case sess.storeResultCh <- msg.Text:
				default:
				}
				sess.storeResultCh = nil
			}
			sess.storeMu.Unlock()
			continue
		}

		// Handle command leafing: buffer output between %begin and %end
		sess.cmdMu.Lock()
		switch msg.Type {
		case slcp.MsgCmdBegin:
			// Start buffering for this command
			id := msg.CmdID
			sess.cmdBuffer[id] = &cmdCapture{started: time.Now()}
			sess.cmdMu.Unlock()
			// If a fetch is pending and we haven't pinned a command ID yet,
			// claim this one — but only when the %begin label plausibly echoes
			// the command we sent, so a concurrent unrelated command (e.g. a
			// /review replayed from zlilyStartup while the fetch is in flight)
			// isn't claimed as the fetch result.
			sess.fetchMu.Lock()
			if sess.fetchResultCh != nil && sess.fetchCmdID == 0 && fetchLabelMatches(sess.fetchCmd, msg.Text) {
				slog.Debug("fetch pinning", "cmdID", id, "beginText", msg.Text)
				sess.fetchCmdID = id
			}
			sess.fetchMu.Unlock()
			continue // don't send individual begin messages

		case slcp.MsgCmdEnd:
			// Send the complete buffered output
			id := msg.CmdID
			if buf, ok := sess.cmdBuffer[id]; ok {
				lines := buf.lines
				delete(sess.cmdBuffer, id)
				sess.cmdMu.Unlock()

				// Route to a waiting fetch handler instead of broadcasting.
				sess.fetchMu.Lock()
				if sess.fetchResultCh != nil && id == sess.fetchCmdID {
					select {
					case sess.fetchResultCh <- lines:
					default:
					}
					sess.fetchResultCh = nil
					sess.fetchCmdID = 0
					sess.fetchMu.Unlock()
					continue
				}
				sess.fetchMu.Unlock()

				sess.publish(&WSServerMsg{
					Type: "commandresult",
					Data: CommandResultData{
						CmdID: id,
						Lines: lines,
					},
				})
				continue
			}
			sess.cmdMu.Unlock()
			continue

		case slcp.MsgRaw:
			// +leaf-cmd tags each output line of a leafed command with its own
			// "%command [id] " prefix; route by that id. Several commands can be
			// in flight at once (e.g. /review commands replayed from zlilyStartup
			// while the attach-time review is still streaming), so appending to
			// every open capture would duplicate each line into every command's
			// result — with foreign ids' prefixes left visible.
			if id, text, ok := slcp.SplitCommandPrefix(msg.Text); ok {
				if buf, open := sess.cmdBuffer[id]; open {
					buf.lines = append(buf.lines, text)
					sess.cmdMu.Unlock()
					continue
				}
				// Capture already flushed (or its %begin was lost): fall through
				// and publish as ordinary text, without the wire prefix.
				msg.Text = text
			} else if len(sess.cmdBuffer) == 1 {
				// Untagged line with exactly one command open belongs to it: the
				// server may leave lines inside a lone %begin/%end bracket
				// untagged. With several commands open an untagged line is not
				// attributable, so it falls through as ordinary output.
				for _, buf := range sess.cmdBuffer {
					buf.lines = append(buf.lines, msg.Text)
				}
				sess.cmdMu.Unlock()
				continue
			}
		}
		sess.cmdMu.Unlock()

		// Not part of command output - convert and send normally
		wsMsg := msgToWS(msg, sess)
		if wsMsg == nil {
			continue
		}
		sess.publish(wsMsg)

		// Recorded after publish, which is what assigns the message its ID.
		if wsMsg.Type == "prompt" {
			if text, ok := wsMsg.Data.(string); ok {
				sess.setPrompt(text, wsMsg.ID)
			}
		}

		// Evaluate %on triggers against notification events.
		if msg.Type == slcp.MsgNotify {
			if ev, err := slcp.ParseNotify(msg); err == nil {
				sess.on.Dispatch(ev, sess.conn.State())
			}
		}
	}

	// Stop any scheduled tasks; their session is gone.
	sess.cron.StopAll()

	// Lily connection closed — notify subscribers.
	sess.publish(&WSServerMsg{Type: "error", Data: "lily connection closed"})
	if _, loaded := s.sessions.LoadAndDelete(sess.token); loaded {
		s.sessionCount.Add(-1)
	}
	s.userTokens.Delete(sess.username)

	// Fully close our side of the Lily socket. On a natural drop we have only
	// read EOF (leaving the socket in CLOSE_WAIT); sending our FIN tells the Lily
	// server the session is gone so it reaps it promptly, which lets a follow-up
	// reconnect log in without waiting for the old session to time out.
	sess.conn.Close()
}

// flushStaleCaptures publishes and removes any command capture older than
// cmdCaptureMaxAge — its %end was lost, so nothing else will ever close it.
// Delivering the collected lines as a normal command result both frees the
// memory and un-swallows the raw output that had been diverted into it.
func (sess *Session) flushStaleCaptures() {
	var flushed []*WSServerMsg
	sess.cmdMu.Lock()
	for id, buf := range sess.cmdBuffer {
		if time.Since(buf.started) > cmdCaptureMaxAge {
			delete(sess.cmdBuffer, id)
			flushed = append(flushed, &WSServerMsg{
				Type: "commandresult",
				Data: CommandResultData{CmdID: id, Lines: buf.lines},
			})
		}
	}
	sess.cmdMu.Unlock()
	for _, msg := range flushed {
		sess.publish(msg)
	}
}

// startupMemoName is the memo fetched from the user after login whose lines are
// replayed as commands. Persisting an alias (or any startup command) is done by
// adding the line to this memo.
const startupMemoName = "zlilyStartup"

// runStartup waits for the initial Lily sync, then fetches the user's
// zlilyStartup memo and replays each non-comment, non-blank line as a command.
// Output is published (buffered + broadcast) so a client that connects after
// login still receives it through the /events catch-up path.
func (s *Server) runStartup(sess *Session) {
	select {
	case <-sess.conn.SyncComplete():
	case <-time.After(60 * time.Second):
		slog.Debug("runStartup: sync timeout", "user", sess.username)
		return
	}

	if err := sess.replayStartup(sess.publish, false); err != nil {
		slog.Debug("runStartup: " + err.Error())
	}
}

// replayStartup fetches the user's zlilyStartup memo and replays each
// non-comment, non-blank line as a command, emitting output through emit. It is
// invoked both after the initial login sync and on demand via the %startup
// command. When announce is true (the %startup path) a fetch failure or empty
// memo is reported to the user; on login it is silent. Only a genuine Lily send
// error is returned, so a missing memo never tears down the session.
func (sess *Session) replayStartup(emit func(*WSServerMsg), announce bool) error {
	lines, err := sess.fetchLines("/memo me " + startupMemoName)
	if err != nil {
		// No memo (or fetch failed) — nothing to replay. Not a Lily send error,
		// so don't propagate it (which would tear down the session).
		if announce {
			emit(&WSServerMsg{Type: "text",
				Data: TextData{Text: "(no " + startupMemoName + " memo to run)"}})
		}
		slog.Debug("replayStartup fetch: " + err.Error())
		return nil
	}

	var toRun []string
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		toRun = append(toRun, line)
	}
	if len(toRun) == 0 {
		if announce {
			emit(&WSServerMsg{Type: "text",
				Data: TextData{Text: "(" + startupMemoName + " memo has no commands to run)"}})
		}
		return nil
	}

	emit(&WSServerMsg{Type: "text",
		Data: TextData{Text: "(found " + startupMemoName + " memo, running its commands)"}})

	for _, line := range toRun {
		if err := sess.dispatchInput(line, emit); err != nil {
			return err
		}
	}
	return nil
}

// handleEvents returns buffered event and text messages after a given ID.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFromRequest(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	afterID := int64(0)
	if v := r.URL.Query().Get("after"); v != "" {
		if parsed, err := strconv.ParseInt(v, 10, 64); err == nil {
			afterID = parsed
		}
	}

	limit := 200
	if v := r.URL.Query().Get("limit"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil {
			limit = parsed
		}
	}
	if limit > 1000 {
		limit = 1000
	}

	sess.eventBufMu.RLock()
	collected := make([]WSServerMsg, 0)
	for _, msg := range sess.eventBuf {
		if msg.ID > afterID {
			collected = append(collected, *msg)
		}
	}
	sess.eventBufMu.RUnlock()

	more := false
	if len(collected) > limit {
		more = true
		collected = collected[:limit]
	}

	writeJSON(w, EventsResponse{Events: collected, More: more})
}

// handleSeen records the last seen message ID for the session.
func (s *Server) handleSeen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	sess, ok := s.sessionFromRequest(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	var req SeenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	defer func() { _ = r.Body.Close() }()

	sess.advanceLastSeen(req.LastSeenID)

	w.WriteHeader(http.StatusNoContent)
}

// advanceLastSeen raises the session's last-seen mark to id, and ignores a
// report that is not ahead of what the session already holds.
//
// Only moving forward is what makes the mark safe to report from anywhere: a
// client reconnecting has to be told the stored mark (it restores the scroll
// position from it), and a client that echoed a stale copy of it back would
// otherwise pin the mark where it was and make every later reconnect replay
// the same stretch of history.
func (sess *Session) advanceLastSeen(id int64) {
	for {
		old := sess.lastSeenID.Load()
		if id <= old {
			return
		}
		if sess.lastSeenID.CompareAndSwap(old, id) {
			return
		}
	}
}

// readLoop receives commands from the WebSocket client and forwards them to
// Lily. Cleanup (unsubscribe + shutdown) is done by handleWS after this
// returns.
func (c *wsClient) readLoop(sess *Session) {
	for {
		var cm WSClientMsg
		if err := wsjson.Read(c.ctx, c.ws, &cm); err != nil {
			return
		}
		if cm.Type == "seen" {
			sess.advanceLastSeen(cm.LastSeenID)
			continue
		}
		if cm.Type != "command" {
			continue
		}
		// Command output goes only to the client that issued it (assigned an ID
		// but not buffered/broadcast, matching the prior behaviour).
		emit := func(msg *WSServerMsg) {
			sess.assignID(msg)
			c.enqueue(msg)
		}
		if err := sess.dispatchInput(cm.Text, emit); err != nil {
			slog.Debug("lily send error", "err", err)
			return
		}
	}
}

// dispatchInput expands any alias in text and dispatches each resulting command
// line. emit publishes proxy-command output and forwarded client commands. A
// send error to the Lily server is returned so the caller can tear down.
func (sess *Session) dispatchInput(text string, emit func(*WSServerMsg)) error {
	lines := []string{text}
	if expanded, ok := sess.aliases.Expand(text); ok {
		lines = expanded
	}
	for _, line := range lines {
		if err := sess.dispatchLine(line, emit); err != nil {
			return err
		}
	}
	return nil
}

// dispatchLine handles one concrete command line: %alias and registered proxy
// commands are handled here; any other %-command is forwarded to the client to
// run locally; everything else is sent upstream to Lily.
func (sess *Session) dispatchLine(line string, emit func(*WSServerMsg)) error {
	if strings.HasPrefix(line, "%") {
		fields := strings.Fields(line)
		// cmd keeps the user's spelling (it is trimmed off the raw line below);
		// name is folded so command names match case-insensitively.
		var cmd, name string
		if len(fields) > 0 {
			cmd = fields[0]
			name = cmdarg.Fold(cmd)
		}
		respond := func(lines []string) {
			emit(&WSServerMsg{Type: "commandresult", Data: CommandResultData{CmdID: 0, Lines: lines}})
		}
		switch {
		case name == "%startup":
			return sess.replayStartup(emit, true)
		case name == "%alias":
			sess.aliases.HandleCommand(fields[1:], respond)
		case name == "%after" || name == "%every" || name == "%cron":
			sess.cron.HandleCommand(strings.TrimPrefix(name, "%"), fields[1:], respond)
		case name == "%on":
			// %on needs quote-aware parsing, so pass the raw remainder. Trim the
			// command as the user spelled it, not the folded name.
			sess.on.HandleCommand(strings.TrimSpace(strings.TrimPrefix(line, cmd)), sess.conn.State(), respond)
		case name == "%echo":
			// %echo prints its argument verbatim, so it too takes the raw
			// remainder: a Registry handler only sees Fields-split args, which
			// would squeeze out any spacing the user wrote.
			commands.Echo(strings.TrimSpace(strings.TrimPrefix(line, cmd)), respond)
		case name == "%sync":
			// Request a fresh entity sync: the server re-sends the full
			// %SLCP-SYNC START…END block, which the proxy re-applies to rebuild
			// its entity database without reconnecting.
			if err := sess.conn.Send("#$# slcp-sync"); err != nil {
				return err
			}
			respond([]string{"Requested a fresh SLCP sync."})
		case commands.IsRegistered(name):
			commands.Execute(sess.conn.State(), line, respond)
		default:
			// A client-only command (e.g. %style) — forward for local execution.
			emit(&WSServerMsg{Type: "clientcommand", Data: ClientCommandData{Text: line}})
		}
		return nil
	}
	// Echo the line to every client on this session before it goes upstream.
	//
	// A session can have several clients attached, and Lily's acknowledgement
	// ("(message sent to ...)") reaches all of them. Echoing the line itself
	// only where it was typed left the others showing an acknowledgement for a
	// message they never saw. The echo is published rather than rendered
	// locally so that every client — including the one that sent it — shows the
	// same item, with the same ID, in the same place in the scrollback.
	sess.publish(&WSServerMsg{Type: "input", Data: TextData{Text: line}})

	// Plain text — forward to Lily. This line answers any prompt Lily was
	// waiting on; a %-command handled above does not reach Lily, so it leaves
	// the prompt standing.
	sess.clearPrompt()
	return sess.conn.Send(line)
}

// writeLoop drains the outbound queue and writes messages to the WebSocket.
// It exits on a write error, on shutdown, or when the connection context ends.
func (c *wsClient) writeLoop() {
	ping := time.NewTicker(c.pingInterval)
	defer ping.Stop()

	for {
		c.mu.Lock()
		batch := c.queue
		c.queue = nil
		closed := c.closed
		c.mu.Unlock()

		for _, msg := range batch {
			if err := wsjson.Write(c.ctx, c.ws, msg); err != nil {
				return
			}
		}
		if len(batch) > 0 {
			continue // re-check the queue before sleeping
		}
		if closed {
			return
		}
		select {
		case <-c.wake:
		case <-ping.C:
			// Ping from here rather than a goroutine of its own: writeLoop is
			// the connection's only writer, and coder/websocket permits just
			// one. The pong is read by readLoop, which is always parked in a
			// read and so handles control frames as they arrive.
			if err := c.pingPeer(); err != nil {
				slog.Debug("ws keepalive failed, dropping client", "err", err)
				// readLoop is blocked on a socket that is not coming back;
				// closing it is what unblocks it and retires this client.
				_ = c.ws.CloseNow()
				return
			}
		case <-c.ctx.Done():
			return
		}
	}
}

// pingPeer sends one WebSocket ping and waits up to wsPingTimeout for the pong.
func (c *wsClient) pingPeer() error {
	ctx, cancel := context.WithTimeout(c.ctx, wsPingTimeout)
	defer cancel()
	return c.ws.Ping(ctx)
}

// sessionFromRequest extracts the session token from the Authorization header
// ("Bearer <token>") or the "token" query parameter.
func (s *Server) sessionFromRequest(r *http.Request) (*Session, bool) {
	token := r.URL.Query().Get("token")
	if token == "" {
		auth := r.Header.Get("Authorization")
		if len(auth) > 7 && auth[:7] == "Bearer " {
			token = auth[7:]
		}
	}
	if token == "" {
		return nil, false
	}
	v, ok := s.sessions.Load(token)
	if !ok {
		return nil, false
	}
	return v.(*Session), true
}

// generateToken returns a cryptographically random 32-byte hex token.
func generateToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// authVerifier checks a password against the one that opened a session. Lily
// itself cannot be asked (a re-login takes the session over instead of
// failing), so the proxy keeps a salted hash for the lifetime of the session.
// A single SHA-256 is enough here: this never touches disk, and it only has to
// hold for as long as the session it guards.
type authVerifier struct {
	salt []byte
	hash []byte
}

func newAuthVerifier(password string) (*authVerifier, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return &authVerifier{salt: salt, hash: hashPassword(salt, password)}, nil
}

// matches reports whether password opened this session. A session with no
// verifier matches nothing, so a missed initialization denies rather than
// admits.
func (v *authVerifier) matches(password string) bool {
	if v == nil {
		return false
	}
	return subtle.ConstantTimeCompare(hashPassword(v.salt, password), v.hash) == 1
}

func hashPassword(salt []byte, password string) []byte {
	h := sha256.New()
	h.Write(salt)
	h.Write([]byte(password))
	return h.Sum(nil)
}

// msgToWS converts a parsed SLCP message to a WebSocket server message.
func msgToWS(msg *slcp.Message, sess *Session) *WSServerMsg {
	switch msg.Type {
	case slcp.MsgNotify:
		ev, err := slcp.ParseNotify(msg)
		if err != nil {
			return nil
		}

		// Collect all entity handles referenced in this event
		handles := make(map[string]bool)
		if ev.Source != "" {
			handles[ev.Source] = true
		}
		for _, h := range ev.Recips {
			handles[h] = true
		}
		for _, h := range ev.Targets {
			handles[h] = true
		}

		// Look up entity state for each handle
		st := sess.conn.State()
		entities := make(map[string]EntityJSON)
		for handle := range handles {
			if entity := st.Get(handle); entity != nil {
				j := entityToJSON(entity)
				if entity.Kind == lily.KindDisc {
					j.Member = st.IsDiscMember(entity.Handle)
				}
				entities[handle] = j
			}
		}

		return &WSServerMsg{
			Type: "event",
			Data: EventData{
				Event:    ev.Event,
				Source:   ev.Source,
				Time:     ev.Time,
				Value:    ev.Value,
				Recips:   ev.Recips,
				Targets:  ev.Targets,
				SubEvt:   ev.SubEvt,
				Notify:   ev.Notify,
				Stamp:    ev.Stamp,
				Entities: entities,
				Text:     formatEventText(ev, withNames(entities, msg.PriorNames), st.Whoami),
			},
		}
	case slcp.MsgRaw:
		return &WSServerMsg{Type: "text", Data: TextData{Text: msg.Text}}
	case slcp.MsgPrompt:
		return &WSServerMsg{Type: "prompt", Data: msg.Text}
	default:
		return nil
	}
}

// withNames returns a copy of entities with the given names substituted. A
// handle no longer in entities (a destroyed discussion) gets a name-only entry.
func withNames(entities map[string]EntityJSON, names map[string]string) map[string]EntityJSON {
	out := maps.Clone(entities)
	for handle, name := range names {
		e := out[handle]
		e.Handle, e.Name = handle, name
		out[handle] = e
	}
	return out
}

// entityToJSON converts a lily.Entity to its wire representation.
func entityToJSON(e *lily.Entity) EntityJSON {
	j := EntityJSON{
		Handle:  e.Handle,
		Name:    e.Name,
		Blurb:   e.Blurb,
		State:   e.State,
		Pronoun: e.Pronoun,
		Title:   e.Title,
		Attrib:  e.Attrib,
		Members: e.Members,
	}
	switch e.Kind {
	case lily.KindUser:
		j.Kind = "user"
	case lily.KindDisc:
		j.Kind = "disc"
		j.Creation = e.Creation
	case lily.KindGroup:
		j.Kind = "group"
	}
	return j
}

// handleExpand returns entities whose names match the given partial string.
// Exact matches (case-insensitive) are returned first; if none, prefix matches
// are returned instead. The TUI applies the reference "unique match wins" rule.
//
// Query parameters:
//
//	q        - the partial name to match
//	valid_dest_only=1 - exclude discussions the current user is not a member of
func (s *Server) handleExpand(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFromRequest(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	q := r.URL.Query().Get("q")
	if q == "" {
		writeJSON(w, ExpandResponse{Matches: []EntityJSON{}})
		return
	}
	validDestOnly := r.URL.Query().Get("valid_dest_only") == "1"

	state := sess.conn.State()
	entities := state.AllEntities()
	qLower := strings.ToLower(q)

	// isValid reports whether an entity is a valid send destination.
	// With validDestOnly, discussions the user is not a member of are excluded.
	isValid := func(e *lily.Entity) bool {
		if validDestOnly && e.Kind == lily.KindDisc {
			return state.IsDiscMember(e.Handle)
		}
		return true
	}

	// Exact match first.
	var exact []EntityJSON
	for _, e := range entities {
		if strings.EqualFold(e.Name, q) && isValid(e) {
			exact = append(exact, entityToJSON(e))
		}
	}
	if len(exact) > 0 {
		writeJSON(w, ExpandResponse{Matches: exact})
		return
	}

	// Prefix match.
	var prefix []EntityJSON
	for _, e := range entities {
		if strings.HasPrefix(strings.ToLower(e.Name), qLower) && isValid(e) {
			prefix = append(prefix, entityToJSON(e))
		}
	}
	if prefix == nil {
		prefix = []EntityJSON{}
	}
	writeJSON(w, ExpandResponse{Matches: prefix})
}

// handleFetch fetches the content of an info or memo from the Lily server.
// Query params: type=info|memo, target=<handle or "me">, name=<memo name>.
// The command result is intercepted by fanOut and returned here rather than
// broadcast to WebSocket clients.
func (s *Server) handleFetch(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.sessionFromRequest(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	contentType := r.URL.Query().Get("type")
	if contentType == "" {
		contentType = "info"
	}
	target := r.URL.Query().Get("target")
	if target == "" {
		target = "me"
	}
	name := r.URL.Query().Get("name")

	var cmd string
	switch contentType {
	case "info":
		cmd = "/info " + target
	case "memo":
		cmd = "/memo " + target + " " + name
	default:
		http.Error(w, "unknown type", http.StatusBadRequest)
		return
	}

	content, err := sess.fetchLines(cmd)
	if err != nil {
		switch {
		case errors.Is(err, errFetchInProgress):
			http.Error(w, "fetch already in progress", http.StatusConflict)
		case errors.Is(err, errFetchTimeout):
			http.Error(w, "fetch timeout", http.StatusGatewayTimeout)
		default:
			http.Error(w, "send failed: "+err.Error(), http.StatusInternalServerError)
		}
		return
	}
	writeJSON(w, FetchResponse{Lines: content})
}

// contentReplyTimeoutOverride, when positive, replaces the ten seconds /fetch
// and /store wait for the Lily server to answer, so tests need not wait that
// long. Atomic because sessions from earlier tests may still be reading it.
var contentReplyTimeoutOverride atomic.Int64

func contentReplyTimeout() time.Duration {
	if d := contentReplyTimeoutOverride.Load(); d > 0 {
		return time.Duration(d)
	}
	return 10 * time.Second
}

var (
	errFetchInProgress = errors.New("fetch already in progress")
	errFetchTimeout    = errors.New("fetch timeout")
)

// fetchLabelMatches reports whether a %begin label plausibly echoes the fetch
// command we sent. The server may echo a slightly different form than we sent,
// so beyond an exact match any label sharing the command word is accepted;
// requiring that much keeps a concurrent unrelated command's %begin from being
// pinned as the fetch result.
func fetchLabelMatches(sent, label string) bool {
	if sent == label {
		return true
	}
	sentVerb, _, _ := strings.Cut(sent, " ")
	labelVerb, _, _ := strings.Cut(label, " ")
	return sentVerb != "" && strings.EqualFold(sentVerb, labelVerb)
}

// fetchLines sends cmd to the Lily server and returns its command output with the
// server's "* " content prefix stripped. fanOut routes the result back here rather
// than broadcasting it. Only one fetch may be in flight per session at a time.
func (sess *Session) fetchLines(cmd string) ([]string, error) {
	resultCh := make(chan []string, 1)
	sess.fetchMu.Lock()
	if sess.fetchResultCh != nil {
		sess.fetchMu.Unlock()
		return nil, errFetchInProgress
	}
	sess.fetchResultCh = resultCh
	sess.fetchCmdID = 0
	sess.fetchCmd = cmd
	sess.fetchMu.Unlock()

	if err := sess.conn.Send(cmd); err != nil {
		sess.fetchMu.Lock()
		sess.fetchResultCh = nil
		sess.fetchMu.Unlock()
		return nil, err
	}

	select {
	case lines := <-resultCh:
		// Content lines are prefixed "* " by the server; strip those two chars.
		content := make([]string, 0, len(lines))
		for _, line := range lines {
			if strings.HasPrefix(line, "* ") {
				content = append(content, line[2:])
			}
		}
		return content, nil
	case <-time.After(contentReplyTimeout()):
		sess.fetchMu.Lock()
		sess.fetchResultCh = nil
		sess.fetchMu.Unlock()
		return nil, errFetchTimeout
	}
}

// handleStore stores new content for an info or memo via the Lily export_file protocol.
func (s *Server) handleStore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	sess, ok := s.sessionFromRequest(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	var req StoreRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	defer func() { _ = r.Body.Close() }()

	// Lily uses an empty target string to mean "me".
	target := req.Target
	if target == "me" {
		target = ""
	}

	var exportCmd string
	switch req.Type {
	case "info":
		if target == "" {
			exportCmd = fmt.Sprintf("#$# export_file info %d", len(req.Lines))
		} else {
			exportCmd = fmt.Sprintf("#$# export_file info %d %s", len(req.Lines), target)
		}
	case "memo":
		byteSize := 0
		for _, line := range req.Lines {
			byteSize += len(line)
		}
		if target == "" {
			exportCmd = fmt.Sprintf("#$# export_file memo %d %d %s", byteSize, len(req.Lines), req.Name)
		} else {
			exportCmd = fmt.Sprintf("#$# export_file memo %d %d %s %s", byteSize, len(req.Lines), req.Name, target)
		}
	default:
		http.Error(w, "unknown type", http.StatusBadRequest)
		return
	}

	resultCh := make(chan string, 1)
	sess.storeMu.Lock()
	if sess.storeResultCh != nil {
		sess.storeMu.Unlock()
		http.Error(w, "store already in progress", http.StatusConflict)
		return
	}
	sess.storeResultCh = resultCh
	sess.storeMu.Unlock()

	if err := sess.conn.Send(exportCmd); err != nil {
		sess.storeMu.Lock()
		sess.storeResultCh = nil
		sess.storeMu.Unlock()
		http.Error(w, "send failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	select {
	case response := <-resultCh:
		if response != "OKAY" {
			http.Error(w, "server rejected store: "+response, http.StatusBadGateway)
			return
		}
		for _, line := range req.Lines {
			if err := sess.conn.Send(line); err != nil {
				http.Error(w, "send line failed: "+err.Error(), http.StatusInternalServerError)
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	case <-time.After(contentReplyTimeout()):
		sess.storeMu.Lock()
		sess.storeResultCh = nil
		sess.storeMu.Unlock()
		http.Error(w, "store timeout", http.StatusGatewayTimeout)
	}
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// runKeepalive sends periodic pings to the Lily server and notifies subscribers
// if a pong response is not received within keepalivePongTimeout.
// Pong arrivals are recorded independently by fanOut via sess.lastPongReceivedAt;
// this goroutine simply checks that field after the timeout elapses.
// It exits when doneCh is closed (i.e. when fanOut returns).
func (s *Server) runKeepalive(sess *Session, done <-chan struct{}) {
	ticker := time.NewTicker(keepalivePingInterval)
	defer ticker.Stop()

	notResponding := false

	broadcast := func(text string) {
		msg := &WSServerMsg{Type: "error", Data: text}
		sess.assignID(msg)
		sess.subsMu.Lock()
		for c := range sess.subscribers {
			c.enqueue(msg)
		}
		sess.subsMu.Unlock()
	}

	for {
		select {
		case <-done:
			return
		case <-ticker.C:
		}

		sentAt := time.Now()
		if err := sess.conn.Send("#$# ping"); err != nil {
			return
		}

		// Wait the pong timeout, then check whether a pong arrived since the ping.
		select {
		case <-done:
			return
		case <-time.After(keepalivePongTimeout):
		}

		pongAt := time.Unix(0, sess.lastPongReceivedAt.Load())
		if pongAt.After(sentAt) {
			if notResponding {
				notResponding = false
				broadcast("keepalive: server is responding again")
			}
		} else {
			if !notResponding {
				notResponding = true
				broadcast("keepalive: server not responding")
			}
		}
	}
}
