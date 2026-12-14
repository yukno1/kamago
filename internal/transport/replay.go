package transport

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
)

// ReplayEvents replays a run's events.jsonl to conn before a new subscription
// is registered (source app.py:173-206: replay first, subscribe after, so the
// gap can drop events — deliberately preserved).
//
// Scope is NOT applied here, only topics. Bad lines are skipped silently.
// homeDir and workDir are injected so tests never touch the real ~/.kama.
func ReplayEvents(conn *Conn, runID string, topics []string, homeDir, workDir string) int {
	path := filepath.Join(workDir, "runs", runID, "events.jsonl")
	if !fileExists(path) {
		pattern := filepath.Join(homeDir, ".kama", "sessions", "*", "runs", runID, "events.jsonl")
		matches, _ := filepath.Glob(pattern)
		if len(matches) == 0 {
			return 0
		}
		sort.Strings(matches) // first glob match wins; sort makes it deterministic
		path = matches[0]
	}
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()

	count := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 64*1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal(line, &event); err != nil {
			continue
		}
		eventType, _ := event["type"].(string)
		if !topicsMatch(topics, eventType) {
			continue
		}
		payload, err := json.Marshal(map[string]any{"kind": "event", "event": event})
		if err != nil {
			continue
		}
		conn.Enqueue(append(payload, '\n'))
		count++
	}
	return count
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
