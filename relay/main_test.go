package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	url2 "net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/mhashemm/watchparty/relay/wire"
)

// newRelay remembers rooms in memory, as main requires.
func newRelay(t *testing.T, perHour, maxRooms int, maxConns int64) *relay {
	t.Helper()
	rm, err := openRemembered(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rm.db.Close() })
	return &relay{
		remembered: rm,
		rooms:      map[string]*room{},
		limiter:    newLimiter(),
		perHour:    perHour,
		maxRooms:   maxRooms,
		maxConns:   maxConns,
		byteRate:   memberRate,
		byteBurst:  memberBurst,
		ping:       pingInterval,
		timeout:    writeTimeout,
		grace:      leaveGrace,
	}
}

// relays maps each served url to its relay, so join can wait for registration
var relays sync.Map

func serve(t *testing.T, r *relay) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", r.handle)
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	url := "ws" + s.URL[len("http"):]
	relays.Store(url, r)
	return url
}

func members(r *relay, roomName string) []*member {
	r.mu.Lock()
	defer r.mu.Unlock()
	var all []*member
	for _, rm := range r.rooms {
		if rm.name == roomName {
			all = slices.AppendSeq(all, maps.Keys(rm.members))
		}
	}
	return all
}

// join returns once the relay has registered the member, not just once the
// handshake is done: add runs after Accept, so a frame sent in between misses it.
// asNode adds what every node sends, a random id and session, unless the test names them.
func asNode(hostname string) string {
	for _, p := range []string{wire.IDParam, wire.SessionParam} {
		if !strings.Contains(hostname, "&"+p+"=") {
			hostname += "&" + p + "=" + rand.Text()
		}
	}
	return hostname
}

