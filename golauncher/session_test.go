package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func at(clock string) time.Time {
	t, err := time.ParseInLocation(time.DateTime, "2026-12-19 "+clock, time.Local)
	if err != nil {
		panic(err)
	}
	return t
}

func TestReportWindowFollowsTheLastSession(t *testing.T) {
	old := playSession{"host", at("10:00:00"), at("11:00:00")}
	broke := playSession{"guest", at("14:00:00"), at("14:20:00")}
	retry := playSession{"guest", at("14:21:00"), at("14:21:30")}
	now := at("15:00:00")
	for _, tc := range []struct {
		list     []playSession
		from, to time.Time
	}{
		{[]playSession{old, broke}, broke.Start, broke.End},
		{[]playSession{old, broke, retry}, broke.Start, retry.End},                       // a failed rejoin keeps the evidence
		{[]playSession{old, {"host", at("14:30:00"), time.Time{}}}, at("14:30:00"), now}, // still running
	} {
		if from, to, ok := reportWindow(tc.list, now); !ok || !from.Equal(tc.from) || !to.Equal(tc.to) {
			t.Errorf("%v: %v %v", tc.list, from, to)
		}
	}
	if _, _, ok := reportWindow(nil, now); ok {
		t.Error("no session yet")
	}
}

func TestSessionSurvivesLauncherRestart(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	a := NewApp("", "")
	a.beginSession("host") // and then the launcher is killed
	b := NewApp("", "")
	if len(b.sessions) != 1 || b.sessions[0].End.IsZero() || b.sessions[0].Role != "host" {
		t.Fatalf("%+v", b.sessions)
	}
	b.beginSession("guest")
	b.endSession("host") // stopping servers must not close a guest session
	if !b.sessions[1].End.IsZero() {
		t.Fatal("wrong role closed the session")
	}
	b.endSession("guest")
	if b.sessions[1].End.IsZero() {
		t.Fatal("session stayed open")
	}
}

