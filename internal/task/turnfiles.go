package task

import (
	"bufio"
	"container/list"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Turn steps live in files next to state.json (docs/conversation-history.md, "Storage"):
//
//	history/<session-id>/<task-id>.jsonl   a running turn's journal: one line per step update
//	history/<session-id>/<task-id>.json    a finished turn's steps, written once when it ends
//
// A running turn's steps are also kept in memory (s.data.Activities). When the turn ends they are
// written to its .json, dropped from memory and the journal is deleted. Finished turns are read
// back on demand, through a small cache. state.json holds no steps.

const turnFileVersion = 1

// saveDelay is how long a change that is not urgent (a step, a message chunk, usage) may wait
// before state.json is written. Urgent changes (turn status, questions, edits) save at once.
var saveDelay = 2 * time.Second

// turnCacheBytes bounds the finished turns' steps kept in memory after being read.
var turnCacheBytes int64 = 32 << 20

type turnFile struct {
	Version    int        `json:"version"`
	SessionID  string     `json:"sessionId"`
	TaskID     string     `json:"taskId"`
	Activities []Activity `json:"activities"`
}

type journalLine struct {
	Activity Activity `json:"activity"`
}

func (s *Store) turnPath(sessionID, taskID, ext string) string {
	return filepath.Join(s.history, sessionID, taskID+ext)
}

// stepsLocked returns t's steps: from memory while it runs (or before it is written out), else
// from its file. The slice must not be modified. Caller holds mu (read or write).
func (s *Store) stepsLocked(t *Task) []Activity {
	if steps, ok := s.data.Activities[t.ID]; ok || s.history == "" || !t.Status.Terminal() {
		return steps
	}
	return s.cache.get(s.turnPath(t.SessionID, t.ID, ".json"))
}

// journalLocked appends a step update to the running turn's journal.
func (s *Store) journalLocked(t *Task, a Activity) error {
	if s.history == "" {
		return nil
	}
	f := s.journals[t.ID]
	if f == nil {
		path := s.turnPath(t.SessionID, t.ID, ".jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		var err error
		if f, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600); err != nil {
			return err
		}
		s.journals[t.ID] = f
	}
	line, err := json.Marshal(journalLine{Activity: a})
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	return err
}

// writeTurnLocked writes a turn's steps from memory to its file and takes them out of memory, so
// the save that marks the turn finished does not carry them. It returns them, for putBackLocked
// should that save fail, and offloadLocked once it succeeded. Nothing happens without steps.
func (s *Store) writeTurnLocked(sessionID, taskID string) ([]Activity, error) {
	steps := s.data.Activities[taskID]
	if s.history == "" || len(steps) == 0 {
		return nil, nil
	}
	if err := writeFileAtomic(s.turnPath(sessionID, taskID, ".json"),
		turnFile{Version: turnFileVersion, SessionID: sessionID, TaskID: taskID, Activities: steps}); err != nil {
		return nil, err
	}
	delete(s.data.Activities, taskID)
	return steps, nil
}

// putBackLocked restores steps writeTurnLocked took out, when the turn could not be saved finished.
func (s *Store) putBackLocked(taskID string, steps []Activity) {
	if steps != nil {
		s.data.Activities[taskID] = steps
	}
}

// offloadLocked finishes moving a turn's steps to its file: it removes the journal and caches the
// steps written. Caller holds mu.
func (s *Store) offloadLocked(sessionID, taskID string, written []Activity) {
	if s.history == "" {
		return
	}
	if f := s.journals[taskID]; f != nil {
		f.Close()
		delete(s.journals, taskID)
	}
	if err := os.Remove(s.turnPath(sessionID, taskID, ".jsonl")); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("conversation history: %v", err)
	}
	delete(s.data.Activities, taskID) // a turn without steps
	if len(written) > 0 {
		s.cache.put(s.turnPath(sessionID, taskID, ".json"), written)
	}
}

// stepUpdate finds the step an update replaces (-1: a new step) and returns the step to store:
// the update, keeping when the step started and its images if the update has none.
func stepUpdate(steps []Activity, a Activity) (int, Activity) {
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].ID == a.ID {
			a.StartedAt = steps[i].StartedAt
			if len(a.Images) == 0 {
				a.Images = steps[i].Images
			}
			return i, a
		}
	}
	return -1, a
}

// mergeStep applies an update to steps (journal replay).
func mergeStep(steps []Activity, a Activity) ([]Activity, Activity) {
	i, a := stepUpdate(steps, a)
	if i >= 0 {
		steps[i] = a
		return steps, a
	}
	return append(steps, a), a
}

// readJournal replays a journal onto steps. A line cut off by a crash ends the replay.
func readJournal(path string, steps []Activity) ([]Activity, error) {
	f, err := os.Open(path)
	if err != nil {
		return steps, err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		var l journalLine
		if len(line) > 0 && json.Unmarshal(line, &l) == nil && l.Activity.ID != "" {
			steps, _ = mergeStep(steps, l.Activity)
		}
		if err != nil {
			return steps, nil
		}
	}
}