func join(t *testing.T, url, roomName, secret, hostname string) (*websocket.Conn, int) {
	t.Helper()
	v, _ := relays.Load(url)
	r := v.(*relay)
	before := members(r, roomName)
	conn, res, err := websocket.Dial(context.Background(),
		url+wire.Path+"?room="+roomName+"&hostname="+asNode(hostname),
		&websocket.DialOptions{HTTPHeader: http.Header{wire.SecretHeader: {secret}}})
	if err != nil {
		if res != nil {
			return nil, res.StatusCode
		}
		t.Fatalf("dial %s: %s", roomName, err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	eventually(t, "the relay never registered "+hostname, func() bool {
		return slices.ContainsFunc(members(r, roomName), func(m *member) bool { return !slices.Contains(before, m) })
	})
	return conn, http.StatusSwitchingProtocols
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

// mark sends a playback frame. Each member's queue is FIFO, so whatever the relay
// sent a member before the mark arrives before it: reading up to the mark proves
// an absence without waiting out a timeout.
func mark(t *testing.T, conn *websocket.Conn, from string) {
	t.Helper()
	b, _ := json.Marshal(wire.Message{Hostname: from, Event: json.RawMessage(`{"name":"mark"}`)})
	if err := conn.Write(context.Background(), websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
}

// noticesBefore returns the notices that arrive ahead of the next playback frame.
func noticesBefore(t *testing.T, conn *websocket.Conn) []string {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	got := []string{}
	for {
		_, b, err := conn.Read(c)
		if err != nil {
			t.Fatalf("no playback frame after %v: %s", got, err)
		}
		m := wire.Message{}
		json.Unmarshal(b, &m)
		e := struct {
			Name string `json:"name"`
			Data string `json:"data"`
		}{}
		json.Unmarshal(m.Event, &e)
		if e.Name != "show-text" {
			return got
		}
		got = append(got, e.Data)
	}
}

// recvEvent reads until it sees a real playback frame, skipping the join/leave
// notices the relay synthesizes, or gives up after timeout.
func recvEvent(t *testing.T, conn *websocket.Conn, timeout time.Duration) (wire.Message, bool) {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for {
		_, b, err := conn.Read(c)
		if err != nil {
			return wire.Message{}, false
		}
		m := wire.Message{}
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("bad frame: %s", b)
		}
		e := struct {
			Name string `json:"name"`
		}{}
		json.Unmarshal(m.Event, &e)
		if e.Name == "show-text" {
			continue // join/leave notice
		}
		return m, true
	}
}

// A member over its byte rate is slowed, not cut off: each frame past the burst waits its
// share of the rate, so the relay is no pipe. A frame can't come early, so the lower bound
// is safe at any speed.
func TestAMembersFramesAreSpacedByItsRate(t *testing.T) {
	t.Parallel()
	r := newRelay(t, 10, 10, 10)
	r.byteRate, r.byteBurst = 80<<10, readLimit
	url := serve(t, r)
	a, _ := join(t, url, "room", "s", "a")
	b, _ := join(t, url, "room", "s", "b")

	frame := []byte(strings.Repeat("x", readLimit))
	start := time.Now()
	for range 3 {
		if err := a.Write(context.Background(), websocket.MessageText, frame); err != nil {
			t.Fatal(err)
		}
	}
	for got := 0; got < 3; {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, msg, err := b.Read(c)
		cancel()
		if err != nil {
			t.Fatalf("after %d frames: %v", got, err)
		}
		// b's notice that a is here comes first
		if len(msg) == readLimit {
			got++
		}
	}
	// the burst takes the first; the others wait 4096 bytes at 80KB/s each, 50ms
	if took := time.Since(start); took < 90*time.Millisecond {
		t.Fatalf("three full frames arrived in %s, want the rate to space them 100ms", took)
	}
	// still a member: a frame within the rate goes through
	if err := a.Write(context.Background(), websocket.MessageText, []byte("small")); err != nil {
		t.Fatal(err)
	}
	c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, msg, err := b.Read(c); err != nil || string(msg) != "small" {
		t.Fatalf("after the fast frames, a's next one: %q, %v", msg, err)
	}
}

// The sender must not receive its own frame back. This is what makes the
// counter/staleness machinery unnecessary in relay mode; if it regresses, every
// event loops forever.
func TestBroadcastReachesEveryoneButTheSender(t *testing.T) {
	t.Parallel()
	url := serve(t, newRelay(t, 10, 10, 10))
	a, _ := join(t, url, "room", "s3cret", "a")
	b, _ := join(t, url, "room", "s3cret", "b")
	c, _ := join(t, url, "room", "s3cret", "c")

	sent, _ := json.Marshal(wire.Message{Hostname: "a", Event: json.RawMessage(`{"name":"pause","data":"yes"}`)})
	if err := a.Write(context.Background(), websocket.MessageText, sent); err != nil {
		t.Fatal(err)
	}

	for name, conn := range map[string]*websocket.Conn{"b": b, "c": c} {
		got, ok := recvEvent(t, conn, 2*time.Second)
		if !ok {
			t.Fatalf("%s never received a's event", name)
		}
		if got.Hostname != "a" || string(got.Event) != `{"name":"pause","data":"yes"}` {
			t.Fatalf("%s got %+v", name, got)
		}
	}

	mark(t, b, "b")
	if got, ok := recvEvent(t, a, 2*time.Second); !ok || got.Hostname != "b" {
		t.Fatalf("the sender received %+v before b's mark, want its own event never to come back", got)
	}
}

// The room hears about the joiner, and the joiner hears about the room. Without
// the second half the last node in would believe it was alone.
func TestJoinerLearnsWhoIsAlreadyThere(t *testing.T) {
	t.Parallel()
	url := serve(t, newRelay(t, 10, 10, 10))
	a, _ := join(t, url, "room", "s", "a")
	join(t, url, "room", "s", "b")
	c, _ := join(t, url, "room", "s", "c")

	// c's mark reaches a only from c's read loop, which starts after c's notices are queued
	mark(t, c, "c")
	noticesBefore(t, a)
	mark(t, a, "a")
	got := noticesBefore(t, c)
	for _, want := range []string{"connected to a", "connected to b"} {
		if !slices.Contains(got, want) {
			t.Fatalf("last joiner was not told about the room: got %v, want %q", got, want)
		}
	}
}

// A node whose connection died on its side but not on the relay's redials with the
// same session. The relay must swap it in silently rather than keep the stale
// member until the ping reaps it and tell the room it joined twice.
func TestReconnectReplacesStaleMember(t *testing.T) {
	t.Parallel()
	r := newRelay(t, 10, 10, 10)
	url := serve(t, r)
	a, _ := join(t, url, "room", "s", "a")
	stale, _ := join(t, url, "room", "s", "b&session=x")
	fresh, _ := join(t, url, "room", "s", "b&session=x")

	c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for {
		if _, _, err := stale.Read(c); err != nil {
			if c.Err() != nil {
				t.Fatal("the stale connection was left open")
			}
			break
		}
	}
	// the stale handler's leave runs before it releases its conn slot
	eventually(t, "the stale handler never finished", func() bool { return r.conns.Load() == 2 })
	mark(t, fresh, "b")
	if got := noticesBefore(t, a); !slices.Equal(got, []string{"b has joined"}) {
		t.Fatalf("room was told %v, want one join and no leave", got)
	}
	mark(t, a, "a")
	if got := noticesBefore(t, fresh); !slices.Contains(got, "connected to a") || slices.Contains(got, "connected to b") {
		t.Fatalf("reconnected node was told %v, want a and not itself", got)
	}
}

// A member whose connection drops and comes back within the grace was never gone: the
// room is told neither that it left nor that it joined, so nobody stops for it.
func TestAMemberBackWithinTheGraceWasNeverGone(t *testing.T) {
	t.Parallel()
	r := newRelay(t, 10, 10, 10)
	url := serve(t, r)
	a, _ := join(t, url, "room", "s", "a")
	b, _ := join(t, url, "room", "s", "b&session=x")
	b.CloseNow()
	eventually(t, "the drop never reached the relay", func() bool { return r.conns.Load() == 1 })
	back, _ := join(t, url, "room", "s", "b&session=x")
	mark(t, back, "b")
	if got := noticesBefore(t, a); !slices.Equal(got, []string{"b has joined"}) {
		t.Fatalf("room was told %v, want only the first join", got)
	}
	mark(t, a, "a")
	if got := noticesBefore(t, back); !slices.Equal(got, []string{"connected to a"}) {
		t.Fatalf("the member back was told %v, want who is there", got)
	}
}

// One not back within the grace left, and the room is told, by its id; one that says goodbye
// is gone at once.
func TestAMemberNotBackOrSayingGoodbyeLeft(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		grace time.Duration
		end   func(*websocket.Conn)
	}{
		"not back": {50 * time.Millisecond, func(c *websocket.Conn) { c.CloseNow() }},
		"goodbye":  {time.Hour, func(c *websocket.Conn) { c.Close(websocket.StatusNormalClosure, "bye") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRelay(t, 10, 10, 10)
			r.grace = tc.grace
			url := serve(t, r)
			a, _ := join(t, url, "room", "s", "a")
			b, _ := join(t, url, "room", "s", "b&session=x&id=b1")
			tc.end(b)
			c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			got := []string{}
			for !slices.Contains(got, "b has left") {
				_, msg, err := a.Read(c)
				if err != nil {
					t.Fatalf("the room heard %v, and never that b left: %s", got, err)
				}
				m, e := wire.Message{}, struct{ Data string }{}
				json.Unmarshal(msg, &m)
				json.Unmarshal(m.Event, &e)
				got = append(got, e.Data)
				// by the id b sends, not its name, which another member may share
				if e.Data == "b has left" && m.From != "b1" {
					t.Fatalf("b's leave came from %q, want its id b1", m.From)
				}
			}
		})
	}
}

// The room closing while a member is away forgets it: nobody is left to tell.
func TestARoomClosingForgetsWhoIsAway(t *testing.T) {
	t.Parallel()
	r := newRelay(t, 10, 10, 10)
	url := serve(t, r)
	a, _ := join(t, url, "room", "s", "a")
	b, _ := join(t, url, "room", "s", "b&session=x")
	b.CloseNow()
	eventually(t, "the drop never reached the relay", func() bool { return r.conns.Load() == 1 })
	r.mu.Lock()
	gone := r.rooms[roomKey("room", []byte("s"))].away["x"].gone
	r.mu.Unlock()
	a.Close(websocket.StatusNormalClosure, "bye")
	eventually(t, "the room never closed", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.rooms) == 0
	})
	if gone.Stop() {
		t.Fatal("the room closed, and its away member would still be told about")
	}
}