func TestReportContainsOnlyThisSessionAndHidesPeople(t *testing.T) {
	root := t.TempDir()
	t.Setenv("APPDATA", filepath.Join(root, "appdata"))
	write := func(path, modified string, lines ...string) {
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\r\n")+"\r\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(path, at(modified), at(modified))
	}
	logs := filepath.Join(root, "Logs")
	crashed := []string{"13:59:59 - [COOP] onceki dunya", "14:14:30 - WARNING: gurultu",
		"14:15:01 - [COOP] KATILDI: player no=2, ad=ALICIM280, uid=3537736, ip=198.51.100.7, wse2=1158",
		"14:15:02 - ChatPlayer: merhaba ozel mesaj", "14:15:03 - set_pass_admin gizlisifre [COOP]",
		"14:15:04 - [COOP] DIYALOG: ALICIM280 -> Lord", "14:15:05 - [COOP] ALICIM2800 baska",
		// v56b: since v46 the servers write the name of the character, KATILDI no longer says it
		"14:15:06 - [COOP]   -> #6 Mac Kukus [ip=127.0.0.1]: ping=89ms, durum=2", "14:15:07 - [COOP] SAVAS_DESTEK: id=#1 slot=2 parti=Mac Kukus taraf=0",
		"14:15:08 - [COOP] MENU_AC: player_no=6 (Uzun Mehmet) -> Yalen", "14:15:09 - [COOP] HARITA_ETKILESIM: Uzun Mehmet <-> Haydutlar"}
	for i := 0; i < 100; i++ {
		crashed = append(crashed, fmt.Sprintf("14:16:%02d - SCRIPT ERROR: Invalid Party ID: %d", i%60, i))
	}
	crashed = append(crashed, "14:19:09 - EXCEPTION_ACCESS_VIOLATION (0xC0000005)", "14:19:09 - - 0x7FF6 server.exe+0x140085B90")
	write(filepath.Join(logs, "coopx_campaign_server_19.12.2026_14.19.09_crash.txt"), "14:19:10", crashed...)
	write(filepath.Join(logs, campaignLogFile), "14:25:00", "14:19:30 - [COOP] HAZIR: kurtarma sonrasi", "14:25:00 - [COOP] KAYIT: x")
	write(filepath.Join(logs, battleLogFile(0)), "14:20:00", "14:20:00 - Starting map multi_scene_7")
	write(filepath.Join(logs, "coopx_battle_0_copy.log"), "14:20:00", "14:20:00 - Starting map multi_scene_7")
	write(filepath.Join(logs, "coopx_campaign_server_18.12.2026_22.35.06_crash.txt"), "12:00:00", "14:16:00 - [COOP] dunku cokme")
	write(filepath.Join(root, clientLogFile), "14:25:10", "14:15:00 - Launching game...", "14:15:01 - Loading textures")
	write(filepath.Join(root, "appdata", settingsFolderName, "launcher.log"), "14:25:20",
		"[14:16:00] tarihsiz eski satir", "[2026-12-18 14:16:00] dunku satir",
		"[2026-12-19 14:16:00] [AUTH] Oyuncu dogrulandi: 76561198000000001", "[2026-12-19 14:17:00] yol "+root+`\x C:\Users\Ahmet Can\AppData`)

	a := &App{root: root, steam: newSteam(), diagnosticID: "t", sessions: []playSession{{"host", at("14:14:20"), at("14:25:05")}}}
	a.steam.Init("")
	w := httptest.NewRecorder()
	a.serveDiagnostics(w, httptest.NewRequest(http.MethodGet, "/api/diagnostics", nil))
	body := w.Body.String()
	for _, want := range []string{"Role: host", "Oyuncu1", "EXCEPTION_ACCESS_VIOLATION", "exe+0x140085B90", "kurtarma sonrasi",
		"(70 tekrarlanan hata satiri atlandi)", "Starting map multi_scene_7", "Launching game", "Steam1", "<Warband>", "<kullanici>", "ALICIM2800 baska"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, private := range []string{"onceki dunya", "dunku", "tarihsiz", "gurultu", "merhaba", "gizlisifre", "3537736", "198.51", "7656119", "Ahmet", root, "ALICIM280 ", "Loading textures", "Kukus", "Mehmet"} {
		if strings.Contains(body, private) {
			t.Errorf("leaked or unrelated: %q", private)
		}
	}
	if strings.Count(body, "Starting map multi_scene_7") != 1 {
		t.Error("an identical log copy was exported twice")
	}
	if strings.Index(body, "EXCEPTION_ACCESS") > strings.Index(body, "kurtarma sonrasi") {
		t.Error("logs are not in time order")
	}
	if got := w.Header().Get("Content-Disposition"); !strings.Contains(got, "warband-coopx-rapor-host-20261219-1414.txt") {
		t.Error(got)
	}
	if t.Failed() {
		t.Log(body)
	}
}

func TestLogLinesAfterMidnight(t *testing.T) {
	modified := at("00:30:00")
	log := "23:50:00 - [COOP] gece once\n00:10:00 - [COOP] gece sonra\n"
	got := sessionLines(strings.NewReader(log), modified, modified.Add(-time.Hour), modified)
	if len(got) != 2 {
		t.Fatalf("%q", got)
	}
}

func TestPrepareServerLogs(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "Logs")
	if err := prepareServerLogs(root); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("fresh Logs: %v %v", entries, err)
	}
	path := filepath.Join(dir, campaignLogFile)
	if err := os.WriteFile(path, []byte("previous"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepareServerLogs(root); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "previous" {
		t.Fatal("existing log changed")
	}
	blocked := t.TempDir()
	if err := os.WriteFile(filepath.Join(blocked, "Logs"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepareServerLogs(blocked); err == nil {
		t.Fatal("accepted a file in place of the log directory")
	}
}

func TestOldServerLogsAreKept(t *testing.T) {
	root := t.TempDir()
	logs := filepath.Join(root, "Logs")
	os.MkdirAll(logs, 0o755)
	name := campaignLogFile
	start := time.Date(2026, 12, 20, 15, 0, 0, 0, time.Local)
	for i := 0; i < oldLogSessions+3; i++ {
		when := start.Add(time.Duration(i) * time.Minute)
		os.WriteFile(filepath.Join(logs, name), []byte(fmt.Sprintf("oda %d", i)), 0o644)
		os.Chtimes(filepath.Join(logs, name), when, when)
		archiveLogs(root, when.Add(time.Second), func(s string) { t.Error(s) }, name, battleLogFile(0))
	}
	if _, err := os.Stat(filepath.Join(logs, name)); !os.IsNotExist(err) {
		t.Error("the old log is still in the way")
	}
	kept, _ := filepath.Glob(filepath.Join(logs, oldLogDir, "*"))
	if len(kept) != oldLogSessions {
		t.Fatalf("%d copies", len(kept))
	}
	data, _ := os.ReadFile(kept[len(kept)-1])
	if string(data) != fmt.Sprintf("oda %d", oldLogSessions+2) || !strings.Contains(kept[0], "2026-12-20_15.03.00_") {
		t.Errorf("wrong copies: %q %q", data, kept[0])
	}
}
