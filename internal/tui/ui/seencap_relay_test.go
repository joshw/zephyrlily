package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/joshw/zephyrlily/internal/proxy/api"
)

// startSeenCapRelay sits between a client and the proxy at upstream, passing
// everything through except seen reports above maxSeen, which it swallows on
// both paths (the WebSocket "seen" frame and the POST to /seen). It returns the
// address to point the client at.
//
// It exists for tests whose premise is a last-seen mark that lags behind what
// the TUI has displayed — a user parked at -- MORE --, say. The TUI reports
// seen from its update loop as events land, and on a slow or loaded machine
// those reports win the race against whatever the test is waiting on, raising
// the proxy's mark past the point the test needs it below. Capping the mark
// here makes that premise hold however the scheduling falls.
func startSeenCapRelay(t *testing.T, upstream string, maxSeen int64) string {
	t.Helper()
	target := &url.URL{Scheme: "http", Host: upstream}
	rp := httputil.NewSingleHostReverseProxy(target)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ws":
			relaySeenCappedWS(w, r, upstream, maxSeen)
		case "/seen":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			var req api.SeenRequest
			if json.Unmarshal(body, &req) == nil && req.LastSeenID > maxSeen {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
			rp.ServeHTTP(w, r)
		default:
			rp.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func relaySeenCappedWS(w http.ResponseWriter, r *http.Request, upstream string, maxSeen int64) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	up, _, err := websocket.Dial(ctx, "ws://"+upstream+"/ws?"+r.URL.RawQuery, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer func() { _ = up.CloseNow() }()
	up.SetReadLimit(-1)

	down, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = down.CloseNow() }()
	down.SetReadLimit(-1)

	// Proxy → client: everything, untouched.
	go func() {
		defer cancel()
		for {
			typ, data, err := up.Read(ctx)
			if err != nil {
				return
			}
			if err := down.Write(ctx, typ, data); err != nil {
				return
			}
		}
	}()

	// Client → proxy: everything but seen reports above the cap.
	for {
		typ, data, err := down.Read(ctx)
		if err != nil {
			return
		}
		var cm api.WSClientMsg
		if json.Unmarshal(data, &cm) == nil && cm.Type == "seen" && cm.LastSeenID > maxSeen {
			continue
		}
		if err := up.Write(ctx, typ, data); err != nil {
			return
		}
	}
}
