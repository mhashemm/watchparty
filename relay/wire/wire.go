// Package wire is what a node and the relay say to each other. Both import it, so the
// two programs can't drift apart; it imports nothing that would grow the relay image.
package wire

import (
	"encoding/json"
)

// Path is where a node dials, with the room, hostname, id, session and file in the query.
// The secret goes in a header, never the query: proxies log it.
const (
	Path = "/ws"

	RoomParam     = "room"
	HostnameParam = "hostname"
	IDParam       = "id"
	SessionParam  = "session"
	FileParam     = "file"

	SecretHeader = "room-secret"
	// OpenedHeader is "yes" on the 101 for the node whose request created the room.
	OpenedHeader = "room-opened"
	// VideoHeader is the node's video as the party describes it to a refused joiner. The
	// relay keeps the opener's in memory and sends it back on a 409, unread.
	VideoHeader = "room-video"
)

// MaxVideo caps VideoHeader: the relay keeps one per open room, and nginx and Cloudflare
// in front of it refuse a header over 8KB.
const MaxVideo = 2048

// MaxRoom (characters) and MaxFile (bytes) cap what the relay keeps and logs for a room,
// which anyone can open: a generated room is 26 characters, a file a SHA-256 in hex.
const (
	MaxRoom = 64
	MaxFile = 64
)

// Message is every frame: the sender's hostname, its id, and its raw mpv JSON, which the
// relay forwards without parsing. The id is one rand.Text() per party, never the session,
// which together with the secret replaces a member. A notice the relay makes carries the
// member's id as it came in the query, so a leave tells followers their leader left,
// whatever its name.
type Message struct {
	Hostname string          `json:"hostname"`
	From     string          `json:"from,omitempty"`
	Event    json.RawMessage `json:"event"`
}
