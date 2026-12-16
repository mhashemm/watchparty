package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxHistory = 100
	maxVideos  = 200
)

type settings struct {
	Hostname string `json:"hostname"`
	Mpv      string `json:"mpv"`
	MpvFlags string `json:"mpvFlags"`
	CacheDir string `json:"cacheDir"`
	PPort    string `json:"pport"`
	Local    bool   `json:"local"`
	Port     string `json:"port"`
	// MpvPicker is when mpv's reaction picker shows (mpv.PickerModes, "" the default); the
	// GUI's always does
	MpvPicker string `json:"mpvPicker,omitempty"`
	// Theme is the window's look (themes): "system" ("" until one is picked) follows the OS's
	// appearance
	Theme string `json:"theme,omitempty"`
}

// themes are the looks Settings offers
var themes = []string{"system", "light", "dark"}

// windowSize is the window as it was left: its size in dp when not maximized, and whether it
// was. Gio can't place a window (and Wayland won't let an app), so not where.
type windowSize struct {
	W         float32 `json:"w"`
	H         float32 `json:"h"`
	Maximized bool    `json:"maximized,omitempty"`
}

type session struct {
	Started  time.Time `json:"started"`
	Ended    time.Time `json:"ended,omitzero"`
	File     string    `json:"file"`
	Mode     string    `json:"mode"`
	Room     string    `json:"room,omitempty"`
	Playlist bool      `json:"playlist,omitempty"`
	Secret   string    `json:"secret,omitempty"`
	Addrs    string    `json:"addrs,omitempty"`
	Invite   string    `json:"invite,omitempty"`
	Finished bool      `json:"finished,omitempty"`
	Stopped  stop      `json:"stopped,omitzero"`
	People   []string  `json:"people"`
	Videos   []played  `json:"videos,omitempty"`
}

type played struct {
	Name    string    `json:"name"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended,omitzero"`
}

// stop is where Continue starts: a playlist's entry, by name, and the second into it.
type stop struct {
	Entry string  `json:"entry,omitempty"`
	At    float64 `json:"at,omitempty"`
}

func (sess *session) openVideo(name string, at time.Time) {
	sess.finishVideo(at)
	sess.Videos = append(sess.Videos, played{Name: name, Started: at})
	if over := len(sess.Videos) - maxVideos; over > 0 {
		sess.Videos = slices.Delete(sess.Videos, 0, over)
	}
}

func (sess *session) finishVideo(at time.Time) {
	if n := len(sess.Videos); n > 0 {
		sess.Videos[n-1].Ended = at
	}
}

type store struct {
	path        string
	historyPath string

	mu       sync.Mutex
	Settings settings   `json:"settings"`
	Window   windowSize `json:"window,omitzero"`
	History  []session  `json:"-"`
}

func storePath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "watchparty", "gui.json")
}

func openStore(path string) *store {
	s := &store{path: path, historyPath: filepath.Join(filepath.Dir(path), "history.json"), Settings: settings{Local: true}}
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, s)
	}
	var history []session
	if b, err := os.ReadFile(s.historyPath); err == nil && json.Unmarshal(b, &history) == nil {
		s.History = history
		if migrateRelay(s.History) {
			s.saveHistory()
		}
	}
	s.trimHistory()
	return s
}

// migrateRelay rewrites a history from before the relay was built in, and says whether it
// did: an invite's "-relay <address>" becomes "-relay", and the save that follows drops each
// party's "relay". Every party is taken to be from the built-in relay. Remove it once those
// histories are gone.
func migrateRelay(history []session) (changed bool) {
	for i, sess := range history {
		f := strings.Fields(sess.Invite)
		if j := slices.Index(f, "-relay"); j >= 0 && j+1 < len(f) && !strings.HasPrefix(f[j+1], "-") {
			history[i].Invite, changed = strings.Join(slices.Delete(f, j+1, j+2), " "), true
		}
	}
	return changed
}

func (s *store) trimHistory() {
	if over := len(s.History) - maxHistory; over > 0 {
		s.History = slices.Delete(s.History, 0, over)
	}
}

// saveSettings writes gui.json: the settings and the window.
func (s *store) saveSettings() error {
	return writeJSON(s.path, struct {
		Settings settings   `json:"settings"`
		Window   windowSize `json:"window,omitzero"`
	}{s.Settings, s.Window})
}

