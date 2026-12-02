package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/xrdavies/mobd/internal/desktop"
	"github.com/xrdavies/mobd/internal/task"
)

func TestConversationWorkdirAPI(t *testing.T) {
	s, fallback := fakeCodexServer(t, `cat > /dev/null
pwd > cwd.txt
printf '%s\n' '{"type":"thread.started","thread_id":"native"}' '{"type":"item.completed","item":{"id":"m","type":"agent_message","text":"ok"}}' '{"type":"turn.completed"}'
`)
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(task.CreateRequest{Prompt: "hello", Workdir: work})
	first := postTask(t, s, string(body))
	for _, tk := range []task.Task{first, {}} {
		if tk.ID == "" {
			body, _ = json.Marshal(task.CreateRequest{Prompt: "again", SessionID: first.SessionID})
			tk = postTask(t, s, string(body))
		}
		got := waitTask(t, s, tk.ID)
		if got.Status != task.StatusSucceeded || got.Workdir != work {
			t.Fatalf("turn %+v", got)
		}
		cwd, err := os.ReadFile(filepath.Join(work, "cwd.txt"))
		if err != nil || string(cwd) != work+"\n" {
			t.Fatalf("cwd %q: %v", cwd, err)
		}
	}
	session, _, _, err := s.store.Session(first.SessionID)
	if err != nil || session.Workdir != work || session.ResumeID != "native" {
		t.Fatalf("session %+v: %v", session, err)
	}
	for _, method := range []string{http.MethodPost, http.MethodPatch} {
		url := "/sessions/" + first.SessionID
		payload := map[string]string{"workdir": work}
		if method == http.MethodPost {
			url = "/tasks"
			payload["sessionId"], payload["prompt"] = first.SessionID, "change folder"
		}
		body, _ := json.Marshal(payload)
		if rr := doJSON(t, s, method, url, string(body)); rr.Code != http.StatusBadRequest {
			t.Fatalf("%s workdir update: %d %s", method, rr.Code, rr.Body.String())
		}
	}
	plain := postTask(t, s, `{"prompt":"default folder"}`)
	if got := waitTask(t, s, plain.ID); got.Status != task.StatusSucceeded || got.Workdir != "" {
		t.Fatalf("default turn %+v", got)
	}
	if _, err := os.Stat(filepath.Join(fallback, "cwd.txt")); err != nil {
		t.Fatal("default working directory changed:", err)
	}
}

func TestWorkdirValidation(t *testing.T) {
	s := testServer(t, "")
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"relative", "~/project", filepath.Join(dir, "missing"), file} {
		body, _ := json.Marshal(task.CreateRequest{Prompt: "invalid", Workdir: path})
		if rr := doJSON(t, s, http.MethodPost, "/tasks", string(body)); rr.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", path, rr.Code, rr.Body.String())
		}
	}
	if len(s.store.ListSessions(nil)) != 0 {
		t.Fatal("invalid paths created conversations")
	}
	if _, _, err := s.runOptions(&task.Task{Workdir: filepath.Join(dir, "missing")}, desktop.TurnEnv{}); err == nil {
		t.Fatal("unavailable folder accepted at execution")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	want, _ := filepath.EvalSymlinks(dir)
	if got, err := validateWorkdir(link); err != nil || got != want {
		t.Fatalf("resolved folder %q, want %q: %v", got, want, err)
	}
	project := filepath.Join(want, "project")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(project, project+"-saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(want, project); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.runOptions(&task.Task{Workdir: project}, desktop.TurnEnv{}); err == nil {
		t.Fatal("retargeted conversation folder accepted at execution")
	}
}
