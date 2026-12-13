package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"hash/maphash"
	"log"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/mhashemm/watchparty/mpv"
	"github.com/mhashemm/watchparty/relay/wire"
	"golang.org/x/time/rate"
)

const (
	sendBuffer   = 64
	pingInterval = 30 * time.Second
	writeTimeout = 10 * time.Second
	// leaveGrace is how long a member whose connection dropped has to come back before the
	// room is told it left: a leave stops the party, and most drops are back in a second
	leaveGrace = 10 * time.Second
	readLimit  = 4096
	// a member's bytes a second, and how many at once: a held arrow key seeks about 40
	// times a second, ~12KB/s, and anything far above it is using the relay as a pipe
	memberRate    = 32 << 10
	memberBurst   = 64 << 10
	limiterWindow = time.Hour

	rows = 4
	cols = 1 << 20
)

// count-min sketch, a fixed 8MB however many addresses it sees
type limiter struct {
	mu     sync.Mutex
	seeds  [rows]maphash.Seed
	counts [rows][cols]uint16
	window time.Time
}

func newLimiter() *limiter {
	l := &limiter{window: time.Now()}
	for i := range l.seeds {
		l.seeds[i] = maphash.MakeSeed()
	}
	return l
}

func (l *limiter) allow(key string, cap int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if time.Since(l.window) > limiterWindow {
		for i := range l.counts {
			clear(l.counts[i][:])
		}
		l.window = time.Now()
	}
	est := uint16(0xffff)
	for i := range l.counts {
		h := maphash.String(l.seeds[i], key) % cols
		if l.counts[i][h] < 0xffff {
			l.counts[i][h]++
		}
		est = min(est, l.counts[i][h])
	}
	return int(est) <= cap
}

type member struct {
	id       string
	hostname string
	// from: the id the node sends in its frames, so a notice about it names it whatever its name
	from    string
	session string
	ch      chan []byte
	conn    *websocket.Conn
	log     *slog.Logger
	// gone tells the room it left, once it has been away for the grace
	gone *time.Timer
}

type room struct {
	secret []byte
	file   string
	// video is the opener's, for a refused joiner (wire.VideoHeader)
	video   string
	members map[*member]struct{}
	// away: members whose connection dropped, by session, until they come back or the
	// room is told they left
	away map[string]*member
}

type relay struct {
	mu    sync.Mutex
	rooms map[string]*room

	limiter    *limiter
	remembered *remembered
	conns      atomic.Int64
	perHour    int
	maxRooms   int
	maxConns   int64
	trusted    bool
	byteRate   rate.Limit
	byteBurst  int
	ping       time.Duration
	timeout    time.Duration
	grace      time.Duration
}

func (r *relay) ip(req *http.Request) string {
	if r.trusted {
		// last element, not first: with one proxy appending, the last entry is the
		// proxy's own view of the direct peer and a client cannot forge it
		if fwd := req.Header.Values("X-Forwarded-For"); len(fwd) > 0 {
			parts := strings.Split(strings.Join(fwd, ","), ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
				return last
			}
		}
	}
	host, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil {
		return req.RemoteAddr
	}
	return host
}

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

func notice(m *member, text string) []byte {
	event, _ := json.Marshal(mpv.Event{Name: "show-text", Data: text})
	b, _ := json.Marshal(wire.Message{Hostname: m.hostname, From: m.from, Event: event})
	return b
}

func (r *relay) broadcast(name string, from *member, b []byte) {
	r.mu.Lock()
	rm, ok := r.rooms[name]
	if !ok {
		r.mu.Unlock()
		return
	}
	members := slices.Collect(maps.Keys(rm.members))
	r.mu.Unlock()

	for _, m := range members {
		if m == from {
			continue
		}
		select {
		case m.ch <- b:
		default:
			// 64 frames behind is not a slow client, it is a dead one
			m.log.Warn("send buffer full, closing")
			m.conn.CloseNow()
		}
	}
}

