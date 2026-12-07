package botcore

import (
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
