package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFeishuSyncHostNotify(t *testing.T) {
	dir := t.TempDir()
	autoTrue := true
	cfg := &Config{
		AutoNotify: &autoTrue,
		Port:       5608,
		NCMMHome:   dir,
	}
	if err := SyncHostNotify(cfg); err != nil {
		t.Fatalf("SyncHostNotify failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "notify.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	if !strings.Contains(s, "name: feishu") || !strings.Contains(s, "http://127.0.0.1:5608/notify") {
		t.Fatalf("unexpected notify.yaml:\n%s", s)
	}
}