// admit enforces the caps, cheapest first, and creates the room if it is new. It runs
// before the upgrade, so a refused caller never becomes a websocket.
//
// old is the room as it was remembered: it reopens only with its secret and for its file.
// It returns the room the caller was checked against. add and leave act on it only while it
// is still the room of that name: otherwise a handler slow to add could join a newer room
// of that name, whose secret and file it was never checked against.
func (r *relay) admit(name string, secret []byte, file, video, ip string, old *known) (*room, bool, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	rm, exists := r.rooms[name]
	if exists {
		if subtle.ConstantTimeCompare(rm.secret, secret) != 1 {
			// a wrong secret is the only lock on the door, so grind attempts cost
			// quota and eventually stop being answered at all
			if !r.limiter.allow(ip, r.perHour) {
				return nil, false, http.StatusTooManyRequests, fmt.Errorf("too many failed attempts")
			}
			return nil, false, http.StatusForbidden, fmt.Errorf("bad secret")
		}
		if rm.file != file {
			return nil, false, http.StatusConflict, otherFile{rm.video}
		}
		return rm, false, 0, nil
	}
	if old != nil {
		sum := sha256.Sum256(secret)
		if subtle.ConstantTimeCompare(old.secret[:], sum[:]) != 1 {
			if !r.limiter.allow(ip, r.perHour) {
				return nil, false, http.StatusTooManyRequests, fmt.Errorf("too many failed attempts")
			}
			return nil, false, http.StatusForbidden, fmt.Errorf("bad secret")
		}
		if old.file != file {
			// a remembered room keeps no video: names stay off the disk
			return nil, false, http.StatusConflict, otherFile{}
		}
	}
	if !r.limiter.allow(ip, r.perHour) {
		return nil, false, http.StatusTooManyRequests, fmt.Errorf("room creation rate limit")
	}
	if len(r.rooms) >= r.maxRooms {
		return nil, false, http.StatusServiceUnavailable, fmt.Errorf("relay is full")
	}
	rm = &room{secret: secret, file: file, video: video, members: map[*member]struct{}{}, away: map[string]*member{}}
	r.rooms[name] = rm
	return rm, true, 0, nil
}

// otherFile is a 409, with the room's video for the joiner.
type otherFile struct{ video string }

func (otherFile) Error() string { return "not the same file" }

// add registers m once its conn is set, so broadcast never reaches a member with a nil
// conn. It returns the stale member m replaced if this is the same node reconnecting, and
// false if rm, the room m was admitted to, was reaped after admit. The notices are queued
// under the same lock, so "has joined" reaches exactly the members m found, and those are
// the ones m is told it is connected to.
func (r *relay) add(name string, rm *room, m *member) (*member, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rooms[name] != rm {
		return nil, false
	}
	var stale *member
	for other := range rm.members {
		if other.session == m.session {
			delete(rm.members, other)
			stale = other
		}
	}
	if away, ok := rm.away[m.session]; ok && stale == nil {
		away.gone.Stop()
		delete(rm.away, m.session)
		stale = away
	}
	// a reconnect is not news to the room, which never heard it leave
	joined := notice(m, m.hostname+mpv.HasJoined)
	for other := range rm.members {
		if stale == nil {
			queue(other, joined)
		}
		queue(m, notice(other, mpv.ConnectedTo+other.hostname))
	}
	rm.members[m] = struct{}{}
	return stale, true
}

// queue drops a notice rather than block under r.mu; notices are cosmetic.
func queue(m *member, b []byte) {
	select {
	case m.ch <- b:
	default:
	}
}

// leave removes m from rm and reaps rm once it is empty, never a newer room of that name. A
// nil m only reaps, and so does an m that add already replaced: the room never heard it
// leave. A member that dropped without saying goodbye is away: the room is told it left
// only if it isn't back within the grace, as most drops come back in a second and a leave
// stops the party. It returns what became of m: "left", "away" or "replaced by its
// reconnect".
func (r *relay) leave(name string, rm *room, m *member, bye bool) string {
	r.mu.Lock()
	if r.rooms[name] != rm {
		r.mu.Unlock()
		return replaced
	}
	_, present := rm.members[m]
	delete(rm.members, m)
	reaped := len(rm.members) == 0
	away := present && !reaped && !bye
	if reaped {
		delete(r.rooms, name)
		for _, a := range rm.away {
			a.gone.Stop()
		}
	}
	if away {
		if old, ok := rm.away[m.session]; ok {
			old.gone.Stop()
		}
		rm.away[m.session] = m
		m.gone = time.AfterFunc(r.grace, func() { r.notBack(name, rm, m) })
	}
	r.mu.Unlock()
	if reaped {
		if err := r.remembered.touch(name); err != nil {
			slog.Error("remembering a room failed", "room", clean(name), "err", err)
		}
	}
	switch {
	case away:
		return "away"
	case present:
		r.broadcast(name, m, notice(m, m.hostname+mpv.HasLeft))
		return "left"
	}
	return replaced
}

