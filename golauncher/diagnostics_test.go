package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiagnosticsOnlyExportsStructuredFields(t *testing.T) {
	raw := strings.Join([]string{
		"username=ExampleUser ip=198.51.100.10 token=secret",
		"[COOP-TRADE] offer=31 source=403 target=404 result=1 HELLO ExampleUser",
		"[COOP-PERF] stage=9 slot=1 bid=22 gen=3 t_ms=457 C:\\Users\\ExampleUser",
		"10:56:53 - [COOP-PERF] stage=7 slot=2 bid=23 gen=4 t ms=615 token=secret",
		"[YAMA] err_patch password=secret",
		"[COOP-PERF] stage=11 auth_ms=167 tunnel_ms=211 bound_ports=7 required_ports=7 sid=secret",
		"10:56:55 - [COOP-ENTRY] join recovered",
		"10:57:03 - [COOP-ENTRY] join retry",
	}, "\n")
	var output bytes.Buffer
	collectDiagnosticEvents(&output, strings.NewReader(raw))
	want := "trade result=1\nscene stage=9 worker=1 battle=22 generation=3 ms=457\n" +
		"local=10:56:53 scene stage=7 worker=2 battle=23 generation=4 ms=615\nclient_setup result=err_patch\n" +
		"tunnel stage=11 auth_ms=167 tunnel_ms=211 bound_ports=7 required_ports=7\n" +
		"local=10:56:55 campaign_entry event=join_recovered\n" +
		"local=10:57:03 campaign_entry event=join_retry\n"
	if output.String() != want {
		t.Fatalf("unexpected diagnostic output: %q", output.String())
	}
}

