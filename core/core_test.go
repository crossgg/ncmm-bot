package botcore

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseAdminIDsAndIsAdmin(t *testing.T) {
	raw := " user_a, user_b，user_c; user_a\nuser_d "
	got := ParseAdminIDs(raw)
	want := []string{"user_a", "user_b", "user_c", "user_d"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseAdminIDs = %v, want %v", got, want)
	}
	if !IsAdmin(raw, "user_c") {
		t.Fatalf("expected user_c to be admin")
	}
	if IsAdmin(raw, "outsider") {
		t.Fatalf("expected outsider not to be admin")
	}
}

func TestParseRunArgs(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"/run", []string{"task"}},
		{"/run task", []string{"task"}},
		{"/run fast", []string{"task", "--only-fast"}},
		{"/run slow", []string{"task", "--only-slow"}},
		{"/run sign", []string{"sign"}},
		{"/run yunbei --tasks chest,rain", []string{"yunbei", "--tasks", "chest,rain"}},
		{"/run fans", []string{"fansgroup"}},
		{"/run vip-gift", []string{"vip-member-gift"}},
		{"/run --sign --only-fast", []string{"task", "--sign", "--only-fast"}},
	}
	for _, tt := range tests {
		got, err := ParseRunArgs(tt.in)
		if err != nil {
			t.Fatalf("ParseRunArgs(%q) err: %v", tt.in, err)
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("ParseRunArgs(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestParseYunbeiArgs(t *testing.T) {
	home := t.TempDir()
	got, err := ParseYunbeiArgs("/yunbei chest,rain fan1.json", home)
	if err != nil {
		t.Fatal(err)
	}
	wantCookie := filepath.Clean(filepath.Join(home, "fan1.json"))
	want := []string{"yunbei", "--tasks", "chest,rain", "--cookie-file", wantCookie}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseYunbeiArgs = %v, want %v", got, want)
	}

	gotFlags, err := ParseYunbeiArgs("/yunbei --tasks rain", home)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotFlags, []string{"yunbei", "--tasks", "rain"}) {
		t.Fatalf("ParseYunbeiArgs flags = %v", gotFlags)
	}
}

func TestParsePhoneArgs(t *testing.T) {
	tests := []struct {
		input      string
		wantPhone  string
		wantCtcode int64
		wantMode   string
		wantTarget string
		wantErr    bool
	}{
		{"/phone 13800138000", "13800138000", 86, "ios", "", false},
		{"/phone 13800138000 main --mode pc", "13800138000", 86, "pc", "main", false},
		{"/phone +85298765432 fan1.json", "98765432", 852, "ios", "fan1.json", false},
		{"/phone 13800138000 --mode=web", "", 0, "", "", true},
		{"/phone", "", 0, "", "", true},
	}
	for _, tt := range tests {
		p, cc, mode, target, err := ParsePhoneArgs(tt.input)
		if (err != nil) != tt.wantErr {
			t.Fatalf("ParsePhoneArgs(%q) err=%v wantErr=%v", tt.input, err, tt.wantErr)
		}
		if !tt.wantErr {
			if p != tt.wantPhone || cc != tt.wantCtcode || mode != tt.wantMode || target != tt.wantTarget {
				t.Errorf("ParsePhoneArgs(%q) = (%q,%d,%q,%q), want (%q,%d,%q,%q)",
					tt.input, p, cc, mode, target, tt.wantPhone, tt.wantCtcode, tt.wantMode, tt.wantTarget)
			}
		}
	}
}

func TestCheckBlockedExecArgs(t *testing.T) {
	if msg := checkBlockedExecArgs([]string{"auth", "reset-password"}); msg == "" {
		t.Fatal("expected auth to be blocked")
	}
	if msg := checkBlockedExecArgs([]string{"web"}); msg == "" {
		t.Fatal("expected web to be blocked")
	}
	if msg := checkBlockedExecArgs([]string{"login", "phone", "13800138000", "--mode", "web"}); msg == "" {
		t.Fatal("expected login phone --mode web to be blocked")
	}
	if msg := checkBlockedExecArgs([]string{"yunbei", "--tasks", "chest,rain"}); msg != "" {
		t.Fatalf("expected yunbei to be allowed, got: %s", msg)
	}
}

func TestSyncHostNotifyMultiBotCoexistence(t *testing.T) {
	home := t.TempDir()
	notifyPath := filepath.Join(home, "notify.yaml")
	initial := `# 用户自定义通知
webhook:
  enabled: true
  url: "https://user-custom.example.com/hook"
  method: POST

bark:
  enabled: true
  key: "my-bark-key"
`
	if err := os.WriteFile(notifyPath, []byte(initial), 0644); err != nil {
		t.Fatal(err)
	}

	if err := SyncHostNotify(home, "qqbot", 5606, true); err != nil {
		t.Fatal(err)
	}
	if err := SyncHostNotify(home, "tgbot", 5607, true); err != nil {
		t.Fatal(err)
	}
	if err := SyncHostNotify(home, "feishu", 5608, true); err != nil {
		t.Fatal(err)
	}
	// 停用 tgbot 不影响 qqbot、feishu 及用户自定义 webhook
	if err := SyncHostNotify(home, "tgbot", 5607, false); err != nil {
		t.Fatal(err)
	}

	outBytes, err := os.ReadFile(notifyPath)
	if err != nil {
		t.Fatal(err)
	}
	out := string(outBytes)

	if !strings.Contains(out, "https://user-custom.example.com/hook") {
		t.Fatalf("user custom webhook was overwritten:\n%s", out)
	}
	if !strings.Contains(out, "my-bark-key") {
		t.Fatalf("bark config lost:\n%s", out)
	}
	if !strings.Contains(out, "http://127.0.0.1:5606/notify") ||
		!strings.Contains(out, "http://127.0.0.1:5607/notify") ||
		!strings.Contains(out, "http://127.0.0.1:5608/notify") {
		t.Fatalf("expected all 3 bot webhook entries:\n%s", out)
	}
	if !strings.Contains(out, "# 用户自定义通知") {
		t.Fatalf("comment lost:\n%s", out)
	}
}

