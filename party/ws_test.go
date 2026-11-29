package party

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/mhashemm/watchparty/mpv"
	"github.com/mhashemm/watchparty/relay/wire"
	"github.com/mhashemm/watchparty/server"
)

// stub serves /ws with handle and returns the ws:// address a relayConn dials.
func stub(t *testing.T, handle func(n int, w http.ResponseWriter, r *http.Request)) string {
	t.Helper()
	n := atomic.Int32{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handle(int(n.Add(1)), w, r)
	}))
	t.Cleanup(s.Close)
	return "ws" + strings.TrimPrefix(s.URL, "http")
}

func accept(t *testing.T, w http.ResponseWriter, r *http.Request) *websocket.Conn {
	t.Helper()
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		t.Error(err)
		return nil
	}
	return conn
}

func newRelayConn(addr string, incoming chan mpv.IncomingMessage) *relayConn {
	if incoming == nil {
		// a test that doesn't read it still drops connections, and Connect tells mpv
		incoming = make(chan mpv.IncomingMessage, 16)
	}
	return &relayConn{addr: addr, room: "room", secret: "secret", hostname: "me", id: "i1", session: "s1", incoming: incoming, retry: time.Millisecond, wait: time.Hour, up: make(chan struct{}, 1)}
}

func waitDone(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal(what)
	}
}

// A wrong secret never becomes right, and retrying it only burns the relay's rate
// limiter, so 403 and 400 must end the party instead of looping. So must 409: the
// room plays another file, and this one never becomes it.
func TestRejectionEndsTheParty(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusForbidden, http.StatusBadRequest, http.StatusConflict} {
		addr := stub(t, func(_ int, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
		r := newRelayConn(addr, nil)

		_, err := r.dial(context.Background())
		if !errors.Is(err, errRejected) {
			t.Fatalf("%d: got %v, want errRejected", status, err)
		}

		c, cancel := context.WithCancelCause(context.Background())
		returned := make(chan struct{})
		go func() {
			r.Connect(c, cancel)
			close(returned)
		}()
		waitDone(t, returned, "Connect kept retrying a rejection")
		if c.Err() == nil {
			t.Fatalf("%d: Connect gave up without ending the party", status)
		}
	}
}

// A 409 stops the party with what the room plays as the cause, for Run to set beside this
// node's video, and every dial says what this node plays, in case it opens the room.
func TestRefusalForTheFileKeepsWhatTheRoomPlays(t *testing.T) {
	t.Parallel()
	sent := make(chan string, 1)
	addr := stub(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		sent <- r.Header.Get(wire.VideoHeader)
		w.Header().Set(wire.VideoHeader, "described")
		w.WriteHeader(http.StatusConflict)
	})
	r := newRelayConn(addr, nil)
	r.video = "mine"
	c, cancel := context.WithCancelCause(context.Background())
	r.Connect(c, cancel)
	if got := <-sent; got != "mine" {
		t.Fatalf("the dial said %q", got)
	}
	var refusal *server.DifferentFile
	if !errors.As(context.Cause(c), &refusal) || refusal.Video != "described" {
		t.Fatalf("stopped with %v", context.Cause(c))
	}
}

// 401 is a guest who arrived before the host opened the room. They must wait, not
// exit, and get in once the room exists.
func TestNotOpenYetKeepsRetrying(t *testing.T) {
	t.Parallel()
	joined := make(chan struct{})
	addr := stub(t, func(n int, w http.ResponseWriter, r *http.Request) {
		if n == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		conn := accept(t, w, r)
		close(joined)
		conn.Read(r.Context())
	})
	r := newRelayConn(addr, nil)
	c, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go r.Connect(c, cancel)

	waitDone(t, joined, "never redialled after 401")
	if c.Err() != nil {
		t.Fatal("401 ended the party")
	}
}

// A rate limit and a full relay both pass, so the node keeps trying, and its log says
// which it is: the GUI showed either as a lost connection.
func TestABusyRelayIsRetriedAndNamed(t *testing.T) {
	t.Parallel()
	for status, want := range map[int]string{
		http.StatusTooManyRequests:    "429 Too Many Requests: the relay has had too many attempts",
		http.StatusServiceUnavailable: "503 Service Unavailable: the relay is full",
	} {
		joined := make(chan struct{})
		addr := stub(t, func(n int, w http.ResponseWriter, r *http.Request) {
			if n == 1 {
				w.WriteHeader(status)
				return
			}
			conn := accept(t, w, r)
			close(joined)
			conn.Read(r.Context())
		})
		r := newRelayConn(addr, nil)
		if _, _, err := r.dialOnce(context.Background()); err == nil || errors.Is(err, errRejected) || !strings.HasPrefix(err.Error(), want) {
			t.Fatalf("%d: got %v, want a retryable error starting %q", status, err, want)
		}
		c, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		go r.Connect(c, cancel)
		waitDone(t, joined, "never redialled a busy relay")
	}
}

