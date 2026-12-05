# CLAUDE.md

Peer-to-peer mpv sync. This file is always loaded: the overview, how we work, and every
rule or contract that spans packages.

## Where knowledge lives

| What | Where |
|---|---|
| A package's rules and traps | `<pkg>/CLAUDE.md`, loaded when you work in that package |
| How mpv really behaves; why each mpv flag is pinned | `mpv/MPV.md`. Read it before touching anything that reacts to mpv's events; what mpv orders, and the script route, in `mpv/ORDER.md` (`mpv/probe/` re-runs it) |
| The GUI's look | `gui/DESIGN.md`. Read it before any visual change |
| Writing and running `e2e.py` cases | `E2E.md` |
| Why something is the way it is | the commit that did it: `git log -S'<identifier>'`, `git log -L`, `git log -- <file>`. Bodies hold the incident, the rejected alternatives and what was tested |

## Commands

```sh
make -j                                    # cli, gui and relay for this machine, into .bin/
make -j gui linux                          # components × OSes: any of cli gui relay, linux darwin windows
make -j test                               # unit tests (-race) and e2e.py together, ~60s
go test -race -short -count=30 -cpu=1,4,16 ./...  # stress a changed test; -short skips seed sweeps
go mod tidy                                # run it yourself; CI only does go mod download
make e2e E2E="--mode gui"                  # e2e.py in docker; python e2e_windows.py on Windows
CREATE_KEY=k ./relay                       # :8080, then -relay ws://host:8080 -room r -secret s [-createKey k]
```

CI: `pr.yml` builds; unit, a new `SIM_SEED`, a `-short` stress; a job per e2e phase under `--jitter`; Windows.

## Architecture

`party.Run` is one node from start to finish. The CLI (`main.go`, flags → `Config`)
and the GUI (`gui/`, form → `Config`, in-process) both call it. It wires:

- **A transport:** the P2P HTTP mesh (`server/`, LAN IP or UPNP), or a websocket
  relay (`-relay`, client `party/ws.go`, server `relay/`) for people behind carrier NAT. Both require the party's secret on every request.
- **`mpv/`:** the JSON IPC client over a unix socket or Windows named pipe.
- **Two channels:** `outgoing` (mpv → transport), `incoming` (transport → mpv): raw mpv JSON, never parsed.

**No master, but a stop has a leader:** anyone pauses and resumes; while paused only the node whose
own pause, seek, move or speed (also while playing) the party holds seeks, moves or sets the speed for it (`led`); any other
stop (a join, a leave, a file's end, buffering) is led by its first seek. Another's seek, move or speed stays on its screen until a resume, from the resumer's screen (another file: the party stops there).
Only the node that generates an event broadcasts it, with its `stamp`: the newer wins, of two at
once the safer. A peer's change reaches mpv as one set to the script, whose ack is compared with it; `seen` drops mpv's first reply to an observe.

**Playback is never synced, only paused.** Only `pause`, `time-pos` (while paused), the
playlist entry and the speed go over the wire, besides what is only shown: a stalled stream's seconds ready, for people to judge, and chat and reactions (`mpv/chat.go`, `react.go`), never logged nor stored: `Config.Heard` hands them to the GUI. Anything that would put nodes out of step (a seek or a speed change while
playing, running out of cache, a mid-party join, a member leaving, a new playlist entry, a
node that missed something, even while it had lost the relay) pauses the whole party, and someone resumes it by hand. Every pause carries where it stopped. **Same file,
or no party:** a joiner whose fingerprint differs is refused with 409, unless the creator passed `-anyFile` (the invite carries it; everyone sends one constant). `-playlist` loads the file's folder.

## Contracts between packages

