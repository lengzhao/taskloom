package workspace

import (
	"context"
	"net/http"
	"time"

	"github.com/gorilla/websocket"
	"github.com/lengzhao/taskloom/runtime/httpx"
)

func (m *Module) streamChanges(w http.ResponseWriter, r *http.Request, token string) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	cursor := r.URL.Query().Get("cursor")
	feed := m.d.Changes
	signal := feed.EventSignal()
	page, err := feed.Changes(ctx, token, cursor)
	if err != nil {
		httpx.Fail(w, err)
		return
	}
	upgrade := websocket.Upgrader{HandshakeTimeout: 5 * time.Second}
	conn, err := upgrade.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	// Only control frames are accepted. A peer close interrupts an idle wait.
	conn.SetReadLimit(1024)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		conn.SetReadDeadline(time.Now().Add(65 * time.Second))
		conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(65 * time.Second)) })
		_, _, _ = conn.NextReader()
	}()
	defer func() { conn.Close(); <-done }()
	tick := time.NewTicker(25 * time.Second)
	defer tick.Stop()
	ready := make(chan struct{})
	close(ready)
	first := true
	for ctx.Err() == nil {
		advanced := page.Cursor != cursor
		if first || advanced {
			conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if conn.WriteJSON(page) != nil {
				return
			}
			first = false
			cursor = page.Cursor
		}
		// Drain all pages, including pages filtered entirely by authorization.
		var drain <-chan struct{}
		if advanced {
			// A continuously busy feed must still service heartbeat ticks.
			drain = ready
		}
		select {
		case <-drain:
		case <-ctx.Done():
			return
		case <-signal:
		case <-tick.C:
			if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
				return
			}
		}
		// Register before the snapshot so a racing commit cannot be missed.
		signal = feed.EventSignal()
		page, err = feed.Changes(ctx, token, cursor)
		if err != nil {
			// Reconnecting gets the regular HTTP error (including resync_required).
			_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseGoingAway, "reconnect"), time.Now().Add(time.Second))
			return
		}
	}
}
