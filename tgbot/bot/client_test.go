package bot

import (
	"strings"
	"testing"
)

func TestNormalizeAPIHost(t *testing.T) {
	if got := normalizeAPIHost(""); got != DefaultAPIHost {
		t.Fatalf("got %q", got)
	}
	if got := normalizeAPIHost("tg.example.com/"); got != "https://tg.example.com" {
		t.Fatalf("got %q", got)
	}
	if got := normalizeAPIHost("http://127.0.0.1:8081/"); got != "http://127.0.0.1:8081" {
		t.Fatalf("got %q", got)
	}
}

func TestSplitMessageChunks(t *testing.T) {
	short := "hello"
	if got := splitMessageChunks(short, 10); len(got) != 1 || got[0] != short {
		t.Fatalf("short split failed: %v", got)
	}
	long := strings.Repeat("a", 50) + "\n" + strings.Repeat("b", 50)
	chunks := splitMessageChunks(long, 60)
	if len(chunks) != 2 {
		t.Fatalf("expected 2 chunks, got %d", len(chunks))
	}
	if strings.Join(chunks, "") != long {
		t.Fatalf("joined chunks mismatch")
	}
}