const replaced = "replaced by its reconnect"

// notBack tells the room that m, away for the whole grace, left.
func (r *relay) notBack(name string, rm *room, m *member) {
	r.mu.Lock()
	still := r.rooms[name] == rm && rm.away[m.session] == m
	if still {
		delete(rm.away, m.session)
	}
	r.mu.Unlock()
	if still {
		r.broadcast(name, m, notice(m, m.hostname+mpv.HasLeft))
		m.log.Info("not back", "seconds", int(r.grace.Seconds()))
	}
}

func (r *relay) counts(name string) (members, rooms int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rm, ok := r.rooms[name]; ok {
		members = len(rm.members)
	}
	return members, len(r.rooms)
}

func (r *relay) write(c context.Context, m *member) {
	ticker := time.NewTicker(r.ping)
	defer ticker.Stop()
	defer m.conn.CloseNow()
	for {
		select {
		case <-c.Done():
			return
		case b := <-m.ch:
			ctx, cancel := context.WithTimeout(c, r.timeout)
			err := m.conn.Write(ctx, websocket.MessageText, b)
			cancel()
			if err != nil {
				m.log.Info("write failed", "err", err)
				return
			}
		case <-ticker.C:
			// a party sits idle for hours between pauses; without this, NAT and
			// proxy idle timeouts kill the connection silently
			ctx, cancel := context.WithTimeout(c, r.timeout)
			err := m.conn.Ping(ctx)
			cancel()
			if err != nil {
				m.log.Info("ping failed", "err", err)
				return
			}
		}
	}
}

func refuse(res http.ResponseWriter, l *slog.Logger, code int, reason string) {
	l.Info("refused", "status", code, "reason", reason)
	http.Error(res, reason, code)
}

func (r *relay) handle(res http.ResponseWriter, req *http.Request) {
	// random, not a counter: the same id must not mean two connections across a restart
	id := strconv.FormatUint(rand.Uint64(), 36)
	// reserve first: a flood would otherwise all pass a Load() check before any of
	// them incremented
	if r.conns.Add(1) > r.maxConns {
		r.conns.Add(-1)
		refuse(res, slog.With("conn", id, "ip", r.ip(req)), http.StatusServiceUnavailable, "too many connections")
		return
	}
	defer r.conns.Add(-1)

	q := req.URL.Query()
	name, from, session := q.Get(wire.RoomParam), q.Get(wire.IDParam), q.Get(wire.SessionParam)
	hostname := clean(q.Get(wire.HostnameParam))
	ip := r.ip(req)
	l := slog.With("conn", id, "ip", ip, "room", clean(name), "hostname", hostname)
	if name == "" || hostname == "" || from == "" || session == "" {
		refuse(res, l, http.StatusBadRequest, "room, hostname, id and session are required")
		return
	}
	secret, file := []byte(req.Header.Get(wire.SecretHeader)), q.Get(wire.FileParam)
	// both are kept on disk once the room closes
	if utf8.RuneCountInString(name) > wire.MaxRoom || len(file) > wire.MaxFile {
		refuse(res, l, http.StatusBadRequest, "room name or file too long")
		return
	}
	video := req.Header.Get(wire.VideoHeader)
	if len(video) > wire.MaxVideo {
		refuse(res, l, http.StatusBadRequest, "video too long")
		return
	}

	// read before admit takes r.mu, so one request never holds every room up on the disk
	old, err := r.remembered.lookup(name)
	if err != nil {
		l.Error("reading remembered rooms failed", "err", err)
		refuse(res, l, http.StatusServiceUnavailable, "relay storage failed")
		return
	}
	rm, created, code, err := r.admit(name, secret, file, video, ip, old)
	if err != nil {
		if o, ok := err.(otherFile); ok {
			res.Header().Set(wire.VideoHeader, o.video)
		}
		refuse(res, l, code, err.Error())
		return
	}
	if created {
		if err := r.remembered.remember(name, secret, file); err != nil {
			l.Error("remembering a room failed", "err", err)
		}
	}
	// the node that opened the room answers joiners with its position
	if created {
		res.Header().Set(wire.OpenedHeader, "yes")
	}
	m := &member{id: id, hostname: hostname, from: from, session: session, ch: make(chan []byte, sendBuffer), log: l}
	r.serve(res, req, name, rm, m)
}