// Nobody opening the room (a fake invite, a host who never comes) must not keep the
// node waiting forever. The wait counts from the first 401, and a connection resets it.
func TestNotOpenGivesUpAfterAWhile(t *testing.T) {
	t.Parallel()
	const wait = 50 * time.Millisecond
	var connected atomic.Int64
	addr := stub(t, func(n int, w http.ResponseWriter, r *http.Request) {
		if n != 2 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// outlast the wait the first 401 started, so only a reset keeps the node going
		time.Sleep(2 * wait)
		conn := accept(t, w, r)
		connected.Store(time.Now().UnixNano())
		conn.Close(websocket.StatusGoingAway, "relay restarting")
	})
	r := newRelayConn(addr, nil)
	r.wait = wait

	c, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	returned := make(chan struct{})
	go func() {
		r.Connect(c, cancel)
		close(returned)
	}()
	waitDone(t, returned, "Connect kept waiting for a room that never opened")
	if c.Err() == nil {
		t.Fatal("Connect gave up without ending the party")
	}
	if connected.Load() == 0 {
		t.Fatal("gave up before the room ever opened")
	}
	if waited := time.Since(time.Unix(0, connected.Load())); waited < wait {
		t.Fatalf("gave up %s after the connection, before its own %s of 401s", waited, wait)
	}
}