func writeFileAtomic(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".mob-turn-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := os.Chmod(f.Name(), 0o600); err != nil {
		return err
	}
	if err := json.NewEncoder(f).Encode(v); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// openHistory, from OpenStore: folds journals left by a stopped mobd and moves the steps of
// finished turns out of an older state.json into files. It reports whether state.json must be
// saved, and returns journals to delete once it is.
func (s *Store) openHistory(raw []byte) (changed bool, done []string, err error) {
	if err := os.MkdirAll(s.history, 0o700); err != nil {
		return false, nil, err
	}
	journals, _ := filepath.Glob(filepath.Join(s.history, "*", "*.jsonl"))
	for _, j := range journals {
		taskID := strings.TrimSuffix(filepath.Base(j), ".jsonl")
		t := s.data.Tasks[taskID]
		final := strings.TrimSuffix(j, "l")
		if _, err := os.Stat(final); t == nil || err == nil {
			// Unknown turn, or already written out before the journal could be deleted.
			done = append(done, j)
			continue
		}
		steps, err := readJournal(j, s.data.Activities[taskID])
		if err != nil {
			log.Printf("conversation history: %v", err)
			continue
		}
		s.data.Activities[taskID] = steps
		done = append(done, j)
		changed = true
	}
	// Every turn is finished now (OpenStore marked interrupted ones failed): write their steps.
	backedUp := false
	for taskID, steps := range s.data.Activities {
		t := s.data.Tasks[taskID]
		if !t.Status.Terminal() {
			continue
		}
		if !backedUp && len(raw) > 0 {
			// One copy of the state from before steps moved out, for going back to an older mobd.
			backup := s.path + ".pre-history"
			if _, err := os.Stat(backup); errors.Is(err, os.ErrNotExist) {
				if err := os.WriteFile(backup, raw, 0o600); err != nil {
					return false, nil, fmt.Errorf("back up conversation state: %w", err)
				}
			}
			backedUp = true
		}
		if len(steps) > 0 {
			if err := writeFileAtomic(s.turnPath(t.SessionID, taskID, ".json"),
				turnFile{Version: turnFileVersion, SessionID: t.SessionID, TaskID: taskID, Activities: steps}); err != nil {
				log.Printf("conversation history: keeping turn %s in state.json: %v", taskID, err)
				continue
			}
		}
		delete(s.data.Activities, taskID)
		changed = true
	}
	return changed, done, nil
}

// turnCache keeps the steps of recently read finished turns, up to turnCacheBytes (by file size).
type turnCache struct {
	mu    sync.Mutex
	limit int64
	size  int64
	order *list.List // front: most recently used
	items map[string]*list.Element
}

type cached struct {
	path  string
	steps []Activity
	size  int64
}

func newTurnCache(limit int64) *turnCache {
	return &turnCache{limit: limit, order: list.New(), items: map[string]*list.Element{}}
}

// get returns a finished turn's steps, read from path when not cached. A missing file means the
// turn has no steps; a damaged one is logged and shows none.
func (c *turnCache) get(path string) []Activity {
	c.mu.Lock()
	if e := c.items[path]; e != nil {
		c.order.MoveToFront(e)
		steps := e.Value.(*cached).steps
		c.mu.Unlock()
		return steps
	}
	c.mu.Unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("conversation history: %v", err)
		}
		return nil
	}
	var f turnFile
	if err := json.Unmarshal(data, &f); err != nil {
		log.Printf("conversation history: %s: %v", path, err)
		return nil
	}
	c.add(path, f.Activities, int64(len(data)))
	return f.Activities
}

// put caches steps just written to path.
func (c *turnCache) put(path string, steps []Activity) {
	size := int64(0)
	if b, err := json.Marshal(steps); err == nil {
		size = int64(len(b))
	}
	c.add(path, steps, size)
}

func (c *turnCache) add(path string, steps []Activity, size int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.items[path]; e != nil {
		c.size -= e.Value.(*cached).size
		c.order.Remove(e)
		delete(c.items, path)
	}
	if size > c.limit {
		return // larger than the whole cache: read again when needed
	}
	c.items[path] = c.order.PushFront(&cached{path, steps, size})
	c.size += size
	for c.size > c.limit {
		e := c.order.Back()
		v := e.Value.(*cached)
		c.order.Remove(e)
		delete(c.items, v.path)
		c.size -= v.size
	}
}

// drop forgets every cached turn under dir (a deleted conversation).
func (c *turnCache) drop(dir string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	prefix := dir + string(filepath.Separator)
	for path, e := range c.items {
		if strings.HasPrefix(path, prefix) {
			c.size -= e.Value.(*cached).size
			c.order.Remove(e)
			delete(c.items, path)
		}
	}
}
