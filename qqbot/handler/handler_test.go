package handler

import (
	"reflect"
	"testing"

	botcore "github.com/crossgg/ncmm-bot/core"
)

func TestParsePhoneArgs(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		wantPhone  string
		wantCtcode int64
		wantMode   string
		wantTarget string
		wantErr    bool
	}{
		{"simple phone", "/phone 13800138000", "13800138000", 86, "ios", "", false},
		{"phone with main target", "/phone 13800138000 main", "13800138000", 86, "ios", "main", false},
		{"phone with pc mode", "/phone 13800138000 fan1.json --mode pc", "13800138000", 86, "pc", "fan1.json", false},
		{"international prefix +852", "/phone +85298765432", "98765432", 852, "ios", "", false},
		{"explicit --ctcode flag", "/phone 13800138000 --ctcode 852 main", "13800138000", 852, "ios", "main", false},
		{"login phone alias prefix", "/login phone 13800138000 fan1.json", "13800138000", 86, "ios", "fan1.json", false},
		{"empty input", "/phone", "", 0, "", "", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			phone, ctcode, mode, target, err := botcore.ParsePhoneArgs(tt.input)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ParsePhoneArgs() error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr {
				if phone != tt.wantPhone || ctcode != tt.wantCtcode || mode != tt.wantMode || target != tt.wantTarget {
					t.Errorf("got (%q,%d,%q,%q), want (%q,%d,%q,%q)",
						phone, ctcode, mode, target, tt.wantPhone, tt.wantCtcode, tt.wantMode, tt.wantTarget)
				}
			}
		})
	}
}

func TestParseRunArgs(t *testing.T) {
	got, err := botcore.ParseRunArgs("/run sign")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"sign"}) {
		t.Fatalf("got %v, want [sign]", got)
	}
	got2, err := botcore.ParseRunArgs("/run task")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got2, []string{"task"}) {
		t.Fatalf("got %v, want [task]", got2)
	}
}

func TestParseLoginResult(t *testing.T) {
	sampleOutput := "Some logs...\nNCMM_LOGIN_RESULT {\"uid\":888888,\"nickname\":\"网易听歌人\",\"accountPath\":\"${HOME}/cookie.json\",\"main\":true}\n"
	res, ok := botcore.ParseLoginResult(sampleOutput)
	if !ok || res.UID != 888888 || res.Nickname != "网易听歌人" || !res.Main {
		t.Fatalf("unexpected ParseLoginResult: ok=%v res=%+v", ok, res)
	}
}