func queued(m *member) []string {
	got := []string{}
	for {
		select {
		case b := <-m.ch:
			msg := wire.Message{}
			json.Unmarshal(b, &msg)
			e := struct {
				Data string `json:"data"`
			}{}
			json.Unmarshal(msg.Event, &e)
			got = append(got, e.Data)
		default:
			slices.Sort(got)
			return got
		}
	}
}

// "has joined" goes to the members add saw, so a later joiner is never told about
// someone it already found in the room, and a reconnect never hears of itself.
func TestJoinNoticesGoToTheRoomAddSaw(t *testing.T) {
	t.Parallel()
	r := newRelay(t, 10, 10, 10)
	rm := &room{members: map[*member]struct{}{}, away: map[string]*member{}}
	r.rooms["room"] = rm
	mk := func(hostname, session string) *member {
		return &member{hostname: hostname, session: session, ch: make(chan []byte, sendBuffer)}
	}
	b, a, c := mk("b", "y"), mk("a", "x"), mk("c", "z")
	r.add("room", rm, b)
	r.add("room", rm, a)
	r.add("room", rm, c)
	if got := queued(b); !slices.Equal(got, []string{"a has joined", "c has joined"}) {
		t.Fatalf("b got %v", got)
	}
	if got := queued(a); !slices.Equal(got, []string{"c has joined", "connected to b"}) {
		t.Fatalf("a got %v", got)
	}
	if got := queued(c); !slices.Equal(got, []string{"connected to a", "connected to b"}) {
		t.Fatalf("c got %v, want no join for someone already there", got)
	}

	fresh := mk("a", "x")
	if stale, _ := r.add("room", rm, fresh); stale != a {
		t.Fatal("the reconnect did not replace the stale member")
	}
	if got := queued(fresh); !slices.Equal(got, []string{"connected to b", "connected to c"}) {
		t.Fatalf("reconnect got %v, want the room and not itself", got)
	}
	for _, m := range []*member{b, c} {
		if got := queued(m); len(got) != 0 {
			t.Fatalf("%s was told %v about a reconnect", m.hostname, got)
		}
	}
}

