"""The caps phase: one fresh relay per case, for every abuse cap."""
from e2e_core import *


def caps_suite():
    """The abuse caps, driven with real nodes rather than the Go handler tests. Each case
    runs a relay of its own, with the cap it checks, on a port of its own."""
    print("\n=== relay caps: a relay of its own for every case ===")

    @contextlib.contextmanager
    def own_relay(extra=None, port=None):
        port = port or free_port()
        p = launch_relay(extra, port)
        until(lambda: listening(port))
        try:
            yield port, f"ws://127.0.0.1:{port}"
        finally:
            p.kill()
            p.wait(timeout=10)

    @case("[R16] only room CREATION is rate limited, joining is free")
    def _():
        with own_relay({"ROOMS_PER_HOUR": "1"}) as (_, url):
            launch(A, room="capA", tag="c1", relay=url)
            until(lambda: connected("c1"), BOOT)
            launch("nodeB", room="capB", tag="c2", relay=url)
            until(lambda: "429" in log("c2"), BOOT)
            ok("the second NEW room was refused", "429" in log("c2"), "ROOMS_PER_HOUR=1 must bite")
            ok("and its log says why, and that it keeps trying", "relay: dial: 429 Too Many Requests: the relay has had too many attempts from your network" in log("c2")
               and nodes["c2"]["proc"].poll() is None, log("c2")[-300:])
            launch("nodeC", room="capA", tag="c3", relay=url)
            until(lambda: connected("c3"), BOOT)
            ok("joining the EXISTING room still works", connected("c3"),
               "a party of eight must not exhaust one person's quota")
            for t in ("c1", "c2", "c3"):
                stop(t)

    @case("[R17] MAX_ROOMS refuses a second room with 503")
    def _():
        with own_relay({"MAX_ROOMS": "1"}) as (_, url):
            launch(A, room="roomOne", tag="m1", relay=url)
            until(lambda: connected("m1"), BOOT)
            launch("nodeB", room="roomTwo", tag="m2", relay=url)
            until(lambda: "503" in log("m2"), BOOT)
            ok("the first room connected", connected("m1"))
            ok("the second room got 503", "503" in log("m2"), "MAX_ROOMS=1 must bite")
            ok("and its log says the relay is full", "relay: dial: 503 Service Unavailable: the relay is full" in log("m2"), log("m2")[-300:])
            for t in ("m1", "m2"):
                stop(t)

    @case("[R18] MAX_CONNS refuses the third connection with 503")
    def _():
        with own_relay({"MAX_CONNS": "2"}) as (_, url):
            for i, t in enumerate(("n1", "n2")):
                launch(NODES[i], room="connroom", tag=t, relay=url)
                until(lambda: connected(t), BOOT)
            launch(NODES[2], room="connroom", tag="n3", relay=url)
            until(lambda: "503" in log("n3"), BOOT)
            ok("the first two connected", connected("n1") and connected("n2"))
            ok("the third got 503", "503" in log("n3"), "MAX_CONNS=2 must bite")
            for t in ("n1", "n2", "n3"):
                stop(t)

    @case("[R19b] a room or hostname can't forge a line in the relay's log")
    def _():
        with own_relay() as (port, _):
            def ws_get(query, headers):
                conn = http.client.HTTPConnection("127.0.0.1", port, timeout=SETTLE)
                conn.request("GET", "/ws?" + query, headers=headers)
                code = conn.getresponse().status
                conn.close()
                return code
            code = ws_get("room=inj%0aFORGED1&hostname=h&id=i&file=f", {"room-secret": "s"})
            ok("a request missing its session is refused", code == 400, f"HTTP {code}")
            code = ws_get("room=inj%0aFORGED2&hostname=evil%0aFORGED3&id=i&session=s&file=f",
                          {"room-secret": "s", "Connection": "Upgrade", "Upgrade": "websocket",
                           "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ=="})
            ok("a member gets in", code == 101, f"HTTP {code}")
            until(lambda: relay_event("left", "injFORGED2", port))
            refused, joined, left = relay_event("refused", "injFORGED1", port), relay_event("joined", "injFORGED2", port), relay_event("left", "injFORGED2", port)
            ok("both requests were logged", refused and joined and left and joined["hostname"] == "evilFORGED3", relay_log(port))
            ok("and every line is JSON, so nothing they sent starts one", not [e for e in relay_events(port) if "unparsed" in e], relay_log(port))
            ok("a connection's lines share one id", joined and left and joined["conn"] and joined["conn"] == left["conn"], relay_log(port))
            ok("another connection has another id", refused and joined and refused["conn"] != joined["conn"], relay_log(port))
            ok("how long it stayed is a number of seconds", left and type(left["seconds"]) is int, relay_log(port))

    @case("[R20] a member that stops answering pings is dropped and the room hears it left")
    def _():
        with own_relay() as (port, url):
            launch(A, room="deafroom", tag="d1", relay=url)
            until(lambda: connected("d1"), BOOT)
            deaf = socket.create_connection(("127.0.0.1", port))
            deaf.sendall((f"GET /ws?room=deafroom&hostname=deaf&id=deaf&session=deaf&file={fingerprint('d1')} HTTP/1.1\r\nHost: 127.0.0.1\r\n"
                          f"Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\n"
                          f"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nroom-secret: {SECRET}\r\n\r\n").encode())
            ok("the deaf client got in", deaf.recv(4096).startswith(b"HTTP/1.1 101"))
            until(lambda: "deaf has joined" in osd("d1"))
            ok(f"{A} was told deaf joined", "deaf has joined" in osd("d1"))
            until(lambda: "deaf has left" in osd("d1"), 60)  # one 30s ping interval, the 10s pong wait and the 10s grace
            ok(f"{A} was told deaf left", "deaf has left" in osd("d1"), "the relay kept a member that never answers pings")
            deaf.close()
            stop("d1")

    run_cases()
