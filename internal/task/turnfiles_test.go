package task

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.json")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func step(t *testing.T, s *Store, taskID, id string, status, text string) {
	t.Helper()
	a := Activity{ID: id, Kind: ActivityCommand, Status: status, Text: text}
	if err := s.AppendEvent(taskID, Event{Type: "activity", Activity: &a}); err != nil {
		t.Fatal(err)
	}
}

// savedState reads state.json as written.
func savedState(t *testing.T, path string) state {
	t.Helper()
	var st state
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

func TestFinishedTurnStepsMoveToTheirFile(t *testing.T) {
	s, path := openTemp(t)
	tk, _ := s.Create("build")
	s.UpdateStatus(tk.ID, StatusRunning, "")
	step(t, s, tk.ID, "c1", ActivityRunning, "")
	step(t, s, tk.ID, "c1", ActivityCompleted, "ok")
	step(t, s, tk.ID, "c2", ActivityCompleted, "done")
	journal := filepath.Join(filepath.Dir(path), "history", tk.SessionID, tk.ID+".jsonl")
	final := strings.TrimSuffix(journal, "l")
	if !exists(journal) || exists(final) {
		t.Fatal("a running turn keeps a journal, not a file")
	}
	if b, _ := os.ReadFile(journal); strings.Count(string(b), "\n") != 3 {
		t.Fatalf("journal: %s", b)
	}
	if _, err := s.UpdateStatus(tk.ID, StatusSucceeded, ""); err != nil {
		t.Fatal(err)
	}
	if exists(journal) || !exists(final) {
		t.Fatal("finishing a turn writes its file and removes the journal")
	}
	if st := savedState(t, path); len(st.Activities) != 0 {
		t.Fatalf("state.json still holds steps: %+v", st.Activities)
	}
	s.mu.RLock()
	_, inMemory := s.data.Activities[tk.ID]
	s.mu.RUnlock()
	if inMemory {
		t.Fatal("finished turn's steps kept in memory")
	}
	check := func(s *Store) {
		t.Helper()
		_, _, acts, _ := s.Session(tk.SessionID)
		page, _ := s.History(tk.SessionID, 0, 10, 1<<20)
		if len(acts) != 2 || acts[0].Text != "ok" || acts[0].Status != ActivityCompleted || len(s.Activities(tk.ID)) != 2 || len(page.Activities) != 2 {
			t.Fatalf("steps %+v / page %+v", acts, page.Activities)
		}
	}
	check(s)
	s.cache = newTurnCache(turnCacheBytes) // read from the file, not the cache
	check(s)
	s.Close()
	restored, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	check(restored)
}

// mobd stopped in the middle of a turn: its journal becomes the turn's file on the next start.
func TestAJournalIsFoldedAfterACrash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	tk, _ := s.Create("long")
	s.UpdateStatus(tk.ID, StatusRunning, "")
	step(t, s, tk.ID, "c1", ActivityRunning, "")
	step(t, s, tk.ID, "c1", ActivityCompleted, "first")
	step(t, s, tk.ID, "c2", ActivityRunning, "")
	journal := filepath.Join(filepath.Dir(path), "history", tk.SessionID, tk.ID+".jsonl")
	f, _ := os.OpenFile(journal, os.O_WRONLY|os.O_APPEND, 0)
	f.WriteString(`{"activity":{"id":"c2","sta`) // cut off by the crash
	f.Close()
	// No Close: the process died.
	restored, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	got, _ := restored.Get(tk.ID)
	acts := restored.Activities(tk.ID)
	if got.Status != StatusFailed || len(acts) != 2 || acts[0].Text != "first" || acts[1].Status != ActivityRunning {
		t.Fatalf("%s %+v", got.Status, acts)
	}
	if exists(journal) || !exists(strings.TrimSuffix(journal, "l")) {
		t.Fatal("journal not folded")
	}
}

// State from before turn files: finished turns' steps move out, once, with a backup kept.
func TestStepsMoveOutOfAnOlderState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s, _ := OpenStore(path)
	tk, _ := s.Create("old")
	s.UpdateStatus(tk.ID, StatusRunning, "")
	step(t, s, tk.ID, "c1", ActivityCompleted, strings.Repeat("x", 1000))
	s.UpdateStatus(tk.ID, StatusSucceeded, "")
	s.Close()
	// Rewrite it as an older mobd would have saved it: steps inside, no history folder.
	st := savedState(t, path)
	st.Activities = map[string][]Activity{tk.ID: {{ID: "c1", TaskID: tk.ID, Kind: ActivityCommand, Status: ActivityCompleted, Text: "legacy"}}}
	b, _ := json.Marshal(st)
	os.WriteFile(path, b, 0o600)
	os.RemoveAll(filepath.Join(filepath.Dir(path), "history"))

	for i := range 2 { // a second start finds nothing left to move
		r, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		if acts := r.Activities(tk.ID); len(acts) != 1 || acts[0].Text != "legacy" {
			t.Fatalf("start %d: %+v", i, acts)
		}
		r.Close()
		if st := savedState(t, path); len(st.Activities) != 0 {
			t.Fatalf("start %d: state.json keeps steps", i)
		}
	}
	backup, err := os.ReadFile(path + ".pre-history")
	if err != nil || !strings.Contains(string(backup), "legacy") {
		t.Fatalf("backup: %v", err)
	}
}