// The last member can leave between a joiner's admit and its add. The joiner must
// not be left connected to a room that no longer exists.
func TestAddToAReapedRoomFails(t *testing.T) {
	t.Parallel()
	r := newRelay(t, 10, 10, 10)
	rm, _, _, err := r.admit("room", "room", "f", "", "ip", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.leave("room", rm, nil, true)
	if _, ok := r.add("room", rm, &member{hostname: "a", ch: make(chan []byte, 1)}); ok {
		t.Fatal("add succeeded on a reaped room")
	}
	if _, exists := r.rooms["room"]; exists {
		t.Fatal("add recreated the room behind admit's back")
	}
}

// A joiner's handler can be slow between admit and add, long enough for its room to close
// and someone to open a newer one of that key. The joiner was checked against the old
// room's file, so it must not join the newer one, nor reap it while its opener isn't in yet.
func TestAJoinNeverLandsInANewerRoom(t *testing.T) {
	t.Parallel()
	r := newRelay(t, 10, 10, 10)
	old, _, _, err := r.admit("room", "room", "f", "", "ip", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.leave("room", old, nil, true)
	newer, _, _, err := r.admit("room", "room", "other", "", "ip", nil)
	if err != nil {
		t.Fatal(err)
	}
	late := &member{hostname: "b", session: "x", ch: make(chan []byte, sendBuffer)}
	if _, ok := r.add("room", old, late); ok {
		t.Fatal("a member admitted to the old room joined the newer one")
	}
	r.leave("room", old, late, false)
	if r.rooms["room"] != newer {
		t.Fatal("a late leave from the old room reaped the newer one before its opener was in")
	}
	if _, ok := r.add("room", newer, &member{hostname: "a", session: "y", ch: make(chan []byte, sendBuffer)}); !ok {
		t.Fatal("the opener couldn't join the room it opened")
	}
}

// A room is its name and secret together, so nobody can take a name from anyone: another
// secret opens another room, and neither hears the other.
func TestAnotherSecretIsAnotherRoom(t *testing.T) {
	t.Parallel()
	url := serve(t, newRelay(t, 100, 10, 10))
	a, _ := join(t, url, "room", "right", "a")
	if first, code := opened(t, url, "room", "wrong", "b"); code != http.StatusSwitchingProtocols || !first {
		t.Fatalf("another secret got %d, opened=%v; want a room of its own", code, first)
	}
	b, _ := join(t, url, "room", "wrong", "b")
	d, _ := join(t, url, "room", "wrong", "d")
	c, _ := join(t, url, "room", "right", "c")

	// b's read loop forwards one frame after another: once d has the second, the first
	// has gone wherever it would go, so it would reach a before c's mark
	mark(t, b, "b")
	mark(t, b, "b2")
	for _, want := range []string{"b", "b2"} {
		if got, ok := recvEvent(t, d, 2*time.Second); !ok || got.Hostname != want {
			t.Fatalf("d got %+v, want %s's mark", got, want)
		}
	}
	mark(t, c, "c")
	if got, ok := recvEvent(t, a, 2*time.Second); !ok || got.Hostname != "c" {
		t.Fatalf("a heard %+v first, want c's mark: nothing from the other room", got)
	}
}

// The room keeps its creator's file fingerprint, and a joiner playing another file
// is refused before the upgrade.
func TestDifferentFileIsRejected(t *testing.T) {
	t.Parallel()
	url := serve(t, newRelay(t, 100, 10, 10))
	join(t, url, "room", "s", "a&file=abc")

	if _, code := join(t, url, "room", "s", "b&file=xyz"); code != http.StatusConflict {
		t.Fatalf("a different file got %d, want 409", code)
	}
	if _, code := join(t, url, "room", "s", "b"); code != http.StatusConflict {
		t.Fatalf("no file got %d, want 409", code)
	}
	if _, code := join(t, url, "room", "s", "b&file=abc"); code != http.StatusSwitchingProtocols {
		t.Fatalf("the same file got %d, want an upgrade", code)
	}
}

// Joining an existing room must not cost quota, or a party of eight would lock
// itself out.
func TestOnlyRoomCreationIsRateLimited(t *testing.T) {
	t.Parallel()
	url := serve(t, newRelay(t, 2, 100, 100))

	for i := range 2 {
		if _, code := join(t, url, "room"+strconv.Itoa(i), "s", "a"); code != http.StatusSwitchingProtocols {
			t.Fatalf("room %d got %d, want an upgrade", i, code)
		}
	}
	if _, code := join(t, url, "room2", "s", "a"); code != http.StatusTooManyRequests {
		t.Fatalf("third new room got %d, want 429", code)
	}
	for i := range 2 {
		if _, code := join(t, url, "room"+strconv.Itoa(i), "s", "b"); code != http.StatusSwitchingProtocols {
			t.Fatalf("joining existing room %d got %d, want an upgrade", i, code)
		}
	}
}

// Guessing a secret is opening rooms, which costs quota.
func TestSecretGrindingIsRateLimited(t *testing.T) {
	t.Parallel()
	url := serve(t, newRelay(t, 3, 100, 100))
	join(t, url, "room", "right", "a")

	codes := map[int]int{}
	for i := range 10 {
		_, code := join(t, url, "room", "guess"+strconv.Itoa(i), "b")
		codes[code]++
	}
	if codes[http.StatusTooManyRequests] == 0 {
		t.Fatalf("brute force was never throttled: %v", codes)
	}
}

func TestMaxRoomsAndMaxConns(t *testing.T) {
	t.Parallel()
	r := newRelay(t, 100, 1, 100)
	url := serve(t, r)
	join(t, url, "first", "s", "a")
	if _, code := join(t, url, "second", "s", "b"); code != http.StatusServiceUnavailable {
		t.Fatalf("second room got %d, want 503", code)
	}

	r2 := newRelay(t, 100, 100, 2)
	url2 := serve(t, r2)
	join(t, url2, "room", "s", "a")
	join(t, url2, "room", "s", "b")
	if _, code := join(t, url2, "room", "s", "c"); code != http.StatusServiceUnavailable {
		t.Fatalf("third conn got %d, want 503", code)
	}
}

// The whole reason the limiter is a sketch and not a map: memory must not grow
// with the number of distinct source addresses.
func TestLimiterDoesNotAllocatePerIP(t *testing.T) {
	l := newLimiter()
	for i := range 200_000 {
		l.allow("10."+strconv.Itoa(i%256)+"."+strconv.Itoa(i/256%256)+"."+strconv.Itoa(i/65536), 10)
	}
	if n := testing.AllocsPerRun(100, func() { l.allow("192.0.2.1", 10) }); n != 0 {
		t.Fatalf("limiter allocated %.1f times per check under load", n)
	}
}

// A sketch may over-count on collisions but must never under-count, or an
// attacker could collide their way past the cap.
func TestLimiterNeverUnderCounts(t *testing.T) {
	t.Parallel()
	l := newLimiter()
	const want = 50
	for i := range want {
		l.allow("198.51.100.7", 1_000_000)
		for j := range 100 {
			l.allow("10.0."+strconv.Itoa(i)+"."+strconv.Itoa(j), 1_000_000)
		}
	}
	if l.allow("198.51.100.7", want-2) {
		t.Fatal("estimate fell below the true count; an attacker could collide past the cap")
	}
}

// The accepted cost of fixed memory is occasional false rejection, so keep the
// sketch wide enough that it does not happen at realistic load.
func TestLimiterDoesNotFalselyRejectAtRealisticLoad(t *testing.T) {
	t.Parallel()
	l := newLimiter()
	for i := range 10_000 {
		l.allow("172.16."+strconv.Itoa(i/256)+"."+strconv.Itoa(i%256), 10)
	}
	if !l.allow("203.0.113.9", 10) {
		t.Fatal("a fresh ip was rejected after only 10k others; cols is too small")
	}
}

func TestLimiterResetsOnWindowRollover(t *testing.T) {
	t.Parallel()
	l := newLimiter()
	for range 20 {
		l.allow("203.0.113.1", 5)
	}
	if l.allow("203.0.113.1", 5) {
		t.Fatal("expected the ip to be over its cap")
	}
	l.window = time.Now().Add(-2 * limiterWindow)
	if !l.allow("203.0.113.1", 5) {
		t.Fatal("window rollover did not clear the counts")
	}
}

func TestMemberThatStopsAnsweringPingsIsRemoved(t *testing.T) {
	t.Parallel()
	r := newRelay(t, 10, 10, 10)
	r.ping, r.timeout = 50*time.Millisecond, 50*time.Millisecond
	join(t, serve(t, r), "deaf", "s", "a")

	eventually(t, "a member that never answers a ping still holds its room", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.rooms) == 0
	})
}

