package chat

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Scope is what a chat's questions are asked against. It is remembered per
// profile between sessions.
type Scope struct {
	Model     string `json:"model,omitempty"`
	ModelName string `json:"modelName,omitempty"`
	Topic     string `json:"topic,omitempty"`
	Branch    string `json:"branch,omitempty"`
}

const (
	stateFile   = "chat.json"
	historyFile = "chat_history"
	// maxHistory is how many past inputs the history file keeps.
	maxHistory = 500
)

// Store keeps a chat's remembered scope and input history in a directory.
type Store struct {
	dir string
}

// NewStore returns a store rooted at dir, which need not exist yet.
func NewStore(dir string) *Store {
	return &Store{dir: dir}
}

// Load returns the scope remembered for a profile, or a zero Scope when there
// is none or the file can't be read.
func (s *Store) Load(profile string) Scope {
	return s.loadAll()[profile]
}

// Save remembers a profile's scope, leaving other profiles' as they are.
func (s *Store) Save(profile string, scope Scope) error {
	all := s.loadAll()
	all[profile] = scope
	data, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	return s.write(stateFile, data)
}

func (s *Store) loadAll() map[string]Scope {
	all := map[string]Scope{}
	data, err := os.ReadFile(filepath.Join(s.dir, stateFile))
	if err != nil {
		return all
	}
	if json.Unmarshal(data, &all) != nil || all == nil {
		return map[string]Scope{}
	}
	return all
}

// History returns past inputs, oldest first.
func (s *Store) History() []string {
	f, err := os.Open(filepath.Join(s.dir, historyFile))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		// One quoted string per line, so an input spanning lines stays one entry.
		if entry, err := strconv.Unquote(sc.Text()); err == nil && entry != "" {
			out = append(out, entry)
		}
	}
	return out
}

// AppendHistory records an input, skipping an immediate repeat and dropping
// the oldest entries past the cap.
func (s *Store) AppendHistory(entry string) error {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return nil
	}
	hist := s.History()
	if n := len(hist); n > 0 && hist[n-1] == entry {
		return nil
	}
	hist = append(hist, entry)
	if len(hist) > maxHistory {
		hist = hist[len(hist)-maxHistory:]
	}
	var b strings.Builder
	for _, h := range hist {
		b.WriteString(strconv.Quote(h))
		b.WriteByte('\n')
	}
	return s.write(historyFile, []byte(b.String()))
}

// write replaces a file in the store through a temp file and a rename, so a
// reader never sees a half-written one.
func (s *Store) write(name string, data []byte) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, name+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	path := filepath.Join(s.dir, name)
	if err := os.Rename(tmp.Name(), path); err != nil {
		// Windows won't rename over an existing file.
		_ = os.Remove(path)
		return os.Rename(tmp.Name(), path)
	}
	return nil
}
