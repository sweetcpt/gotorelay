package ops

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type Event struct {
	At       time.Time `json:"at"`
	Source   string    `json:"source"`
	Subject  string    `json:"subject"`
	Stage    string    `json:"stage"`
	Status   string    `json:"status"`
	Platform string    `json:"platform,omitempty"`
	Media    string    `json:"media,omitempty"`
	Message  string    `json:"message,omitempty"`
}

type Store struct {
	path   string
	max    int
	mu     sync.RWMutex
	events []Event
}

func NewStore(path string, max int) (*Store, error) {
	if max <= 0 {
		max = 2000
	}
	s := &Store{path: path, max: max}
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var event Event
		if json.Unmarshal(scanner.Bytes(), &event) == nil {
			s.events = append(s.events, event)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	s.trim()
	return s, nil
}

func (s *Store) Add(event Event) error {
	if err := validate(event); err != nil {
		return err
	}
	if event.At.IsZero() {
		event.At = time.Now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
	s.trim()
	return s.persistLocked()
}

func (s *Store) Events(limit int) []Event {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if limit <= 0 || limit > len(s.events) {
		limit = len(s.events)
	}
	out := make([]Event, 0, limit)
	for i := len(s.events) - 1; i >= len(s.events)-limit; i-- {
		out = append(out, s.events[i])
	}
	return out
}

func (s *Store) Summary() map[string]int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := map[string]int{}
	for _, event := range s.events {
		out[event.Source+":"+event.Status]++
	}
	return out
}

func (s *Store) trim() {
	if len(s.events) > s.max {
		s.events = append([]Event(nil), s.events[len(s.events)-s.max:]...)
	}
}

func (s *Store) persistLocked() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	for _, event := range s.events {
		if err := enc.Encode(event); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func validate(event Event) error {
	for label, value := range map[string]string{"source": event.Source, "subject": event.Subject, "stage": event.Stage, "status": event.Status} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s is required", label)
		}
	}
	return nil
}

func SortedSummary(summary map[string]int) []string {
	keys := make([]string, 0, len(summary))
	for key := range summary {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