func TestCleanStripsControlChars(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"plain-host":                  "plain-host",
		"inj\r\n2026 FORGED log line": "inj2026 FORGED log line",
		"a\x1b[31mb":                  "a[31mb",
		"tab\there":                   "tabhere",
		"room\x7fdel":                 "roomdel",
		"a\u009b31mb":                 "a31mb",
		"café-room":                   "café-room",
	}
	for in, want := range cases {
		if got := clean(in); got != want {
			t.Errorf("clean(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHostnameIsSanitizedInNotices(t *testing.T) {
	t.Parallel()
	url := serve(t, newRelay(t, 10, 10, 10))
	a, _ := join(t, url, "room", "s", "a")
	// a spoofed hostname with a CRLF: cleaned at ingress, so the notice echoed to
	// the room (mpv OSD / GUI feed) must not carry the raw control char.
	evil, _ := join(t, url, "room", "s", "evil%0aFORGED")
	mark(t, evil, "evil") // evil's frame reaches a and terminates a's notice stream
	got := noticesBefore(t, a)
	for _, n := range got {
		if strings.ContainsAny(n, "\r\n") {
			t.Fatalf("notice carried a raw control char from a spoofed hostname: %q", n)
		}
	}
	if !slices.Contains(got, "evilFORGED has joined") {
		t.Fatalf("hostname not sanitized in notice: got %v", got)
	}
}

// Every node sends a room, a hostname, an id and a session. A request missing one is
// refused before it costs anything: an empty session would make every such member one
// another's reconnect.
func TestRelayRefusesARequestMissingAField(t *testing.T) {
	t.Parallel()
	url := serve(t, newRelay(t, 10, 10, 10))
	for _, q := range []string{"hostname=a&id=i&session=s", "room=r&id=i&session=s", "room=r&hostname=a&session=s", "room=r&hostname=a&id=i"} {
		_, res, err := websocket.Dial(context.Background(), url+wire.Path+"?"+q,
			&websocket.DialOptions{HTTPHeader: http.Header{wire.SecretHeader: {"s"}}})
		if err == nil || res == nil || res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: got %v, want 400", q, err)
		}
	}
}

// dial connects like a node, and returns the relay's answer; the conn is closed.
func dial(t *testing.T, url, roomName, secret, hostname string) (*http.Response, int) {
	t.Helper()
	conn, res, err := websocket.Dial(context.Background(),
		url+wire.Path+"?room="+roomName+"&hostname="+asNode(hostname),
		&websocket.DialOptions{HTTPHeader: http.Header{wire.SecretHeader: {secret}}})
	if err != nil {
		if res != nil {
			return res, res.StatusCode
		}
		t.Fatalf("dial %s: %s", roomName, err)
	}
	conn.CloseNow()
	return res, http.StatusSwitchingProtocols
}

// opened dials, and says whether this node opened the room.
func opened(t *testing.T, url, roomName, secret, hostname string) (bool, int) {
	t.Helper()
	res, code := dial(t, url, roomName, secret, hostname)
	return res != nil && res.Header.Get(wire.OpenedHeader) == "yes", code
}

func gone(t *testing.T, r *relay, roomName string) {
	t.Helper()
	eventually(t, roomName+" was never reaped", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return !slices.ContainsFunc(slices.Collect(maps.Values(r.rooms)), func(rm *room) bool { return rm.name == roomName })
	})
}

