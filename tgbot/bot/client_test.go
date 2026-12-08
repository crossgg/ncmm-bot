package bot

import (
	"errors"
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

func TestNormalizeTokenAndProxy(t *testing.T) {
	if got := normalizeBotToken("bot123456:ABC-xyz"); got != "123456:ABC-xyz" {
		t.Fatalf("normalizeBotToken = %q", got)
	}
	if got := normalizeBotToken("123456:ABC-xyz"); got != "123456:ABC-xyz" {
		t.Fatalf("normalizeBotToken = %q", got)
	}

	if got, u, err := normalizeProxyURL("127.0.0.1:7890"); err != nil || u == nil || got != "http://127.0.0.1:7890" {
		t.Fatalf("normalizeProxyURL bare host = (%q, %v, %v)", got, u, err)
	}
	if got, u, err := normalizeProxyURL("socks5://127.0.0.1:7891"); err != nil || u == nil || got != "socks5://127.0.0.1:7891" {
		t.Fatalf("normalizeProxyURL socks5 = (%q, %v, %v)", got, u, err)
	}
	if _, _, err := normalizeProxyURL("ftp://127.0.0.1:21"); err == nil {
		t.Fatal("expected error for unsupported proxy scheme")
	}

	if msg := FormatFriendlyError(errors.New("Forbidden: bot can't initiate conversation with a user")); !strings.Contains(msg, "Start") {
		t.Fatalf("expected friendly Start hint, got: %s", msg)
	}
}