func TestIncidentExplainsRealStartupFailure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	root := filepath.Join(dir, "private-root")
	if err := os.MkdirAll(filepath.Join(root, "Logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, clientLogFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "Logs", campaignLogFile), []byte("ip=198.51.100.4 token=private\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &App{root: root, diagnosticRole: "host", diagnosticID: "test"}
	a.recordDiagnostic("campaign_process_started", 0)
	a.recordDiagnostic("steam_lobby_result", 3)
	a.fail("err_lobby_offline", "path", root)
	w := httptest.NewRecorder()
	a.serveDiagnostics(w, httptest.NewRequest(http.MethodGet, "/api/diagnostics", nil))
	body := w.Body.String()
	for _, want := range []string{"steam_lobby_result code=3", "err_lobby_offline", "client\nempty", "campaign\nno recognized events", "scene 0\nmissing"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, private := range []string{root, "198.51.100.4", "token="} {
		if strings.Contains(body, private) {
			t.Fatal("incident report exported private information")
		}
	}
}

func TestLocalUIRejectsForeignHostAndOrigin(t *testing.T) {
	h := localUI(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	for _, tc := range []struct {
		host, origin, site string
		want               int
	}{
		{uiAddr, "http://" + uiAddr, "same-origin", 204},
		{"external.invalid", "", "", 403},
		{uiAddr, "https://external.invalid", "", 403},
		{uiAddr, "", "cross-site", 403},
	} {
		r := httptest.NewRequest("GET", "/api/diagnostics", nil)
		r.Host = tc.host
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Sec-Fetch-Site", tc.site)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("host=%q origin=%q: got %d, want %d", tc.host, tc.origin, w.Code, tc.want)
		}
	}
}

func TestWorkshopFileAllowlist(t *testing.T) {
	for _, name := range []string{"../scripts.txt", "steam_api64.dll", "CoopCampaignLauncher.exe", "server/backup.sav", "server/secrets.ini", "WSE2/file.exe", "languages/../z_coop.csv", "languages/xx/z_coop.csv", "de/z_coop.csv"} {
		if validWorkshopPath(name) {
			t.Errorf("accepted unexpected Workshop file %q", name)
		}
	}
	for _, name := range []string{"scripts.txt", "map.txt", launcherExeName, "lua/coop/battle_ipc.lua", "languages/tr/strings.csv", "languages/cns/z_coop.csv", "languages/ru/z_coop.csv"} {
		if !validWorkshopPath(name) {
			t.Errorf("rejected Workshop file %q", name)
		}
	}
}

func TestConnectionMeasurementRedactsUnexpectedFields(t *testing.T) {
	raw := "12:00:00 - [COOP-LINK] stage=104 conn=3 slot=-1 bid=0 gen=0 kind=0 t_ms=1234 code=0 token=PRIVATE username=PrivateName\n"
	var output bytes.Buffer
	collectDiagnosticEvents(&output, strings.NewReader(raw))
	if got := output.String(); !strings.Contains(got, "stage=104 conn=3 slot=-1 bid=0 gen=0 kind=0 t_ms=1234 code=0") || strings.Contains(got, "PRIVATE") || strings.Contains(got, "PrivateName") {
		t.Fatalf("missing or unsafe client readiness measurement: %q", got)
	}
}

func TestClientLogCursorSkipsOldHandlesPartialAndTruncatedLogs(t *testing.T) {
	path := filepath.Join(t.TempDir(), clientLogFile)
	line := "[COOP-LINK] stage=104 conn=3 slot=-1 bid=0 gen=0 kind=0 t_ms=111 code=0\n"
	if err := os.WriteFile(path, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	cursor := newClientLogCursor(path)
	var events []string
	emit := func(fields string) { events = append(events, fields) }
	cursor.poll(path, emit)
	if len(events) != 0 {
		t.Fatal(events)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	second := strings.ReplaceAll(line, "111", "222")
	f.WriteString(second[:20])
	cursor.poll(path, emit)
	if len(events) != 0 {
		t.Fatal(events)
	}
	f.WriteString(second[20:])
	f.Close()
	cursor.poll(path, emit)
	cursor.poll(path, emit)
	if len(events) != 1 || !strings.Contains(events[0], "222") {
		t.Fatal(events)
	}
	third := strings.ReplaceAll(line, "111", "333")
	if err := os.WriteFile(path, []byte(third), 0600); err != nil {
		t.Fatal(err)
	}
	cursor.poll(path, emit)
	if len(events) != 2 || !strings.Contains(events[1], "333") {
		t.Fatal(events)
	}
}

func TestMeasurementReportOmitsRawSessionLines(t *testing.T) {
	root := t.TempDir()
	t.Setenv("APPDATA", filepath.Join(root, "appdata"))
	path := filepath.Join(root, clientLogFile)
	raw := "14:15:00 - [COOP] username=PrivateName ip=198.51.100.2\n" +
		"14:15:01 - [COOP-LINK] stage=104 conn=3 slot=-1 bid=0 gen=0 kind=0 t_ms=1234 code=0\n"
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at("14:15:02"), at("14:15:02")); err != nil {
		t.Fatal(err)
	}
	metric := clientMetricPath(root)
	if err := os.MkdirAll(filepath.Dir(metric), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metric, []byte("[2026-12-19 14:15:02] [COOP-LINK] stage=101 conn=3 slot=-1 bid=0 gen=0 kind=0 t_ms=1100 code=0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(metric, at("14:15:03"), at("14:15:03")); err != nil {
		t.Fatal(err)
	}
	a := &App{root: root, diagnosticRole: "guest", diagnosticID: "test", sessions: []playSession{{"guest", at("14:14:00"), at("14:16:00")}}}
	w := httptest.NewRecorder()
	a.serveDiagnostics(w, httptest.NewRequest(http.MethodGet, "/api/diagnostics?metrics=1", nil))
	if got := w.Body.String(); !strings.Contains(got, "stage=104") || !strings.Contains(got, "stage=101") || strings.Contains(got, "PrivateName") || strings.Contains(got, "198.51.100.2") {
		t.Fatal(got)
	}
}
