# E2E.md

Notes for working on the e2e suite. `e2e.py` runs it, and its docstring says what each
phase covers; each phase's cases are `e2e_<phase>.py`, and what they share (settings,
helpers, the case runner) is `e2e_core.py`. This file has the rules for writing and running
cases.

- **A phase takes the core with `from e2e_core import *`**, which copies each name once, at
  import. A phase that sets a core global sets it on the module (`e2e_core.BUS = …`), or
  the core's helpers never see it. Needs `mpv`, `ffmpeg`, `dbus-daemon`, for `gui` and
`upnp` also `Xvfb`, `xdotool`, `xclip` and Gio's headers, and a `-local`-reachable interface.

## Phases

The six phases run at once as copies of the script, `--port-base` + 20 apart, which works
because relay-mode nodes open no ports; they share binaries the parent builds once
(`--bin`). CI runs each phase as a job of its own. The slowest phase sets the total, so a new slow case
goes in whichever phase is shortest. `caps` can't go below about 55s: `[R20]` waits out the
real 30s ping, the 10s pong timeout and the 10s grace.

- **`p2p`** nodes run with `-evictAfter 1ms` so strike cases don't wait; `[13b]` runs
  one on the 5-minute default.
- **`relay`**: every case ends nodes with a signal except `[R15b]`, which quits mpv.
  Keep it: the mpv-quit bug passed every other case.
