// Package hub fans one stream of messages out to many browser websockets.
package hub

import (
	"context"
	"math/rand/v2"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	queueLen     = 64
	writeTimeout = 5 * time.Second
	// New viewers get the last minute of batches so the map is not empty until
	// the next Logpush burst (~30s apart). Bounded for memory (~35 KB each).
	replayWindow = time.Minute
	maxReplay    = 128
)

// StatusTooManyTabs closes a socket refused by the per-person cap (4000-4999 is for applications).
const StatusTooManyTabs websocket.StatusCode = 4429

// heartbeat is a text frame the page can see (pings are invisible to JS), so its
// watchdog does not reconnect while Logpush is quiet.
var heartbeat = []byte(`{"hb":1}`)

type client struct {
	send chan []byte
	who  string
}

type recentMsg struct {
	at  time.Time
	msg []byte
}

// Hub is the set of connected viewers. It serves GET /ws.
type Hub struct {
	mu         sync.Mutex
	recent     []recentMsg
	clients    map[*client]struct{}
	perWho     map[string]int
	maxViewers int
	perViewer  int
	lifetime   time.Duration
	pingEvery  time.Duration // pings and heartbeats
	closing    bool
	identify   func(*http.Request) string
	serving    sync.WaitGroup // admitted viewers whose ServeHTTP has not returned
}

// New makes a hub admitting maxViewers in total and perViewer per person, each for about lifetime.
// identify keys the per-person cap (see Identity).
func New(maxViewers, perViewer int, lifetime time.Duration, identify func(*http.Request) string) *Hub {
	return &Hub{
		clients: map[*client]struct{}{}, perWho: map[string]int{},
		maxViewers: maxViewers, perViewer: perViewer, lifetime: lifetime, pingEvery: 30 * time.Second, identify: identify,
	}
}

// Identity names a viewer by header (e.g. one an auth proxy sets) or, when the header is
// unset or absent, by client IP: the last X-Forwarded-For hop if trusted (the one the
// nearest proxy appended, on the last line if it added one; earlier hops are
// client-controlled), else RemoteAddr.
func Identity(header string, trustForwardedFor bool) func(*http.Request) string {
	return func(r *http.Request) string {
		if header != "" {
			if v := r.Header.Get(header); v != "" {
				return v
			}
		}
		if xff := r.Header.Values("X-Forwarded-For"); trustForwardedFor && len(xff) > 0 {
			line := xff[len(xff)-1]
			last := strings.TrimSpace(line[strings.LastIndexByte(line, ',')+1:])
			if net.ParseIP(last) != nil {
				return last
			}
		}
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			return host
		}
		return r.RemoteAddr
	}
}

// Count is the number of connected viewers.
func (h *Hub) Count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// add registers a viewer, or returns nil and the HTTP status explaining why not.
func (h *Hub) add(who string) (*client, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closing || len(h.clients) >= h.maxViewers {
		return nil, http.StatusServiceUnavailable
	}
	if h.perWho[who] >= h.perViewer {
		return nil, http.StatusTooManyRequests
	}
	// Replay under the same lock as Publish so nothing is missed or reordered.
	cutoff := time.Now().Add(-replayWindow)
	replay := h.recent[:0:0]
	for _, m := range h.recent {
		if m.at.After(cutoff) {
			replay = append(replay, m)
		}
	}
	c := &client{send: make(chan []byte, queueLen+len(replay)), who: who}
	for _, m := range replay {
		c.send <- m.msg
	}
	h.clients[c] = struct{}{}
	h.perWho[c.who]++
	h.serving.Add(1) // under h.mu with the closing check, so none starts after CloseAll
	return c, 0
}

// drop must be called with h.mu held.
func (h *Hub) drop(c *client) {
	if _, ok := h.clients[c]; !ok {
		return
	}
	delete(h.clients, c)
	h.perWho[c.who]--
	if h.perWho[c.who] <= 0 {
		delete(h.perWho, c.who)
	}
	close(c.send)
}

// remove ends a viewer that add admitted.
func (h *Hub) remove(c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.drop(c)
	h.serving.Done()
}

func (h *Hub) isClosing() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closing
}

// Publish sends msg to every viewer and keeps it for replay. It never blocks: a viewer whose
// queue is full is disconnected, and dropped says how many were.
func (h *Hub) Publish(msg []byte) (dropped int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	h.recent = append(h.recent, recentMsg{at: now, msg: msg})
	drop := 0
	for drop < len(h.recent) && (len(h.recent)-drop > maxReplay || now.Sub(h.recent[drop].at) > replayWindow) {
		drop++
	}
	h.recent = append(h.recent[:0], h.recent[drop:]...)
	for c := range h.clients {
		select {
		case c.send <- msg:
		default:
			h.drop(c)
			dropped++
		}
	}
	return dropped
}

// CloseAll disconnects every viewer and refuses new ones (shutdown).
func (h *Hub) CloseAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closing = true
	for c := range h.clients {
		h.drop(c)
	}
}

// Wait blocks until every viewer has left, or ctx ends. After CloseAll that means each was sent its
// close frame; http.Server.Shutdown does not wait for websockets, which are hijacked connections.
func (h *Hub) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		h.serving.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ServeHTTP upgrades a viewer to a websocket and streams to it until it leaves, falls behind,
// reaches its lifetime or the hub closes.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	who := h.identify(r)
	c, status := h.add(who)
	// Browsers cannot read a failed handshake's status, so a websocket over the per-person cap
	// is accepted and closed with a code the page can show; anything else gets the plain status.
	if c == nil && status == http.StatusTooManyRequests && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		if conn, err := websocket.Accept(w, r, nil); err == nil {
			conn.Close(StatusTooManyTabs, "too many open tabs")
		}
		return
	}
	if c == nil {
		http.Error(w, http.StatusText(status), status)
		return
	}
	defer h.remove(c)
	// Batches are ~54 KB of repetitive JSON that deflate ~15x; no context takeover keeps per-viewer
	// memory flat. Origin must still match Host (the default). Clients without deflate get plain frames.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionNoContextTakeover})
	if err != nil {
		return // Accept already wrote the response
	}
	defer conn.CloseNow()
	ctx := conn.CloseRead(r.Context())
	ping := time.NewTicker(h.pingEvery)
	defer ping.Stop()
	expire := time.NewTimer(jittered(h.lifetime))
	defer expire.Stop()
	for {
		select {
		case msg, open := <-c.send:
			if !open {
				if h.isClosing() {
					conn.Close(websocket.StatusGoingAway, "shutting down")
				} else {
					conn.Close(websocket.StatusPolicyViolation, "too slow")
				}
				return
			}
			wctx, cancel := context.WithTimeout(ctx, writeTimeout)
			err := conn.Write(wctx, websocket.MessageText, msg)
			cancel()
			if err != nil {
				return
			}
		case <-ping.C:
			pctx, cancel := context.WithTimeout(ctx, writeTimeout)
			err := conn.Write(pctx, websocket.MessageText, heartbeat)
			if err == nil {
				err = conn.Ping(pctx)
			}
			cancel()
			if err != nil {
				return
			}
		case <-expire.C:
			conn.Close(websocket.StatusNormalClosure, "session lifetime reached")
			return
		case <-ctx.Done():
			conn.Close(websocket.StatusNormalClosure, "")
			return
		}
	}
}

// jittered spreads d by +/-10% so viewers that reconnected together do not all expire together.
func jittered(d time.Duration) time.Duration {
	return d - d/10 + rand.N(d/5+1)
}