- **Log lines are an API.** Change one and update every reader in the same commit:

  | Printed by | Line | Read by |
  |---|---|---|
  | party | `your address to share is <invite>` | GUI invite box and status (a relay party is in once connected), `gui/store.go` (real room and secret), e2e |
  | party | `checking <i> of <n>: <file name as JSON>`, `asking the router for a port`, `mpv is up, loading the video`, `init done`, `unreachable address: …`, `torrent: finding peers`, `torrent: found …`, `torrent: <n> peers, <speed>` (`1 peer`) | GUI status, e2e |
  | party | `file fingerprint: <hex>`; `stopped at: <seconds>[ in <file name as JSON>]` or `finished: …` once mpv exits | e2e; `gui/store.go` (where Continue starts) |
  | party/ws.go | `relay: connected`, `relay: dial: …` (`… is not open yet …` inside it, or `429 `/`503 ` at its start), `relay: disconnected` | GUI "You're in", reconnecting, "waiting for the host" and a busy relay, e2e |
  | party (`Run`'s error, not a line) | `rejected by relay`, plus `not the same file`, `did not open` or `-createKey` | GUI diagnosis |
  | mpv | `do: sent request: {"command":["show-text",<text>,…` | GUI feed (it moves `from A to B, by X`, `…: video changed` and `synced by X` to the file they're about), `gui/store.go`, e2e `osd()` |
  | mpv | `Watch: broadcasted event: <raw mpv JSON, with `stamp`, `paused`, `at` and in a playlist `entry`>` | GUI feed (your own pause/resume), e2e |
  | mpv | `now playing: <file name as JSON>`; `buffering: <n>%`, `buffering: done`, `buffered ahead: <n>[ for <member>]`, `member joined\|here\|left: <member>` (`{"id","name"}`) | GUI feed, status and members, `gui/store.go` (the first and member), e2e |
  | mpv | `sent again, as <host> missed something: …` | e2e |
  | server | `skipped event from`, `refused <host>`, `does not exists`, `the party refused your secret` | e2e |

- **Notice texts** "X has joined", "connected to X", "X has left" (P2P "dropped …") are sent by `server/` and
  `relay/` with the member's `From`, read only by `mpv` (a leave pauses, and frees the stop it led; each about
  its sender logs a member line), from its constants; e2e's `known()` spells them again. Change all or none.
- **The relay protocol is `relay/wire`**, imported by both `relay/main.go` and `party/ws.go`:
  the envelope `{"hostname", "from", "event": <raw mpv JSON>}`, path, query, headers, close codes.
  It imports nothing that would grow the relay image; importing `party` would pull upnp and server.
- **`party.Run` runs many times in one GUI process:** no globals, no leftover goroutines.

## Concurrency invariants (each caused a real bug; the package docs name where)

- Never hold a lock across a blocking call that needs the same lock to finish.
- Hold the adopted state and a seek's mark before the IPC call, or the script's ack can beat them.
- Exactly one relay write pump per party, spanning reconnects.
- Synthetic notices use a non-blocking send (`Server.notify`).
- `Shutdown` uses `context.WithoutCancel`; the party context is already cancelled.
- Every per-party goroutine selects on the party context. Channels are never closed.
- Never `panic`, `log.Fatal` or `os.Exit` outside `main.go`: they skip `Run`'s defers and kill the GUI.
- A node's sync state belongs to `mpv`'s loop, one input at a time; no outcome hangs on which ready `select` case fires (`party.outcome` decides from facts).
- `defer cmd.Cancel()` only after `cmd.Start()` succeeds.
- `bytes.Clone` anything from `scanner.Bytes()` before another goroutine sees it.

## Conventions

- **Test a rule at the lowest layer that proves it, and only there:** one node's decisions
  through `mpv`'s driver, what nodes must agree on in the simulator (every order a seed
  picks), each seam with real mpv, a transport or the window once in `e2e.py`. A test drives
  edges, never private fields; e2e checks only end states the protocol guarantees.
- Every Go test calls `t.Parallel()` (but `TestLimiterDoesNotAllocatePerIP`: `AllocsPerRun`)
  and finishes in milliseconds. A delay the code owns is a struct field the test shortens,
  never a package `var`. Prove an absence with an ordering (a marker sent after), not a timeout.
- A behaviour change lands with its tests in the same commit. Prove a test catches the bug:
  reintroduce it, watch it fail, restore, watch it pass. When a check fails, suspect the
  check first. A flake's fix names the seed that found it (`SIM_SEED`, `--jitter`).

### Docs

- **A doc holds only what the code can't say:** a rule with one sentence of why, a trap
  that looks like a simplification, a fact about mpv, browsers or an OS, a contract, or
  a recipe to verify. Never what a function does, inventories, or history: the incident
  goes in the commit body, where the next session will look for it.
- **Each fact lives in one place**, cross-package here, the rest in its package's doc.
- **Update a doc only when a change makes something in it wrong.** Budget: this file ≤150 lines,
  `mpv/MPV.md` ≤300, `mpv/CLAUDE.md` ≤210, others ≤200. Trim first; raise one only to keep what matters.

## How we work

### Git and releases

- **Never commit on `master`.** Branch first, and check `git status -sb` before
  committing: the user switches branches between requests.
- **Commit each change as soon as it is verified**, without asking, one logical change
  per commit. Subject: `area: what changed and why it matters`. Body: the reasoning,
  the alternatives rejected, what was tested and what wasn't. Push, open PRs and tag
  only when asked; a PR says what was tested and what wasn't.
- **Merge normally** (`gh pr merge N --merge`; rebase is not a convention), never force-push;
  delete merged branches with `git branch -D`.
- **Release:** `git tag vX.Y.Z <sha> && git push origin vX.Y.Z` on the last merged commit.
  Verify by its files, not the Actions status: all 11 assets uploaded, and the Linux GUI on
  Xvfb opens, a tab click works and Settings' About shows the tag (`gui/CLAUDE.md`).

### Approach

- Find the root cause before fixing; look at the actual environment (`XDG_CURRENT_DESKTOP`,
  how a browser is installed, `busctl introspect`) before guessing.
- Prefer a standard API over hard-coding tools (the XDG portal, not zenity). Add a
  dependency only when the alternative isn't a few lines; keep direct ones on their latest.
- **Visual taste is the user's call.** Render options side by side and apply only the
  pick (`gui/DESIGN.md`). Screenshots at the real 560×940 window size.
- **Change only what was asked, the simplest way that works.** A reverted change stays reverted.
  Asked to review, judge what was asked; anything beyond it is a suggestion, never a weak point.
- Keep the product's theme (forest palette, mushrooms, turtles, the cat Fosdo2)
  neutral in docs and commits: never tie it to a person.

### Verifying without touching the user's machine

- `make e2e` runs in a container, Windows code only in CI; say what wasn't verified. By hand:
  `./relay` on a high port, mpv `--vo=null --ao=null`, GUIs on Xvfb by `xdotool` (`gui/CLAUDE.md`).
- Isolate a run by hand in a `mktemp -d` folder: `XDG_*` and `HOME` inside it, `PATH` with only
  `mpv` and a no-op `xdg-open`, `DBUS_SESSION_BUS_ADDRESS` at a dead path (godbus finds the
  desktop's bus by itself). Never pop UI on the user's screen; they click through a built binary.
- Clean up by literal path and saved PID, or `pkill -x` for names of ≤15 characters; **never
  `pkill -f`**, it kills its own shell.