// A joiner refused for its file is told what the room plays, as its opener described it,
// while the room is open. A remembered room is on disk, and names stay off it, so it says
// nothing. An oversized description is refused.
func TestRefusedJoinerHearsTheOpenersVideo(t *testing.T) {
	t.Parallel()
	r, url := onDisk(t, t.TempDir()+"/relay.db")
	dialWith := func(file, video string) (*websocket.Conn, *http.Response) {
		conn, res, _ := websocket.Dial(context.Background(), url+wire.Path+"?room=room&hostname="+asNode("a&file="+file),
			&websocket.DialOptions{HTTPHeader: http.Header{wire.SecretHeader: {"s"}, wire.VideoHeader: {video}}})
		return conn, res
	}
	if _, res := dialWith("abc", strings.Repeat("v", wire.MaxVideo+1)); res == nil || res.StatusCode != http.StatusBadRequest {
		t.Fatalf("an oversized video got %v, want 400", res)
	}
	host, res := dialWith("abc", "described")
	if host == nil {
		t.Fatalf("the opener got %v", res)
	}
	refused := func(when, want string) {
		t.Helper()
		_, res := dialWith("xyz", "mine")
		if res == nil || res.StatusCode != http.StatusConflict || res.Header.Get(wire.VideoHeader) != want {
			t.Fatalf("%s: got %v", when, res)
		}
	}
	refused("open", "described")
	host.CloseNow()
	gone(t, r, "room")
	refused("remembered", "")
}

