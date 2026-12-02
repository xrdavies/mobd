package task

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestWorkdirPersistsAndReachesCollaboration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	first, err := s.CreateTurnWith("", "project", TurnOptions{Workdir: work})
	if err != nil {
		t.Fatal(err)
	}
	finish(t, s, first)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	again, err := s.CreateTurn(first.SessionID, "continue")
	if err != nil || again.Workdir != work {
		t.Fatalf("resumed %+v: %v", again, err)
	}
	finish(t, s, again)
	if _, err := s.CreateTurnWith(first.SessionID, "change", TurnOptions{Workdir: work}); !errors.Is(err, ErrWorkdirImmutable) {
		t.Fatal("turn changed workdir:", err)
	}
	if _, err := s.UpdateSession(first.SessionID, SessionPatch{Workdir: &work}); !errors.Is(err, ErrWorkdirImmutable) {
		t.Fatal("patch changed workdir:", err)
	}
	from := idleConversation(t, s, "coordinator")
	requester := running(t, s, from, TurnOptions{Mentions: []string{first.SessionID}})
	if _, err := s.SendRequest(requester.ID, first.SessionID, "work in your project"); err != nil {
		t.Fatal(err)
	}
	turns, err := s.DeliverInbox()
	if err != nil || len(turns) != 1 || turns[0].Workdir != work {
		t.Fatalf("collaboration turns %+v: %v", turns, err)
	}
}
