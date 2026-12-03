package config

import (
	"os"
	"path/filepath"
	"testing"
)

// PowerShell 5 and older Notepad save UTF-8 with a byte-order mark.
func TestConfigWithByteOrderMark(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte("\xef\xbb\xbf{\"listen\": \"127.0.0.1:9999\"}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := Load([]string{"--config", path})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ListenAddr != "127.0.0.1:9999" {
		t.Fatalf("listen %q", cfg.ListenAddr)
	}
}
