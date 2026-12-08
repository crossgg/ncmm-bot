package bot

import (
	"encoding/json"
	"strings"
	"testing"

	lark "github.com/larksuite/oapi-sdk-go/v3"
)

func TestResolveBaseURL(t *testing.T) {
	if got := ResolveBaseURL("feishu"); got != lark.FeishuBaseUrl {
		t.Fatalf("got %q, want %q", got, lark.FeishuBaseUrl)
	}
	if got := ResolveBaseURL("lark"); got != lark.LarkBaseUrl {
		t.Fatalf("got %q, want %q", got, lark.LarkBaseUrl)
	}
}

func TestBuildCardsValidJSON(t *testing.T) {
	card1 := BuildInfoCard("测试异常", "2026-12-06 12:00:00", "账号失效", "error")
	var m1 map[string]any
	if err := json.Unmarshal([]byte(card1), &m1); err != nil {
		t.Fatalf("BuildInfoCard invalid json: %v", err)
	}
	if !strings.Contains(card1, `"template":"red"`) {
		t.Fatalf("expected red header for error card: %s", card1)
	}

	card2 := BuildQRCodeCard("主账号", "https://music.163.com/st/platform/scanlogin?codekey=abc&chainId=123", "img_v3_xxx")
	var m2 map[string]any
	if err := json.Unmarshal([]byte(card2), &m2); err != nil {
		t.Fatalf("BuildQRCodeCard invalid json: %v", err)
	}
	if !strings.Contains(card2, `"img_key":"img_v3_xxx"`) || !strings.Contains(card2, "chainId=123") {
		t.Fatalf("expected image key and full url in QR card: %s", card2)
	}
}

func TestResolveReceiveIDType(t *testing.T) {
	if got := ResolveReceiveIDType("ou_12345"); got != "open_id" {
		t.Fatalf("got %q, want open_id", got)
	}
	if got := ResolveReceiveIDType("oc_98765"); got != "chat_id" {
		t.Fatalf("got %q, want chat_id", got)
	}
	if got := ResolveReceiveIDType("on_abcde"); got != "union_id" {
		t.Fatalf("got %q, want union_id", got)
	}
}
