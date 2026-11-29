# party/CLAUDE.md

One watch-party node, start to finish: `Run(ctx, Config)` starts mpv, joins the other
peers, blocks until the party ends and cleans up. Its two callers, `main.go` (flags) and
`gui/main.go` (form, once per party, in-process), are complete programs. Nothing here
parses flags, touches globals or exits. `Run` and `runMesh` need mpv and a network, so
they are tested by `e2e.py` and the GUI recipes, not unit tests.

Security: `runMesh` starts the P2P server, which faces the internet under UPNP, and the
relay client talks to a public relay. The cross-cutting mindset, trust boundary and method
are in `SECURITY.md` (repo root) — read it before changing either.

## Same file, or no party (`fingerprint`)

SHA-256 of the byte size plus eight 1MB samples spread from the first byte to the last:
a renamed or moved copy matches, a 20GB file is instant, a different encode, cut or
release doesn't. An edit that keeps the size and misses every sample slips through,
accepted. A `-file` containing `://` is a URL, fingerprinted by its text, so nothing is
fetched. A joiner that differs gets 409 from the peer it bootstraps off (`/hi`) or from
the relay (against the room creator's) and its party ends, told the party's `About` beside
its own (`NotTheSameFile`). A playlist sends each video's checksum cut to 4 bytes, not its
name, so the joiner names the one that differs from its own list: names outgrow the header
(nginx and Cloudflare cap one at 8KB). Past `wire.MaxVideo` it sends only the opened video.

**`Config.Playlist` loads the file's folder (`media`):** its videos, not its subfolders, in
natural order (`v2` before `v10`), starting on the file. Its identity is the hash of its
fingerprints **in that order**: names may differ and each person can pick a different
entry, but another order is refused like a different file. The invite carries
`-playlist` so a guest can't miss it, and the GUI ticks its box from that. Each player moves on by
itself at the end of an entry; with different orders each went to its own next one and
then followed the other's. Each file costs one `fingerprint`, so a big folder on a slow disk
takes a moment before mpv opens.

## Torrents (`torrent.go`)

`-file` as a magnet link or a local `.torrent` starts a client, waits for the metadata
(the GUI says it is looking) up to `findFor`, 5 minutes: it is tiny, so none by then means
nobody shares it, and the party ends with `errNoPeers`. Then it serves each file it
plays to mpv over HTTP on loopback, at a path with a random token. **Nothing asks to download
but mpv's own range requests**, so only the playing video buffers, what's already played
stays on disk until the party ends, and a slow swarm reaches the party as
`paused-for-cache`, like any stream.

**What plays (`playable`):** its videos, without anything named `sample` or under a tenth of
the largest, in natural order from the first, as a playlist if there's more than one. The
size rule keeps a trailer from playing before the main video, and also drops a short special in a
torrent of long videos. The check mark doesn't matter.

- **Identity is the infohash plus the paths it plays:** a stream's URL has a local port and
  a token. A magnet link and a `.torrent` for the same thing match; a plain copy of the
  file doesn't, since there's nothing to fingerprint until it has downloaded.
- **Torrent names are hostile input**, so a name goes through `flatten` before the log, or
  it could forge a line the GUI reads.
- **Each party downloads to a new `torrent-*` folder** in the user cache or `Config.CacheDir`,
  removed when it ends: one sparse file named `data`, with piece state in memory (`torrentStore`). A crash
  leaves that folder behind. Nothing is seeded after the party.
- **Don't go back to the library's file store.** It memory-maps and never unmaps, so Windows
  couldn't delete a partly downloaded file and a full disk would crash the app. Its piece map
  also panicked if closed while a hasher ran, in a goroutine, killing the GUI. Ours returns
  errors, a full disk stalls the stream, and nothing on disk is named by the torrent.
- **No WebRTC peers** (`DisableWebtorrent`), so a torrent seeded only over WebRTC won't play.
  That code parses hostile input and has panicked on it, which would kill the GUI.
- **No router port is opened** (`NoDefaultPortForwarding`): that would surprise someone who
  only ever saw watchparty ask for one.
- The library's logging is discarded, since log lines here are an API.
- **`publisher.yml` builds releases itself, not through `make`,** so build settings go in
  both. Both strip debug info (`-s -w`), about 30% of a binary. Crash reports keep function
  names and files; debug with a plain `go build`.
- **Releases, `make` and e2e build with `CGO_ENABLED=0`.** With cgo the library compiles a C++ uTP
  library, which would make the Linux binary need libstdc++. `-race` needs cgo, so tests
  pass `-tags disable_libutp`.

## `Run`'s traps

- **`parent` belongs to the caller** (CLI signal context, GUI per-party context). Run
  derives its own `c`, and hands everything `c` and `cancel`, never `parent`.
- The mpv socket name carries `rand.Text()`, so parties started in the same second
  (e2e nodes, two GUIs) never share one.
- **An empty `Relay` means P2P, which means UPNP.** That is why the GUI refuses an
  empty relay in relay mode instead of passing it through. A missing `Secret` or hostname (and in
  relay mode a missing room) is generated.
- mpv's command line: the user's `MpvFlags` first, then the pins, so they beat both
  the flags and `mpv.conf` (`mpv/MPV.md` says why each is pinned).
- **`defer cmd.Cancel()` only after `Start` succeeds:** the default `Cancel` is
  `Process.Kill()`, which nil-panics on a process that never started.
- **mpv's stdout and stderr go to one `lineLog`**, logged as `mpv: …`. It is the only
  place mpv says why it failed ("Failed to recognize file format."). One writer for
  both means exec copies in one goroutine (no lock), and `Wait` finishes the copy before
  `exited` fires. **The reason is kept out of the returned error:** the GUI reads "no
  such file" next to "mpv" as "mpv isn't installed", and mpv's "Cannot open file …: No
  such file or directory" would match it.
- `mpv.Dial` is retried every 50ms until the socket answers or mpv exits.

## Return values: kept apart on purpose

| Outcome | Returns |
|---|---|
| The caller cancelled `parent` (Ctrl-C, GUI Stop or exit) | `nil` |
| **The user quit mpv** | `nil` |
| The relay rejected this node: it stops `c` with the rejection as the cause | that rejection |
| Something else inside cancelled `c` (the mesh's server failing) | `errStopped` |
| The bootstrap peer or the relay plays another file | `*NotTheSameFile`: what differs |
| P2P: the port is taken | that error, naming the port |
| Setup failed (unreadable file, no mpv, UPNP, no LAN IP) | that error |
| P2P bootstrap refuses the secret | `server.ErrWrongSecret` |
| P2P: none of `-addrs` answered | `errNobody` |
| mpv exited before the video was ready | `mpv exited before the video was ready: exit status N`; the reason is in the `mpv:` lines just before |
| mpv's own `Wait` error, nothing cancelled | that error |
| mpv's socket dropped before the video was ready, and mpv didn't exit within `mpvExitGrace` | `errHungUp` |

**The mpv-quit case was a real bug.** Quitting closes mpv's socket first, `watch()`
sees EOF and cancels, and `exec.CommandContext` then kills the already-exiting mpv, so
`Wait` says `signal: killed`: a normal quit looked like a failure (CLI exit 1, a false
GUI "Diagnosis"). The cancel passed to `mpv.New` records `mpvQuit` when `c.Err() ==
nil`, i.e. mpv went away before anything else cancelled. In every other case `c` is
cancelled first and only then does the EOF arrive. An mpv crash also reads as a quit,
accepted: Windows exit codes can't tell them apart anyway.

e2e `[R15b]` quits mpv and requires exit 0 and "has left"; `[R14]` requires exit 0 on
SIGTERM. Nothing asserts a rejected node's exit code: check by hand that a wrong
`-secret` still exits 1.

## `runMesh` (P2P)

- `-local` uses the LAN IP. Otherwise UPNP maps `PublicPort` → `Port` with a 24h lease,
  and upnp itself retries with 0 (permanent) when the router answers
  `ErrOnlyPermanentLease`.
- **A mapping can succeed and the address still be useless:** behind carrier NAT the
  router reports a private address. `upnp.IPClass` decides; don't copy its ranges here.
  The party still starts, as friends on the LAN can join, and logs `unreachable address`.
- **It returns its cleanup instead of deferring it**, so `/bye` → `http.Server.Shutdown`
  → `DeletePortMapping` run when `Run` ends, not when `runMesh` returns. On an error it
  runs the cleanup collected so far, so a half-done setup never leaks a router mapping.
- **It listens before it greets anyone**, so a taken port is the error `Run` returns. Found by
  the serving goroutine it only cancelled `c`: a joiner said nobody answered, a host just
  stopped. A later `Serve` error cancels `c`, harmless at shutdown.
- A failed `-addrs` peer is logged, not fatal, except `ErrDifferentFile` and
  `ErrWrongSecret`, **unless every one failed** (`errNobody`): that joiner would play alone.
- **Given no `-addrs`, it tells mpv `Opened`**, as the relay client does for the key holder:
  this node started the party, so its entry and position are the party's.
- An `EvictAfter` of zero (the GUI) means `DefaultEvictAfter`.
- **`upnpLogger` flattens control characters:** its values come from whatever answers
  SSDP on the LAN, and a newline in one would start a new line for the GUI to read.
- **The `http.Server` sets `ReadHeaderTimeout`/`IdleTimeout`/`MaxHeaderBytes`** like the
  relay: UPNP makes it internet-reachable and `Guard` runs only after the headers, so
  Go's no-timeout default is free slowloris. No `ReadTimeout`: bodies are tiny and capped
  at 64KB, and `/event` can block briefly draining into mpv.

## `ws.go`: the relay client

- `dial` puts room, hostname, id, session and file in the query, and the secret and create
  key in **headers** (`room-secret`, `create-key`), since proxies log query strings. A
  trailing slash on the address is trimmed, so a pasted `wss://host/` still works.
- How the node reacts to each relay status:

  | Status | Relay meaning | Node |
  |---|---|---|
  | 400 | missing room or hostname | gives up (`errRejected`) |
  | 101 + `room-waiting` | held: remembered room, no key | logs the "not open yet" line, reads until the close: 4001 dials again at once, 4002 gives up ("did not open") |
  | 401 | room not open or remembered, no create key sent | retries: "room X is not open yet, waiting for someone with -createKey". Gives up (`errRejected`) if `Run` generated the room, since no host is coming, and after 30 minutes of 401s since the last connection (`r.wait`, "did not open within"), since a fake invite would wait forever |
  | 403 | wrong secret or create key | gives up: `Run` returns `rejected by relay: …`, printed once. A wrong secret never becomes right, and retrying burns the relay's rate limit |
  | 409 | not the room creator's file | gives up, `errRejected` wrapping `server.DifferentFile` with the room's `room-video` |
  | 429, 503 | rate limit, caps | retries; the dial line starts with the status and says which, for the GUI |
  | other | | retries |

- **`Connect` is the supervisor**: dial, `set(conn)`, block in `read`, redial on error.
  Backoff doubles 1s → 30s and resets after a good dial; the 1s is `r.retry` so tests
  use 1ms.
- **`Broadcast` is the only writer for the whole party, across reconnects.** One per
  connection would leave two goroutines reading `outgoing` during a redial, stealing
  frames. It copies the conn pointer under `r.mu` and **writes without the lock**, or
  `set()` would wedge behind a stalled 10s write. With no conn it drops the event.
- **A drop is told to mpv** (`tell`, like `Opened`): `Lost` when the read fails, and `Back`
  once it is in the room again, so it tells the party where it is. Not `Back` when the
  redial opened the room: nobody is there to tell, and it answers the others.
- **`session`** is one `rand.Text()` per `Run`: the relay swaps a reconnecting member in
  silently instead of announcing a second join. A new GUI party is a new member.
- **The party's end says goodbye** (`StatusNormalClosure`, from `Connect`), or the relay holds
  the member for its grace before telling the room. `read` reads with
  `context.WithoutCancel(c)`: on `c`, the library closes the conn before the goodbye goes out.
- **`Run` returns only once the relay answered that goodbye** (`joinRelay`'s `gone`), so it has
  read everything sent before it. A party started at once (Continue) otherwise met this one
  still in the room and took its last frame, still on its way, as the party's state. Up to the
  library's close timeouts (5s to write, 5s for the answer) on a stalled link.

## Goroutine lifetime

Every goroutine a party starts ends with `c`. `outgoing` and `incoming` are **never
closed**: their writers (`watch`, `read`, server handlers, `notify`) can outlive the
readers, and a send on a closed channel panics. A GUI that ran three parties is back to
its baseline goroutine count.