- **`gui`**: each GUI gets its own HOME, XDG folders, TMPDIR and a `PATH` with only
  `mpv` and a failing `xdg-open`, and its window on the phase's Xvfb. It is built with
  `-tags e2e` (and cgo, which the other binaries go without), which adds `gui/e2e.go`'s
  control socket: its address is in the file `WATCHPARTY_E2E` names, so a GUI restarted
  by self-update is found by `attach()` too.
  - **Every GUI gets `DBUS_SESSION_BUS_ADDRESS`**, our private `dbus-daemon` or a dead
    path. Without it godbus finds `/run/user/<uid>/bus` by itself and Browse opens a
    real file chooser on the desktop. `gui/fakeportal` answers `OpenFile` and `SaveFile` there.
  - The update cases stamp `update.ReleaseURL` to `Release`, a local stand-in.
  - Drive a window with `click(n, name)` and `fill(n, field=…)`, by the names in
    `e2e.go`; read it with `ui(n)`, `feed()`, `status()`, the chart with `chart()`, the
    saved files with `state()`. Each answers after the frame that handled it, so what
    a click did synchronously is there; what it started (a picker, the network) is
    waited for. The socket refuses a button the window hides or disables (`refused()`),
    as a person couldn't press it, and a click queued on it would land later.
  - **What only real input shows** (focus, Escape, a press outside, the window
    manager's close) goes through `x_click`, `x_key` and `x_close` on a display of the
    case's own (`launch_gui(display=xvfb())`), where its window is the only one.
  - A case's GUIs come from `gui(name, key=, relay=)`: a folder of its own, its relay
    (`WATCHPARTY_RELAY`), mpv flags and the create key saved, killed when the case ends. Name them after the case.
  - Cleanup kills each GUI's process group: its mpv and a restarted GUI.
- URL cases share one HTTP server (`Quiet`). Slow only your own client, by its user
  agent: `Quiet.held[agent]` seconds per request or `Quiet.rate[agent]` bytes/s, and
  launch it with `--user-agent=<agent>`. A delay for every client made `[R11d2]` flaky,
  and now it would slow the cases running beside it.
- Slow networks come from `lag(port, target, delay)`, a TCP proxy. P2P can't use it,
  since peers dial the address each node advertises.

## Writing a case

- **A case starts from a party of its own, never from what the last case left.**
  `@case("[R3] ...")` adds the function under it as a case; `with party("r3") as P:`
  gives it nodes in a fresh room, booted, connected, paused and quiet, and stops every
  `r3-*` node at the end. A case sets up what it checks itself (seek to 30s, then play).
- **Cases run side by side**, `CASES_AT_ONCE` at a time, when the phase calls
  `run_cases()`; each one's output comes out whole when it ends. So a case touches
  nothing another uses: its own room, node names, user agent and ports. One that must
  touch what all share, like killing the relay (`[R13]`), is `@case(..., serial=True)`
  and runs alone after the rest. Cases that share a thing only one can use at a time,
  like the LAN's one router in `upnp`, are one `group=`: they take turns, in order, beside
  the rest, and each still sets up what it needs. A labelled step inside a case is
  `part("[R12b] ...")`. `mesh()` is `party()` for `p2p`, on free ports.
- **Positions are compared only stopped: `in_step(P, at)`**, everyone paused on one file
  and one second. Each node starts playing when the resume reaches it, so playing nodes
  are apart by however long that took. For "nothing moved" while playing, compare
  `offsets(P)` before and after with `unmoved()`.
- **No fixed sleeps for things that happen.** Every wait is `until(cond, ceiling)`;
  `BOOT` and `SETTLE` are ceilings. Only a check that something did *not* happen, or
  time let pass on purpose, sleeps: `hold(secs, why)`, after the positive half holds.
  The run refuses a bare `time.sleep` outside the harness's own helpers.
- **A step the rest of a case needs is `must()`, not `ok()`**: a failure ends that case
  with `STOP` instead of one cause showing up as ten FAILs.
  A crash in an `@case` fails that case alone.
- **`osd()` returns a list**, so `.count(x)` is an exact match, never a substring. Use
  the full string (`f"paused by {A}"`) or `pauses()`.
- The suite reads nodes through their log lines (root `CLAUDE.md` has the table).
- mpv emits no `property-change` for a no-op set, so counted events must alternate.
- **Wait on the node you act on or read from**, never on another node's view of it. A
  relay announces a join before the joiner has read its handshake.
- **The `until` covers everything the next `ok` reads.** Prefer `ok(name, until(cond))`.
- **`booted` doesn't mean connected**, and neither means the node's `joined` has landed.
  Before a step that a message on its way would undo, wait for `quiet(names)`.
- **Assert what the protocol guarantees.** Before checking an order or "every node", ask
  whether another result is allowed. Nodes hear things in different orders.
- **Slow only the client under test**, never a shared server.

## Flakes

A flake is a bug until shown otherwise; several were real ones. Reproduce it with an
injected delay before fixing it. No retries in CI, and raising a ceiling is not a fix.

`--jitter SEED` holds each direction of each relay connection for a random time. CI runs every phase with it, and a new seed, on every PR. A seed fixes
the delays, not the run: threads still race, so a failure may not repeat on replay.
A case with its own proxy, like `[R12]`, skips it unless pointed at it. It
can't reorder what stays in order on one connection or happens inside one process, so
those orders need a Go test (`mpv/party_test.go`). It covers `relay`, `media` and `gui`; `p2p` peers dial each other directly.
A case that can't work under it says why and is left out by name; none needs to today.

## Windows (`e2e_windows.py`)

Covers only what Windows has; the behaviour is e2e.py's. It runs in CI's `windows` job,
natively (the runner is thrown away). Facts it rests on:

- **Override an environment variable by its upper-cased name** (`environ()`): Python
  keeps `os.environ` upper-cased, and a mixed-case key sits next to the real one.
- The GUI is driven through the same control socket; its window is closed with
  `WM_CLOSE`, as the title bar's button sends.
- Chocolatey's `mpv.exe` on PATH is a shim that starts the real one; killing a shim
  leaves mpv running, so the job puts the real `mpv.exe`'s folder first.
- Nodes run in their own process group, so `CTRL_BREAK_EVENT` reaches them, which Go
  reads as `os.Interrupt`. GUIs have no console: they end by `taskkill /T`.

## Running it

- **`make e2e` runs it in `e2e.Dockerfile`'s container**, so no case can reach this
  machine's desktop, session bus or display. CI runs the same image. It runs as a user
  with your uid (dbus-daemon refuses one missing from `/etc/passwd`), and the last run's
  logs, only logs, are copied to `.e2e/<phase>` even when it crashes.
  - `E2E_CONTAINER` says it is the container: only there does `upnp` run its router
    cases, which a real router on the LAN would answer.
  - `./e2e.py` on the host still works, isolated only by each GUI's environment, with
    its run folder left in `/tmp`.
- **One `upnp` container at a time on a machine:** they share docker's bridge, so a node's SSDP
  search finds another's fake router and [G34] fails. Other phases can run side by side.
- `--audio` uses a real, muted audio output. It needs a sound server, so CI doesn't
  run it.
- The script points its stdin at `/dev/null` so no mpv puts the terminal in raw mode.
  If a terminal is ever left without echo, type `stty sane` blind.
- Its `finally` kills everything it started. `stub()` exits if its stub never says
  `ready`, so a leaked stub holding the port can't hang the next run.