func TestFrequentChangesAreSavedShortlyAfter(t *testing.T) {
	old := saveDelay
	saveDelay = 50 * time.Millisecond
	t.Cleanup(func() { saveDelay = old })
	s, path := openTemp(t)
	tk, _ := s.Create("talk")
	s.UpdateStatus(tk.ID, StatusRunning, "")
	for i := range 20 {
		if err := s.AppendEvent(tk.ID, Event{Type: "message", MessageID: "m", Message: fmt.Sprint("chunk ", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if st := savedState(t, path); len(st.Sessions[tk.SessionID].Messages) != 1 {
		t.Fatal("message chunks written at once") // only the user's prompt so far
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		msgs := savedState(t, path).Sessions[tk.SessionID].Messages
		if len(msgs) == 2 && msgs[1].Content == "chunk 19" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not saved: %+v", msgs)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Past maxUnsavedLogs pending changes state.json is written at once, so a restart's event numbers
// stay ahead of what clients saw.
func TestTooManyPendingChangesSaveAtOnce(t *testing.T) {
	old := saveDelay
	saveDelay = time.Hour
	t.Cleanup(func() { saveDelay = old })
	s, path := openTemp(t)
	tk, _ := s.Create("busy")
	s.UpdateStatus(tk.ID, StatusRunning, "")
	for i := range maxUnsavedLogs {
		s.AppendEvent(tk.ID, Event{Type: "usage", Usage: &Usage{InputTokens: int64(i)}})
	}
	if st := savedState(t, path); st.Tasks[tk.ID].Usage == nil {
		t.Fatal("pending changes never saved")
	}
}

func TestDeletingAConversationRemovesItsTurnFiles(t *testing.T) {
	s, path := openTemp(t)
	tk, _ := s.Create("shot")
	s.UpdateStatus(tk.ID, StatusRunning, "")
	a := Activity{ID: "s1", Kind: ActivityTool, Status: ActivityCompleted, Images: []string{"img-1"}}
	s.AppendEvent(tk.ID, Event{Type: "activity", Activity: &a})
	s.UpdateStatus(tk.ID, StatusSucceeded, "")
	s.cache = newTurnCache(turnCacheBytes)
	artifacts, err := s.DeleteSession(tk.SessionID)
	if err != nil || len(artifacts) != 1 || artifacts[0] != "img-1" {
		t.Fatalf("artifacts %v %v", artifacts, err)
	}
	if exists(filepath.Join(filepath.Dir(path), "history", tk.SessionID)) {
		t.Fatal("turn files kept")
	}
}

func TestTurnCacheStaysWithinItsLimit(t *testing.T) {
	c := newTurnCache(100)
	for i := range 10 {
		c.add(fmt.Sprint("/h/s/", i), []Activity{{ID: "a"}}, 30)
	}
	if c.size > 100 || len(c.items) != 3 {
		t.Fatalf("size %d items %d", c.size, len(c.items))
	}
	c.add("/h/s/big", nil, 1000)
	if c.items["/h/s/big"] != nil {
		t.Fatal("cached an entry larger than the cache")
	}
	c.drop("/h/s")
	if len(c.items) != 0 || c.size != 0 {
		t.Fatal("drop kept entries")
	}
}

// The turn's file is written but state.json cannot be: the turn stays running with its steps.
func TestAFailedFinishingSaveKeepsTheSteps(t *testing.T) {
	s, path := openTemp(t)
	tk, _ := s.Create("flaky disk")
	s.UpdateStatus(tk.ID, StatusRunning, "")
	step(t, s, tk.ID, "c1", ActivityCompleted, "kept")
	dir := filepath.Dir(path)
	os.Chmod(dir, 0o500) // state.json cannot be replaced; history/<session> still can be written
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	if _, err := s.UpdateStatus(tk.ID, StatusSucceeded, ""); err == nil {
		t.Fatal("finishing saved on a read-only folder")
	}
	os.Chmod(dir, 0o700)
	got, _ := s.Get(tk.ID)
	if acts := s.Activities(tk.ID); got.Status != StatusRunning || len(acts) != 1 || acts[0].Text != "kept" {
		t.Fatalf("%s %+v", got.Status, acts)
	}
	if _, err := s.UpdateStatus(tk.ID, StatusSucceeded, ""); err != nil {
		t.Fatal(err)
	}
	if acts := s.Activities(tk.ID); len(acts) != 1 {
		t.Fatalf("after retry %+v", acts)
	}
}