func (s *store) saveHistory() error {
	return writeJSON(s.historyPath, s.History)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	err = os.MkdirAll(filepath.Dir(path), 0o700)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(b)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (s *store) begin(f form) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Settings.Hostname = strings.TrimSpace(f.Hostname)
	if f.Mode == "direct" {
		s.Settings.Local = f.Local
		if p := strings.TrimSpace(f.Port); p != "" {
			s.Settings.Port = p
		}
	}
	if i := s.find(f.Continue); i >= 0 {
		// the same room and secret, so the same party: it moves to the top, open again
		sess := s.History[i]
		sess.Ended = time.Time{}
		s.History = append(slices.Delete(s.History, i, i+1), sess)
		s.saveSettings()
		s.saveHistory()
		return len(s.History) - 1
	}
	// Started names the party (find): two begun within one tick of a coarse clock (Windows')
	// would share it. Round(0) drops the monotonic reading, so it compares as saved
	started := time.Now().Round(0)
	for slices.ContainsFunc(s.History, func(h session) bool { return h.Started.Equal(started) }) {
		started = started.Add(time.Nanosecond)
	}
	sess := session{Started: started, File: strings.TrimSpace(f.File), Playlist: f.Playlist, Mode: f.Mode, Secret: strings.TrimSpace(f.Secret), People: []string{}}
	if f.Mode == "relay" {
		sess.Room = strings.TrimSpace(f.Room)
	} else {
		sess.Addrs = strings.TrimSpace(f.Addrs)
	}
	s.History = append(s.History, sess)
	s.trimHistory()
	s.saveSettings()
	s.saveHistory()
	return len(s.History) - 1
}

func (s *store) find(started string) int {
	t, err := time.Parse(time.RFC3339Nano, started)
	if err != nil {
		return -1
	}
	return slices.IndexFunc(s.History, func(h session) bool { return h.Started.Equal(t) })
}

// stoppedAt is where the party at i continues: the entry and the second.
func (s *store) stoppedAt(i int) (string, float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i < 0 || i >= len(s.History) {
		return "", 0
	}
	return s.History[i].Stopped.Entry, s.History[i].Stopped.At
}

// observe records what a log line says about the party at i, and saves it.
func (s *store) observe(i int, line string) {
	if s.note(i, line) {
		s.save()
	}
}

// note is observe without the save: it reports whether there is something to save, so
// gui.Write can save after releasing g.mu.
func (s *store) note(i int, line string) bool {
	person := ""
	if after, ok := strings.CutPrefix(message(line), "your address to share is "); ok {
		return s.change(i, func(sess *session) {
			sess.Invite = strings.TrimSpace(after)
			fields := strings.Fields(sess.Invite)
			for j := 0; j+1 < len(fields); j++ {
				switch fields[j] {
				case "-room":
					sess.Room = fields[j+1]
				case "-secret":
					sess.Secret = fields[j+1]
				}
			}
		})
	}
	if strings.HasPrefix(message(line), "finished: ") {
		return s.change(i, func(sess *session) { sess.Finished = true })
	}
	if after, ok := strings.CutPrefix(message(line), "stopped at: "); ok {
		secs, name, playlist := strings.Cut(after, " in ")
		var to stop
		var err error
		if to.At, err = strconv.ParseFloat(strings.TrimSpace(secs), 64); err != nil {
			return false
		}
		if playlist && json.Unmarshal([]byte(name), &to.Entry) != nil {
			return false
		}
		return s.change(i, func(sess *session) { sess.Stopped = to })
	}
	if after, ok := strings.CutPrefix(message(line), "now playing: "); ok {
		var name string
		if json.Unmarshal([]byte(after), &name) != nil {
			return false
		}
		return s.change(i, func(sess *session) { sess.openVideo(name, time.Now()) })
	}
	// everyone who was in it: who joined, and who was there first
	if after, ok := strings.CutPrefix(message(line), "member "); ok {
		what, body, _ := strings.Cut(after, ": ")
		m := struct{ Name string }{}
		if (what == "joined" || what == "here") && json.Unmarshal([]byte(body), &m) == nil {
			person = m.Name
		}
	}
	if person == "" {
		return false
	}
	return s.change(i, func(sess *session) {
		if !slices.Contains(sess.People, person) {
			sess.People = append(sess.People, person)
		}
	})
}

func (s *store) end(i int) {
	s.update(i, func(sess *session) {
		sess.Ended = time.Now()
		sess.finishVideo(sess.Ended)
	})
}

func (s *store) update(i int, f func(*session)) {
	if s.change(i, f) {
		s.save()
	}
}

// change applies f to the party at i in memory only, and reports whether there was one.
func (s *store) change(i int, f func(*session)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i < 0 || i >= len(s.History) {
		return false
	}
	f(&s.History[i])
	return true
}

func (s *store) save() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saveHistory()
}

func message(line string) string {
	if len(line) < len("2006/01/02 15:04:05 ") {
		return ""
	}
	return line[len("2006/01/02 15:04:05 "):]
}
