# watchparty

Watch the same video with friends, each on your own computer, in [mpv](https://mpv.io).
When anyone pauses, resumes or seeks, everyone's player follows. There is no host:
any of you can drive.

Everyone needs their own copy of the same file, or the same URL. Nothing is streamed
between you. Only small messages are sent: pauses, seeks, chat and reactions, so a slow
connection is fine.

## Install

1. On Linux, install mpv (`apt install mpv`, or [mpv.io](https://mpv.io/installation/)), and yt-dlp to play links.
   The macOS and Windows installs below bring mpv, ffmpeg and yt-dlp themselves.
2. Install the app:

   - **Linux and macOS:** `curl -fsSL https://raw.githubusercontent.com/mhashemm/watchparty/master/install.sh | sh`.
     On Linux it lands in `~/.local/bin` with an entry in your app menu; on macOS it is
     `~/Applications/Watchparty.app`, and [Homebrew](https://brew.sh) (required) installs whichever of mpv, ffmpeg and
     yt-dlp you don't have.
   - **Windows:** run `watchparty-gui-setup.exe` from [Releases](https://github.com/mhashemm/watchparty/releases).
     It installs for your user only, with Start menu and desktop shortcuts, and downloads
     mpv, ffmpeg and yt-dlp onto your `PATH` unless they are already there.

   The app updates itself from Settings.

Or download a binary from [Releases](https://github.com/mhashemm/watchparty/releases)
(`chmod +x` it first on Linux and macOS):

| | App | Command line |
|---|---|---|
| Linux x86-64 / ARM64 | `watchparty-gui_amd64` / `_arm64` | `watchparty_amd64` / `_arm64` |
| macOS Intel / Apple silicon | `watchparty-gui_mac_amd64` / `_mac_arm64` | `watchparty_mac_amd64` / `_mac_arm64` |
| Windows | `watchparty-gui.exe` | `watchparty.exe` |

## The app

Run `watchparty-gui`. It opens a small window.

1. Pick your video, a `.torrent` file or a magnet link. To play the rest of a video's folder too, tick
   **Also load the other videos in this folder**.
2. Choose **Over the internet** (through a relay) or **Peer-to-Peer**.
3. The first person leaves the room and secret empty and presses **Start the party**.
   An invite appears. Send it to your friends.
4. Friends paste the invite into **Got an invite?**, pick the same video, and start.

mpv opens for everyone. Pause, seek and resume in mpv as usual.

## The command line

Each command prints `your address to share is …`. Pass those flags to your friends.

Same network:

```sh
watchparty -local -file video.mkv                       # prints -addrs 192.168.1.5:6969 -secret XYZ
watchparty -local -file video.mkv -port 6970 -addrs 192.168.1.5:6969 -secret XYZ
```

Over the internet, without `-local`, the program opens a port on your router through
UPnP. Your router has to support UPnP for this to work, and your connection needs a
public address: behind carrier NAT, common on mobile routers, it warns you to use a relay.

Through the relay, which works behind any NAT:

```sh
watchparty -relay -file video.mkv                         # prints -relay -room … -secret …
watchparty -relay -room ROOM -secret SECRET -file video.mkv
```

`watchparty -h` explains each feature and lists every flag. `-mpvFlags` passes extra options to mpv. `-update`
installs the latest release over the binary, and `-version` prints the one you have.

To play several videos, add `-playlist`. It starts on `-file` and loads the other videos in
its folder, so back and next in mpv go to the videos either side of it. Everyone needs the
same videos in the same order, though names can differ. The invite includes `-playlist`,
and pasting it in the app ticks the box.

## How it stays in sync

Playback is never corrected while it runs. Instead, anything that would put people
out of step pauses everyone, and someone resumes by hand:

- a seek while playing
- someone's player running out of buffered video
- someone joining mid-way, who then starts at the party's position
- someone leaving, unless the video is in its last few seconds
- moving to another video in a playlist, by hand or when one ends, which stops everyone at its start

Every pause also carries the position where it stopped, so network delay can't leave
people apart.

`-file` can be a `.torrent` file or a magnet link. Everyone uses the same one. It plays
while it downloads, a torrent of several videos plays as a playlist with only the current
one downloading, and running out of downloaded video pauses the party. What you watched stays in your system's cache folder until you
leave, when it is deleted, so the disk needs room for it. **Cache folder** in Settings, or
`-cacheDir`, puts it somewhere else. As with any torrent, peers see your IP address, and you
upload to them while you watch. Torrents seeded only over WebRTC won't play.

A joiner whose file differs from the party's is refused. Files are compared by a
fingerprint of their contents, so a renamed copy still matches. A different encode
or cut does not.

## Running the relay

The apps reach the relay at `wss://wp-relay.mohamedhashem.me`, built into them (`party.RelayURL`).

```sh
docker build -f relay/Dockerfile -t watchparty-relay .
docker run -p 80:80 -e CREATE_KEY=somekey watchparty-relay
```

`CREATE_KEY` is required: only someone passing `-createKey somekey` (in the app, under
Settings) can open a room. Guests don't need it. Put it behind a TLS proxy and use
`wss://`. `relay/CLAUDE.md` lists every setting and abuse limit.

## Building

Needs Go (the version in `go.mod`).

```sh
make -j          # the CLI, the app and the relay, into .bin/
make -j test     # unit tests and the end-to-end suite (needs mpv and ffmpeg)
```

`CLAUDE.md` describes the architecture.

## Credits

The reaction emoji are [Twemoji](https://github.com/jdecked/twemoji) v17.0.3, by Twitter, Inc.
and other contributors, licensed under [CC-BY 4.0](https://creativecommons.org/licenses/by/4.0/),
converted to drawings mpv renders (`mpv/emojigen`).