// onDisk remembers rooms in db, so a second relay on it is the first one restarted.
func onDisk(t *testing.T, db string) (*relay, string) {
	t.Helper()
	r := newRelay(t, 100, 100, 100)
	var err error
	if r.remembered, err = openRemembered(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.remembered.db.Close() })
	return r, serve(t, r)
}

// Whoever comes first opens a room, and is told so; a joiner of the open room isn't. A
// closed room reopens only for its file, across a relay restart, until it is forgotten:
// then it opens for any.
func TestARememberedRoomReopensOnlyForItsFile(t *testing.T) {
	t.Parallel()
	db := t.TempDir() + "/relay.db"
	r, url := onDisk(t, db)

	if first, code := opened(t, url, "fresh", "s", "a&file=f"); code != http.StatusSwitchingProtocols || !first {
		t.Fatalf("the first to a new room got %d, opened=%v; want an upgrade and opened", code, first)
	}
	host, _ := join(t, url, "room", "s", "a&file=f")
	if first, code := opened(t, url, "room", "s", "b&file=f"); code != http.StatusSwitchingProtocols || first {
		t.Fatalf("a joiner of an open room got %d, opened=%v; want an upgrade, not opened", code, first)
	}
	// a party that ran for a month is remembered from when it closed, not opened
	if _, err := r.remembered.db.Exec(`UPDATE remembered SET used = 0`); err != nil {
		t.Fatal(err)
	}
	host.CloseNow()
	gone(t, r, "room")

	r2, url2 := onDisk(t, db)
	if _, code := dial(t, url2, "room", "s", "b&file=other"); code != http.StatusConflict {
		t.Fatalf("reopening with another file got %d, want 409", code)
	}
	if first, code := opened(t, url2, "room", "s", "b&file=f"); code != http.StatusSwitchingProtocols || !first {
		t.Fatalf("reopening with its secret and file got %d, opened=%v; want an upgrade and opened", code, first)
	}
	gone(t, r2, "room")
	if _, err := r2.remembered.db.Exec(`UPDATE remembered SET used = 0`); err != nil {
		t.Fatal(err)
	}
	if first, code := opened(t, url2, "room", "s", "c&file=g"); code != http.StatusSwitchingProtocols || !first {
		t.Fatalf("a forgotten room got %d, opened=%v; want it to open for any file", code, first)
	}
}