// serve runs an admitted member's connection: it joins the room, and every frame it reads
// goes to the others until it leaves.
func (r *relay) serve(res http.ResponseWriter, req *http.Request, name string, rm *room, m *member) {
	l := m.log
	conn, err := websocket.Accept(res, req, nil)
	if err != nil {
		// admit may have just created the room; drop it again if it is still empty
		r.leave(name, rm, nil, true)
		l.Info("upgrade failed", "err", err)
		return
	}
	conn.SetReadLimit(readLimit)
	m.conn = conn
	stale, ok := r.add(name, rm, m)
	if !ok {
		// the redial goes through admit again, which recreates the room
		l.Info("room closed before the join landed, sent back to redial")
		conn.Close(websocket.StatusTryAgainLater, "room closed")
		return
	}
	replaces := ""
	if stale != nil {
		stale.conn.CloseNow()
		replaces = stale.id
	}

	start, frames := time.Now(), 0
	var readErr error
	c, cancel := context.WithCancel(req.Context())
	defer func() {
		cancel()
		conn.CloseNow()
		// a node that ends its party says goodbye; a connection that just died doesn't
		msg := r.leave(name, rm, m, websocket.CloseStatus(readErr) == websocket.StatusNormalClosure)
		members, rooms := r.counts(name)
		l.Info(msg, "seconds", int(time.Since(start).Seconds()), "frames", frames, "reason", readErr, "members", members, "rooms", rooms)
	}()

	go r.write(c, m)
	members, rooms := r.counts(name)
	l.Info("joined", "replaces", replaces, "members", members, "rooms", rooms)

	// over its rate, a member's next frame waits: TCP slows the sender, and nobody is cut off
	limit := rate.NewLimiter(r.byteRate, r.byteBurst)
	for {
		var b []byte
		_, b, readErr = conn.Read(c)
		if readErr != nil {
			return
		}
		frames++
		if readErr = limit.WaitN(c, len(b)); readErr != nil {
			return
		}
		r.broadcast(name, m, b)
	}
}

func str(s string) (string, error) { return s, nil }

func env[T any](key string, def T, parse func(string) (T, error)) T {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	t, err := parse(v)
	if err != nil {
		log.Fatalf("%s=%q: %v", key, v, err)
	}
	return t
}

func main() {
	c, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()

	// also routes the log package, so net/http's own errors land here too
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))

	addr := env("ADDR", ":8080", str)
	r := &relay{
		rooms:     map[string]*room{},
		limiter:   newLimiter(),
		perHour:   env("ROOMS_PER_HOUR", 10, strconv.Atoi),
		maxRooms:  env("MAX_ROOMS", 10000, strconv.Atoi),
		maxConns:  int64(env("MAX_CONNS", 5000, strconv.Atoi)),
		trusted:   env("TRUST_PROXY", false, strconv.ParseBool),
		byteRate:  memberRate,
		byteBurst: memberBurst,
		ping:      pingInterval,
		timeout:   writeTimeout,
		grace:     leaveGrace,
	}
	db := env("DB", "relay.db", str)
	var err error
	if r.remembered, err = openRemembered(db); err != nil {
		log.Fatalf("DB=%q: %v", db, err)
	}
	defer r.remembered.db.Close()

	mux := http.NewServeMux()
	mux.HandleFunc(wire.Path, r.handle)
	s := &http.Server{
		Addr:    addr,
		Handler: mux,
		// no ReadTimeout on purpose: it would put an absolute deadline on the
		// hijacked conn and kill every long-lived websocket
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    8192,
		BaseContext:       func(net.Listener) context.Context { return c },
	}
	go func() {
		<-c.Done()
		shutdown, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		s.Shutdown(shutdown)
	}()

	slog.Info("listening", "addr", addr, "trust_proxy", r.trusted,
		"rooms_per_hour", r.perHour, "max_rooms", r.maxRooms, "max_conns", r.maxConns)
	slog.Info("stopped", "reason", s.ListenAndServe())
}