type mockTestAdapter struct {
	name    string
	idLabel string
	policy  AuthPolicy
	replies []string
}

func (m *mockTestAdapter) PlatformName() string      { return m.name }
func (m *mockTestAdapter) IDLabel() string           { return m.idLabel }
func (m *mockTestAdapter) EmphasizeFileUpload() bool { return false }
func (m *mockTestAdapter) AuthPolicy() AuthPolicy    { return m.policy }
func (m *mockTestAdapter) SendMessage(ctx context.Context, targetID, text string, opts ReplyOptions) error {
	m.replies = append(m.replies, targetID+":"+text)
	return nil
}
func (m *mockTestAdapter) SendQRCode(ctx context.Context, targetID string, qr QRCodePrompt, replyToID string) error {
	return nil
}
func (m *mockTestAdapter) SendNotify(ctx context.Context, targetID string, payload NotifyPayload) error {
	return nil
}

type mockTestStore struct {
	adminIDs string
}

func (s *mockTestStore) GetHostConfig() HostConfig { return HostConfig{AdminIDs: s.adminIDs} }
func (s *mockTestStore) SaveAdminIDs(ids string) error {
	s.adminIDs = ids
	return nil
}

func TestAuthPoliciesAcrossPlatforms(t *testing.T) {
	ctx := context.Background()

	// 1. Telegram TG-B: 未填管理员完全不对话，禁用 /bind，陌生人静默忽略
	tgAdapter := &mockTestAdapter{
		name: "Telegram", idLabel: "Chat ID",
		policy: AuthPolicy{AllowUnboundChat: false, AutoBindOnFirstMessage: false, AllowBindCommand: false, SilentIgnoreUnauthorized: true},
	}
	tgStore := &mockTestStore{}
	tgHandler := NewHandler(tgAdapter, tgStore)

	for _, cmd := range []string{"/start", "/help", "/myid", "/bind"} {
		tgHandler.HandleMessage(ctx, &IncomingMessage{SenderID: "123456", Text: cmd, ChatType: "private"})
	}
	if len(tgAdapter.replies) != 0 {
		t.Fatalf("TG-B unbound must stay completely silent, got replies: %v", tgAdapter.replies)
	}
	if tgStore.adminIDs != "" {
		t.Fatalf("TG-B must not allow /bind, got adminIDs=%q", tgStore.adminIDs)
	}

	// 填好管理员后：陌生人静默，管理员可正常对话，/bind 不生效
	tgStore.adminIDs = "5123456"
	tgHandler.HandleMessage(ctx, &IncomingMessage{SenderID: "999999", Text: "/start", ChatType: "private"})
	if len(tgAdapter.replies) != 0 {
		t.Fatalf("TG-B stranger must be silently ignored, got: %v", tgAdapter.replies)
	}
	tgHandler.HandleMessage(ctx, &IncomingMessage{SenderID: "5123456", Text: "/start", ChatType: "private"})
	if len(tgAdapter.replies) != 1 || !strings.Contains(tgAdapter.replies[0], "功能菜单") {
		t.Fatalf("TG-B admin /start failed: %v", tgAdapter.replies)
	}
	tgAdapter.replies = nil
	tgHandler.HandleMessage(ctx, &IncomingMessage{SenderID: "5123456", Text: "/bind", ChatType: "private"})
	if len(tgAdapter.replies) != 1 || !strings.Contains(tgAdapter.replies[0], "未识别的指令") {
		t.Fatalf("TG-B /bind should be disabled, got: %v", tgAdapter.replies)
	}

	// 2. Feishu 飞书-A: 未填 ID 可开箱直接对话，首次自动记住推送目标，且兼容 oc_ 对话 ID 鉴权
	fsAdapter := &mockTestAdapter{
		name: "飞书", idLabel: "Open ID",
		policy: AuthPolicy{AllowUnboundChat: true, AutoBindOnFirstMessage: true, AllowBindCommand: false, SilentIgnoreUnauthorized: false},
	}
	fsStore := &mockTestStore{}
	fsHandler := NewHandler(fsAdapter, fsStore)
	fsHandler.HandleMessage(ctx, &IncomingMessage{SenderID: "ou_user1", ChatID: "oc_chat1", Text: "/help", ChatType: "p2p"})
	if fsStore.adminIDs != "ou_user1" {
		t.Fatalf("Feishu-A expected auto-bound ou_user1, got %q", fsStore.adminIDs)
	}
	if len(fsAdapter.replies) < 2 || !strings.Contains(fsAdapter.replies[len(fsAdapter.replies)-1], "功能菜单") {
		t.Fatalf("Feishu-A expected auto-bound notice + help menu, got: %v", fsAdapter.replies)
	}

	// 飞书手动填 oc_ 对话 ID 时同样鉴权通过
	fsAdapter.replies = nil
	fsStore.adminIDs = "oc_chat1"
	fsHandler.HandleMessage(ctx, &IncomingMessage{SenderID: "ou_other", ChatID: "oc_chat1", Text: "/help", ChatType: "p2p"})
	if len(fsAdapter.replies) != 1 || !strings.Contains(fsAdapter.replies[0], "功能菜单") {
		t.Fatalf("Feishu-A chat_id (oc_) auth failed: %v", fsAdapter.replies)
	}
}