// Anyone can open rooms, and each is kept on disk once it closes, so the relay takes a
// bounded name and file, and keeps so many rooms: past that, a new room opens as any does
// and is forgotten once it closes, while one already kept still reopens only for its file.
func TestWhatTheRelayKeepsOnDiskIsBounded(t *testing.T) {
	t.Parallel()
	r := newRelay(t, 100, 100, 100)
	r.remembered.max = 1
	url := serve(t, r)

	for _, name := range []string{"kept", "past"} {
		if first, code := opened(t, url, name, "s", "a&file=f"); code != http.StatusSwitchingProtocols || !first {
			t.Fatalf("opening %s got %d, opened=%v", name, code, first)
		}
		gone(t, r, name)
	}
	if _, code := dial(t, url, "kept", "s", "b&file=g"); code != http.StatusConflict {
		t.Fatalf("a kept room with another file got %d, want 409", code)
	}
	if first, code := opened(t, url, "past", "s", "b&file=g"); code != http.StatusSwitchingProtocols || !first {
		t.Fatalf("a room past the cap, reopened by another, got %d, opened=%v; want it forgotten", code, first)
	}

	long := strings.Repeat("ج", wire.MaxRoom)
	for _, c := range []struct {
		room, file string
		want       int
	}{
		{url2.QueryEscape(long + "x"), "f", http.StatusBadRequest},
		{"r", strings.Repeat("f", wire.MaxFile+1), http.StatusBadRequest},
		{url2.QueryEscape(long), strings.Repeat("f", wire.MaxFile), http.StatusSwitchingProtocols},
	} {
		if _, code := dial(t, url, c.room, "s", "a&file="+c.file); code != c.want {
			t.Fatalf("a room of %d bytes and a file of %d got %d, want %d", len(c.room), len(c.file), code, c.want)
		}
	}
}