// A generated room is known to nobody else, so no host is coming to open it: waiting
// would look like a working party that no one can ever join.
func TestOpeningARoomWithoutTheKeyEndsTheParty(t *testing.T) {
	t.Parallel()
	addr := stub(t, func(_ int, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	r := newRelayConn(addr, nil)
	r.creating = true

	_, err := r.dial(context.Background())
	if !errors.Is(err, errRejected) || !strings.Contains(err.Error(), "-createKey") {
		t.Fatalf("got %v, want errRejected naming -createKey", err)
	}

	c, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	returned := make(chan struct{})
	go func() {
		r.Connect(c, cancel)
		close(returned)
	}()
	waitDone(t, returned, "Connect kept retrying a room nobody else can open")
	if c.Err() == nil {
		t.Fatal("Connect gave up without ending the party")
	}
}

// After a dropped connection the node redials with the same session, which is
// what lets the relay swap it in silently, and frames from both connections
// reach mpv. The secret travels in a header, never the query string. Its id does,
// so the relay's notice that it left names it, whatever its name.
func TestReconnectKeepsSessionAndDeliversFrames(t *testing.T) {
	t.Parallel()
	sessions := make(chan string, 2)
	addr := stub(t, func(n int, w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(wire.SecretHeader) != "secret" || r.URL.Query().Has("secret") {
			t.Errorf("secret sent as %q, query %q", r.Header.Get(wire.SecretHeader), r.URL.RawQuery)
		}
		sessions <- r.URL.Query().Get("session")
		if id := r.URL.Query().Get(wire.IDParam); id != "i1" {
			t.Errorf("dialed with id %q, want i1, the From of its frames", id)
		}
		conn := accept(t, w, r)
		frame := `{"hostname":"peer","from":"p1","event":{"event":"property-change","name":"pause","data":"yes"}}`
		conn.Write(r.Context(), websocket.MessageText, []byte(frame))
		if n == 1 {
			conn.CloseNow()
			return
		}
		conn.Read(r.Context())
	})
	incoming := make(chan mpv.IncomingMessage, 2)
	r := newRelayConn(addr, incoming)
	c, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go r.Connect(c, cancel)

	for i := 0; i < 2; {
		select {
		case m := <-incoming:
			if m.Lost || m.Back {
				continue
			}
			i++
			e := mpv.Event{}
			if err := json.Unmarshal(m.Event, &e); err != nil || m.HostName != "peer" || m.From != "p1" || e.Name != "pause" {
				t.Fatalf("frame %d arrived as %+v (%v)", i, m, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("frame %d never reached incoming", i)
		}
	}
	if a, b := <-sessions, <-sessions; a != "s1" || b != "s1" {
		t.Fatalf("sessions %q, %q, want s1 twice", a, b)
	}
	if c.Err() != nil {
		t.Fatal("a dropped connection ended the party")
	}
}

// While the connection is down this node's events are dropped and the party's never
// arrive, so mpv hears that it is lost, to stop, and that it is back, to join again:
// in that order, around nothing else, and with the frames of the new connection after.
func TestADropIsToldToMpvAndSoIsTheReturn(t *testing.T) {
	t.Parallel()
	addr := stub(t, func(n int, w http.ResponseWriter, r *http.Request) {
		conn := accept(t, w, r)
		if n == 1 {
			conn.CloseNow()
			return
		}
		conn.Write(r.Context(), websocket.MessageText, []byte(`{"hostname":"peer","event":{"name":"joined"}}`))
		conn.Read(r.Context())
	})
	incoming := make(chan mpv.IncomingMessage, 4)
	r := newRelayConn(addr, incoming)
	c, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go r.Connect(c, cancel)

	for i, want := range []mpv.IncomingMessage{{Lost: true}, {Back: true}, {HostName: "peer"}} {
		select {
		case m := <-incoming:
			if m.Lost != want.Lost || m.Back != want.Back || m.Opened || m.HostName != want.HostName {
				t.Fatalf("message %d was %+v, want %+v", i, m, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("message %d never reached mpv", i)
		}
	}
}

// The party's end says goodbye, so the relay tells the room at once: a connection that
// just dies is given time to come back.
func TestThePartysEndSaysGoodbye(t *testing.T) {
	t.Parallel()
	closed := make(chan websocket.StatusCode, 1)
	addr := stub(t, func(n int, w http.ResponseWriter, r *http.Request) {
		conn := accept(t, w, r)
		_, _, err := conn.Read(context.Background())
		closed <- websocket.CloseStatus(err)
	})
	r := newRelayConn(addr, nil)
	c, cancel := context.WithCancelCause(context.Background())
	done := make(chan struct{})
	go func() { r.Connect(c, cancel); close(done) }()
	select {
	case <-r.up:
	case <-time.After(5 * time.Second):
		t.Fatal("never connected")
	}
	cancel(nil)
	select {
	case got := <-closed:
		if got != websocket.StatusNormalClosure {
			t.Fatalf("the relay saw %v, want a goodbye", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the relay never saw the connection end")
	}
	waitDone(t, done, "Connect never returned")
}

// The node that opens the room again after the relay restarted has no party to rejoin:
// it is the one the others' joins are answered by, so it hears Opened and no Back.
func TestTheOneWhoReopensTheRoomDoesNotRejoin(t *testing.T) {
	t.Parallel()
	addr := stub(t, func(n int, w http.ResponseWriter, r *http.Request) {
		w.Header().Set(wire.OpenedHeader, "yes")
		conn := accept(t, w, r)
		if n == 1 {
			conn.CloseNow()
			return
		}
		conn.Write(r.Context(), websocket.MessageText, []byte(`{"hostname":"peer","event":{"name":"joined"}}`))
		conn.Read(r.Context())
	})
	incoming := make(chan mpv.IncomingMessage, 4)
	r := newRelayConn(addr, incoming)
	c, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go r.Connect(c, cancel)

	for i, want := range []mpv.IncomingMessage{{Opened: true}, {Lost: true}, {Opened: true}, {HostName: "peer"}} {
		select {
		case m := <-incoming:
			if m.Lost != want.Lost || m.Back || m.Opened != want.Opened || m.HostName != want.HostName {
				t.Fatalf("message %d was %+v, want %+v", i, m, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("message %d never reached mpv", i)
		}
	}
}

// Broadcast wraps each raw mpv event in the envelope the relay forwards, and stops
// when the party does.
func TestBroadcastSendsEnvelopeAndStopsWithTheParty(t *testing.T) {
	t.Parallel()
	got := make(chan []byte, 1)
	addr := stub(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		conn := accept(t, w, r)
		_, b, err := conn.Read(r.Context())
		if err == nil {
			got <- b
		}
		conn.Read(r.Context())
	})
	r := newRelayConn(addr, nil)
	conn, err := r.dial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	r.set(conn)

	c, cancel := context.WithCancelCause(context.Background())
	outgoing := make(chan []byte, 1)
	returned := make(chan struct{})
	go func() {
		r.Broadcast(c, outgoing)
		close(returned)
	}()
	event := `{"event":"property-change","name":"pause","data":"no"}`
	outgoing <- []byte(event)

	select {
	case b := <-got:
		want := `{"hostname":"me","from":"i1","event":` + event + `}`
		if string(b) != want {
			t.Fatalf("sent %s, want %s", b, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("event never reached the relay")
	}

	cancel(nil)
	waitDone(t, returned, "Broadcast outlived the party")
}

// mpv can load before the first dial returns, and what it says then must not be lost:
// a dropped "joined" leaves the joiner at 0 with the party playing on. The dial is held
// long enough for a Broadcast that doesn't wait to have taken the event and dropped it.
func TestEventsBeforeTheFirstConnectionAreHeld(t *testing.T) {
	t.Parallel()
	got := make(chan []byte, 1)
	addr := stub(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		conn := accept(t, w, r)
		_, b, err := conn.Read(r.Context())
		if err == nil {
			got <- b
		}
		conn.Read(r.Context())
	})
	r := newRelayConn(addr, nil)
	c, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	outgoing := make(chan []byte, 1)
	outgoing <- []byte(`{"name":"joined"}`)
	go r.Broadcast(c, outgoing)
	go r.Connect(c, cancel)

	select {
	case b := <-got:
		if want := `{"hostname":"me","from":"i1","event":{"name":"joined"}}`; string(b) != want {
			t.Fatalf("sent %s, want %s", b, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the event sent before the connection was lost")
	}
}

// An invite pasted as wss://host/ must not dial //ws, which the relay's mux
// redirects instead of upgrading.
func TestTrailingSlashOnRelayAddress(t *testing.T) {
	t.Parallel()
	addr := stub(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != wire.Path {
			http.NotFound(w, r)
			return
		}
		conn := accept(t, w, r)
		conn.Read(r.Context())
	})
	conn, err := newRelayConn(addr+"/", nil).dial(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	conn.CloseNow()
}

// The relay tells the node that opened the room, and mpv hears it before any frame from
// that connection, so it answers whoever joins with its position.
func TestOpenedReachesMpvFirst(t *testing.T) {
	t.Parallel()
	addr := stub(t, func(n int, w http.ResponseWriter, r *http.Request) {
		if n == 1 {
			w.Header().Set(wire.OpenedHeader, "yes")
		}
		conn := accept(t, w, r)
		conn.Write(r.Context(), websocket.MessageText, []byte(`{"hostname":"a","event":{"name":"joined"}}`))
		if n == 1 {
			conn.Close(websocket.StatusGoingAway, "relay restarting")
			return
		}
		conn.Read(r.Context())
	})
	incoming := make(chan mpv.IncomingMessage, 8)
	r := newRelayConn(addr, incoming)
	c, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go r.Connect(c, cancel)

	var got []string
	for len(got) < 3 {
		select {
		case m := <-incoming:
			switch {
			case m.Opened:
				got = append(got, "opened")
			case !m.Lost && !m.Back:
				got = append(got, m.HostName)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("got only %v", got)
		}
	}
	if want := []string{"opened", "a", "a"}; strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("got %v, want %v: opened first, and only for the connection that opened the room", got, want)
	}
}

// A keyless member of a room the relay remembers is held, not refused: it joins as soon
// as the relay says a key holder opened the room, and gives up when the relay says the
// room didn't open.
func TestHeldUntilTheRoomOpens(t *testing.T) {
	t.Parallel()
	joined := make(chan struct{})
	addr := stub(t, func(n int, w http.ResponseWriter, r *http.Request) {
		if n == 1 {
			w.Header().Set(wire.WaitingHeader, "yes")
			accept(t, w, r).Close(wire.StatusRoomOpen, "room open")
			return
		}
		conn := accept(t, w, r)
		close(joined)
		conn.Read(r.Context())
	})
	r := newRelayConn(addr, nil)
	c, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go r.Connect(c, cancel)
	waitDone(t, joined, "never joined once the room opened")

	addr = stub(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		w.Header().Set(wire.WaitingHeader, "yes")
		accept(t, w, r).Close(wire.StatusNotOpened, "room did not open")
	})
	r = newRelayConn(addr, nil)
	_, err := r.dial(context.Background())
	if !errors.Is(err, errRejected) || !strings.Contains(err.Error(), "did not open") {
		t.Fatalf("got %v, want errRejected saying the room did not open", err)
	}
}

// A frame this node can't read is logged without its bytes: it may hold a chat message, and
// the log goes to stderr, which a desktop can keep on disk. The frame after it is read, so
// the line was written by then.
func TestAnUnreadableFrameIsNotQuotedInTheLog(t *testing.T) {
	t.Parallel()
	const secret = "chat-in-a-broken-frame-4f1a"
	logged.watch(secret, "relay: unmarshal")
	addr := stub(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		conn := accept(t, w, r)
		conn.Write(r.Context(), websocket.MessageText, []byte(`{"hostname":"peer","from":"p1","event":{"name":"chat","data":"`+secret+`"}`))
		conn.Write(r.Context(), websocket.MessageText, []byte(`{"hostname":"peer","from":"p1","event":{"name":"after"}}`))
		conn.Read(r.Context())
	})
	incoming := make(chan mpv.IncomingMessage, 4)
	c, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go newRelayConn(addr, incoming).Connect(c, cancel)
	for {
		select {
		case m := <-incoming:
			if m.Lost || m.Back {
				continue
			}
			if !logged.saw("relay: unmarshal") {
				t.Fatal("the broken frame was never logged")
			}
			if logged.saw(secret) {
				t.Fatal("the log quotes the broken frame")
			}
			return
		case <-time.After(5 * time.Second):
			t.Fatal("the frame after the broken one never arrived")
		}
	}
}

// logged is everything the package's tests logged, kept only as whether it held a text.
var logged = &logSpy{seen: map[string]bool{}}

func TestMain(m *testing.M) {
	log.SetOutput(io.MultiWriter(os.Stderr, logged))
	os.Exit(m.Run())
}

// logSpy remembers which of the texts it watches for were written.
type logSpy struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (l *logSpy) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for text := range l.seen {
		if bytes.Contains(p, []byte(text)) {
			l.seen[text] = true
		}
	}
	return len(p), nil
}

func (l *logSpy) watch(texts ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, text := range texts {
		l.seen[text] = false
	}
}

func (l *logSpy) saw(text string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seen[text]
}

// A party is over only once the relay has read its goodbye, and so everything it sent before
// it: Continue opens the same room again at once, and a last frame still on its way reached
// the new session as the party's state, from a member the relay hadn't yet heard leave. This
// relay is slow to read, as a congested link is, and answers the goodbye only once it reads
// it, so the party can't be over before then. In the second case the room still talks and
// nobody takes it any more, as once the party's mpv is gone: the read gives up first.
func TestThePartyEndsOnlyOnceTheRelayHeardItsGoodbye(t *testing.T) {
	t.Parallel()
	for name, talking := range map[string]bool{"a quiet room": false, "a room still talking": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reads := make(chan time.Time, 1)
			heard := make(chan websocket.StatusCode, 1)
			addr := stub(t, func(_ int, w http.ResponseWriter, r *http.Request) {
				conn := accept(t, w, r)
				if talking {
					conn.Write(context.Background(), websocket.MessageText, []byte(`{"hostname":"them","from":"i2","event":{}}`))
				}
				reads <- time.Now().Add(50 * time.Millisecond)
				time.Sleep(50 * time.Millisecond)
				for {
					if _, _, err := conn.Read(context.Background()); err != nil {
						heard <- websocket.CloseStatus(err)
						return
					}
				}
			})
			connected := "relay: connected to " + addr + " "
			logged.watch(connected)
			c, stop := context.WithCancelCause(context.Background())
			cfg := Config{Relay: addr, Room: "room", Secret: "secret", Hostname: "me"}
			gone := joinRelay(c, stop, &cfg, make(chan mpv.IncomingMessage), make(chan []byte), "file", "")
			for end := time.Now().Add(5 * time.Second); !logged.saw(connected); time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("never connected")
				}
			}
			stop(nil)
			gone()
			over := time.Now()
			if at := <-reads; over.Before(at) {
				t.Fatalf("the party was over %s before the relay read anything", at.Sub(over))
			}
			select {
			case got := <-heard:
				if got != websocket.StatusNormalClosure {
					t.Fatalf("the relay heard %v, want a goodbye", got)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the relay never heard the connection end")
			}
		})
	}
}
