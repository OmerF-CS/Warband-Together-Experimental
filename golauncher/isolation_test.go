package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func buildExperimentalModuleFixture(t *testing.T, dir string) (map[string]string, string) {
	t.Helper()
	hashes := make(map[string]string, len(campaignModuleFiles))
	for _, name := range campaignModuleFiles {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		payload := "x1-fixture:" + name
		if name == "module.ini" {
			payload = fmt.Sprintf("module_version = %d\ncompatible_savegame_module_version = %d\n",
				campaignSaveVersion, campaignSaveVersion)
		}
		if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		hashes[name] = fileSHA256(path)
	}
	names := append([]string(nil), campaignModuleFiles...)
	sort.Strings(names)
	var canonical strings.Builder
	for _, name := range names {
		fmt.Fprintf(&canonical, "%s\n%s\n", name, hashes[name])
	}
	compatID := sha([]byte(canonical.String()))
	return hashes, compatID
}

func writeManifestFixture(t *testing.T, dir string, doc map[string]any) {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "build-manifest.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestExperimentalX1IdentityPortsAndUI(t *testing.T) {
	if modName != "CoopCampaignX" {
		t.Fatalf("modName = %q, want CoopCampaignX", modName)
	}
	if launcherExeName != "CoopCampaignXLauncher.exe" {
		t.Fatalf("launcherExeName = %q", launcherExeName)
	}
	if appVersion != "X1" || buildName != "X1" {
		t.Fatalf("appVersion=%q buildName=%q, want X1", appVersion, buildName)
	}
	if lobbyTagVal != "WARBAND_COOP_X1" || versionTag != "x1" || protocolVersion != 66 || manifestChannel != "experimental" {
		t.Fatalf("protocol identity = (%q, %q, %d, %q)", lobbyTagVal, versionTag, protocolVersion, manifestChannel)
	}
	if settingsFolderName != "WarbandCoopCampaignX" {
		t.Fatalf("settingsFolderName = %q", settingsFolderName)
	}
	if desktopShortcutName != "Warband Together Experimental X1.lnk" {
		t.Fatalf("desktopShortcutName = %q", desktopShortcutName)
	}
	if campaignLogFile != "coopx_campaign_server.log" || battleLogFile(0) != "coopx_battle_0.log" || clientLogFile != "rgl_coopx_log.txt" || battleServerName(0) != "CoopBattleX0" {
		t.Fatalf("logs/server names = (%q, %q, %q, %q)", campaignLogFile, battleLogFile(0), clientLogFile, battleServerName(0))
	}
	if oldLogDir == "eski" || !strings.Contains(oldLogDir, "coopx") {
		t.Fatalf("oldLogDir = %q must be isolated from stable eski", oldLogDir)
	}

	// Ports and player/battle limits stay unchanged from stable v66.
	if uiAddr != "127.0.0.1:7388" || lanPort != 7238 || serverPort != 7240 || battleSlots != 12 {
		t.Fatalf("ports/slots changed: ui=%q lan=%d server=%d slots=%d", uiAddr, lanPort, serverPort, battleSlots)
	}
	if ports := battlePorts(); len(ports) != 12 || ports[0] != 7241 || ports[11] != 7263 {
		t.Fatalf("unexpected battlePorts: %v", ports)
	}

	// Generated WSE2 binaries must not overwrite stable v66 patched executables or WSE2 originals.
	for _, pair := range [][2]string{
		{clientExe, "mb_warband_wse2_x64_coop5.exe"},
		{clientExe, origExe},
		{patchedServerExe, "mb_warband_wse2_dedicated_campaign_x64_coop.exe"},
		{patchedServerExe, serverExe},
		{patchedBattleExe, "mb_warband_wse2_dedicated_x64_coop.exe"},
		{patchedBattleExe, battleExe},
	} {
		if pair[0] == pair[1] {
			t.Fatalf("patched binary %q collides with %q", pair[0], pair[1])
		}
	}

	// UI HTML and all 9 locales must carry the Experimental X1 title.
	page, err := uiFS.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<title>Warband Together Experimental X1</title>", `<h1 data-t="title">Warband Together Experimental X1</h1>`} {
		if !strings.Contains(string(page), want) {
			t.Fatalf("ui/index.html missing %q", want)
		}
	}
	rawStrings, err := uiFS.ReadFile("ui/strings.json")
	if err != nil {
		t.Fatal(err)
	}
	var texts map[string]map[string]string
	if err := json.Unmarshal(rawStrings, &texts); err != nil {
		t.Fatal(err)
	}
	for _, lang := range append([]string{"pt"}, gameLanguages...) {
		if got := texts[lang]["title"]; got != "Warband Together Experimental X1" {
			t.Fatalf("ui/strings.json[%s].title = %q", lang, got)
		}
	}

	// /api/state exposes X1 version and build.
	t.Setenv("APPDATA", t.TempDir())
	app := NewApp("", "")
	mux := http.NewServeMux()
	registerAPI(mux, app)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	var state map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	if state["version"] != "X1" || state["build"] != "X1" {
		t.Fatalf("api/state version=%v build=%v", state["version"], state["build"])
	}
}

func TestSettingsAndWorldsIsolatedFromStable(t *testing.T) {
	root := t.TempDir()
	appdata := filepath.Join(root, "appdata")
	t.Setenv("APPDATA", appdata)

	// Populate stable v66 settings and legacy stable module settings.
	stableDir := filepath.Join(appdata, "WarbandCoopCampaign")
	if err := os.MkdirAll(stableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stableSettings := `{"lang":"de","direct":true,"lan":true,"worlds":[{"name":"StableWorld","slot":0}]}`
	if err := os.WriteFile(filepath.Join(stableDir, "settings.json"), []byte(stableSettings), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyStable := filepath.Join(root, "Modules", "CoopCampaign", "launcher")
	if err := os.MkdirAll(legacyStable, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyStable, "launcher_settings.json"), []byte(stableSettings), 0o644); err != nil {
		t.Fatal(err)
	}

	if got := filepath.Base(settingsDir()); got != "WarbandCoopCampaignX" {
		t.Fatalf("settingsDir base = %q", got)
	}
	s := loadSettings(root)
	if s.Direct || s.LAN || len(s.Worlds) != 1 || s.Worlds[0].Name != "CoopCampaignX" {
		t.Fatalf("X1 loaded stable settings: %+v", s)
	}
	s.Worlds[0].Name = "X1World"
	saveSettings(s)

	if _, err := os.Stat(filepath.Join(appdata, "WarbandCoopCampaignX", "settings.json")); err != nil {
		t.Fatalf("X1 settings not written to isolated folder: %v", err)
	}
	afterStable, err := os.ReadFile(filepath.Join(stableDir, "settings.json"))
	if err != nil || string(afterStable) != stableSettings {
		t.Fatalf("stable settings were modified: %q %v", afterStable, err)
	}
}

func TestManifestRequiresExperimentalChannelAndProtocol66(t *testing.T) {
	modDir := t.TempDir()
	hashes, compatID := buildExperimentalModuleFixture(t, modDir)

	// Valid experimental X1 manifest with protocol 66 passes.
	writeManifestFixture(t, modDir, map[string]any{
		"protocol":         66,
		"channel":          "experimental",
		"compatibility_id": compatID,
		"files":            hashes,
	})
	if got := campaignCompatibility(modDir); got != compatID {
		t.Fatalf("valid X1 manifest rejected: got %q, want %q", got, compatID)
	}

	// Production manifests (missing channel, wrong channel, wrong protocol, wrong compatibility_id) must be rejected.
	badCases := []struct {
		name string
		doc  map[string]any
	}{
		{"production-no-channel", map[string]any{"protocol": 66, "compatibility_id": compatID, "files": hashes}},
		{"stable-channel", map[string]any{"protocol": 66, "channel": "stable", "compatibility_id": compatID, "files": hashes}},
		{"uppercase-channel", map[string]any{"protocol": 66, "channel": "EXPERIMENTAL", "compatibility_id": compatID, "files": hashes}},
		{"wrong-protocol-65", map[string]any{"protocol": 65, "channel": "experimental", "compatibility_id": compatID, "files": hashes}},
		{"wrong-protocol-67", map[string]any{"protocol": 67, "channel": "experimental", "compatibility_id": compatID, "files": hashes}},
		{"wrong-compat-id", map[string]any{"protocol": 66, "channel": "experimental", "compatibility_id": strings.Repeat("a", 64), "files": hashes}},
	}
	for _, tc := range badCases {
		t.Run("compat-"+tc.name, func(t *testing.T) {
			writeManifestFixture(t, modDir, tc.doc)
			if verifyCampaignModule(modDir) {
				t.Fatalf("accepted invalid manifest %s", tc.name)
			}
		})
	}

	// Workshop sync must accept valid X1 manifest (including CoopCampaignXLauncher.exe) and reject production manifests or stable launcher exe.
	srcDir := t.TempDir()
	srcHashes, _ := buildExperimentalModuleFixture(t, srcDir)
	exePath := filepath.Join(srcDir, launcherExeName)
	if err := os.WriteFile(exePath, []byte("x1-launcher"), 0o600); err != nil {
		t.Fatal(err)
	}
	srcHashes[launcherExeName] = fileSHA256(exePath)

	// Production manifest (missing channel) rejected by syncWorkshopModule.
	writeManifestFixture(t, srcDir, map[string]any{"protocol": 66, "files": srcHashes})
	dstProd := filepath.Join(t.TempDir(), "Modules", modName)
	if _, err := syncWorkshopModule(srcDir, dstProd, func(string) {}); err == nil {
		t.Fatal("syncWorkshopModule accepted production manifest without channel")
	}
	if _, err := os.Stat(dstProd); err == nil {
		t.Fatal("rejected production manifest created module destination")
	}

	// Stable CoopCampaignLauncher.exe entry rejected even with experimental channel.
	badExeHashes := map[string]string{}
	for k, v := range srcHashes {
		badExeHashes[k] = v
	}
	delete(badExeHashes, launcherExeName)
	badExeHashes["CoopCampaignLauncher.exe"] = strings.Repeat("1", 64)
	writeManifestFixture(t, srcDir, map[string]any{"protocol": 66, "channel": "experimental", "files": badExeHashes})
	if _, err := syncWorkshopModule(srcDir, filepath.Join(t.TempDir(), "Modules", modName), func(string) {}); err == nil {
		t.Fatal("syncWorkshopModule accepted stable CoopCampaignLauncher.exe")
	}

	// Valid X1 manifest syncs cleanly into Modules/CoopCampaignX.
	writeManifestFixture(t, srcDir, map[string]any{"protocol": 66, "channel": "experimental", "files": srcHashes})
	dstOK := filepath.Join(t.TempDir(), "Modules", modName)
	if count, err := syncWorkshopModule(srcDir, dstOK, func(string) {}); err != nil || count == 0 {
		t.Fatalf("valid X1 syncWorkshopModule failed: count=%d err=%v", count, err)
	}
	if _, err := os.Stat(filepath.Join(dstOK, launcherExeName)); err == nil {
		t.Fatal("launcher exe should not be copied into Modules directory")
	}

	// prepareLocalNativeMap also validates channel=experimental and protocol=66 without altering Native.
	gameRoot := t.TempDir()
	nativeMap := filepath.Join(gameRoot, "Modules", "Native", "map.txt")
	if err := os.MkdirAll(filepath.Dir(nativeMap), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nativeMap, []byte("native-map-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	x1ModDir := filepath.Join(gameRoot, "Modules", modName)
	if err := os.MkdirAll(x1ModDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mapHash := fileSHA256(nativeMap)
	writeManifestFixture(t, x1ModDir, map[string]any{"protocol": 66, "files": map[string]string{"map.txt": mapHash}})
	if err := prepareLocalNativeMap(gameRoot); err == nil {
		t.Fatal("prepareLocalNativeMap accepted production manifest without channel")
	}
	writeManifestFixture(t, x1ModDir, map[string]any{"protocol": 66, "channel": "experimental", "files": map[string]string{"map.txt": mapHash}})
	if err := prepareLocalNativeMap(gameRoot); err != nil {
		t.Fatalf("prepareLocalNativeMap rejected valid X1 manifest: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(x1ModDir, "map.txt")); err != nil || string(got) != "native-map-data" {
		t.Fatalf("copied map mismatch: %q %v", got, err)
	}
}

type isolationSteam struct {
	fakeSteam
	lobbies      []Lobby
	data         map[uint64]map[string]string
	left         []uint64
	createdMax   int
	createdLobby uint64
}

func (s *isolationSteam) CreateLobby(maxMembers int) (uint64, int) {
	s.createdMax = maxMembers
	if s.createdLobby == 0 {
		s.createdLobby = 9001
	}
	if s.data == nil {
		s.data = map[uint64]map[string]string{}
	}
	s.data[s.createdLobby] = map[string]string{}
	return s.createdLobby, steamResultOK
}

func (s *isolationSteam) SetLobbyData(lobby uint64, key, val string) bool {
	if s.data == nil {
		s.data = map[uint64]map[string]string{}
	}
	if s.data[lobby] == nil {
		s.data[lobby] = map[string]string{}
	}
	s.data[lobby][key] = val
	return true
}

func (s *isolationSteam) LobbyData(lobby uint64, key string) string {
	if s.data == nil || s.data[lobby] == nil {
		return ""
	}
	return s.data[lobby][key]
}

func (s *isolationSteam) ListLobbies() []Lobby {
	return s.lobbies
}

func (s *isolationSteam) LeaveLobby(lobby uint64) {
	s.left = append(s.left, lobby)
}

func TestSteamDiscoveryAndJoinRejectStableV66(t *testing.T) {
	root := t.TempDir()
	t.Setenv("APPDATA", filepath.Join(root, "appdata"))
	if err := os.WriteFile(filepath.Join(root, clientExe), []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	modDir := filepath.Join(root, "Modules", modName)
	hashes, compatID := buildExperimentalModuleFixture(t, modDir)
	writeManifestFixture(t, modDir, map[string]any{
		"protocol":         protocolVersion,
		"channel":          manifestChannel,
		"compatibility_id": compatID,
		"files":            hashes,
	})
	token := strings.Repeat("b", 32)
	steam := &isolationSteam{
		lobbies: []Lobby{
			{LobbyID: 100, OwnerID: 2, Members: 1, MaxMembers: 16, Name: "Stable v66", HostName: "Host66", Version: "v66"},
			{LobbyID: 101, OwnerID: 3, Members: 1, MaxMembers: 16, Name: "Mixed Version", HostName: "HostMix", Version: "v66"},
			{LobbyID: 103, OwnerID: 4, Members: 2, MaxMembers: 16, Name: "Experimental X1", HostName: "HostX1", Version: "x1"},
		},
		data: map[uint64]map[string]string{
			100: {lobbyTagKey: "WARBAND_COOP_V1", "name": "Stable v66", "version": "v66", "compatibility": compatID, "room_token": token},
			101: {lobbyTagKey: "WARBAND_COOP_X1", "name": "Mixed Version", "version": "v66", "compatibility": compatID, "room_token": token},
			102: {lobbyTagKey: "WARBAND_COOP_V1", "name": "Stable Tag", "version": "x1", "compatibility": compatID, "room_token": token},
		},
	}
	_ = steam.Init(root)
	app := &App{root: root, steam: steam, diagnosticID: "test"}

	// Discovery filters out v66 lobbies and keeps only X1 lobbies.
	app.RefreshLobbies()
	if len(app.lobbies) != 1 || app.lobbies[0].LobbyID != 103 {
		t.Fatalf("unexpected discovered lobbies: %+v", app.lobbies)
	}

	// Direct invite / join against v66 tag or v66 version must fail and leave the lobby.
	for _, lobbyID := range []uint64{100, 101, 102} {
		beforeErrs := len(app.errors)
		beforeLeft := len(steam.left)
		if res := app.Join(lobbyID, ""); res != "error" {
			t.Fatalf("Join(%d) = %q, want error", lobbyID, res)
		}
		if len(steam.left) != beforeLeft+1 || steam.left[len(steam.left)-1] != lobbyID {
			t.Fatalf("Join(%d) did not leave rejected lobby: %v", lobbyID, steam.left)
		}
		if len(app.errors) != beforeErrs+1 || app.errors[len(app.errors)-1].Key != "err_lobby_version" {
			t.Fatalf("Join(%d) error = %+v", lobbyID, app.errors)
		}
	}

	// Host lobby creation publishes WARBAND_COOP_X1, version x1, and keeps max 16 players.
	app.hostCompatibility, app.hostRoomToken = compatID, token
	lid, code := app.createRoom("X1 Room", "")
	if lid == 0 || code != steamResultOK {
		t.Fatalf("createRoom failed: lid=%d code=%d", lid, code)
	}
	if steam.createdMax != 16 {
		t.Fatalf("lobby max members = %d, want 16", steam.createdMax)
	}
	if got := steam.LobbyData(lid, lobbyTagKey); got != "WARBAND_COOP_X1" {
		t.Fatalf("lobby tag = %q, want WARBAND_COOP_X1", got)
	}
	if got := steam.LobbyData(lid, "version"); got != "x1" {
		t.Fatalf("lobby version = %q, want x1", got)
	}
}

func TestTunnelAuthRejectsStableV66BothDirections(t *testing.T) {
	link := newSimulatedLink()
	host := NewHostTunnel(simulatedSteam{id: 1, link: link}, 1, "pw", nil, func(string) {})
	host.compatibility, host.room = "compat-x1", strings.Repeat("a", 32)

	// Stable v66 client attempting to authenticate with X1 host.
	v66Auth := fmt.Appendf(nil, "AUTH:v66\n%s\n%s\n%016x\n%s", host.compatibility, host.room, uint64(1), "pw")
	host.handleCtrl(2, v66Auth)
	replies := simulatedSteam{id: 2, link: link}.Receive(chCtrl, 8)
	if len(replies) != 1 || string(replies[0].Data) != "BAD_VERSION:x1" {
		t.Fatalf("expected BAD_VERSION:x1, got %+v", replies)
	}
	if host.authorized[2] {
		t.Fatal("X1 host authorized a v66 client")
	}

	// X1 client talking to a stable v66 host that answers BAD_VERSION:v66.
	link2 := newSimulatedLink()
	reservation := localSocket(t)
	port := localPort(reservation)
	reservation.Close()
	simulatedSteam{id: 1, link: link2}.Send(2, []byte("BAD_VERSION:v66"), chCtrl, true)
	client := NewClientTunnel(simulatedSteam{id: 2, link: link2}, 1, port, "pw", nil, func(string) {})
	if code, err := client.ConnectAndStart(time.Second); code != "bad_version" || err == nil || client.hostVersion != "v66" {
		t.Fatalf("client got code=%q err=%v hostVersion=%q", code, err, client.hostVersion)
	}
}

func TestLANDiscoveryRejectsStableV66BothDirections(t *testing.T) {
	if lanAsk == "WARBAND-TOGETHER-LAN?1" || lanAnswer == "WARBAND-TOGETHER-LAN!1" {
		t.Fatalf("LAN magic strings were not isolated: %q / %q", lanAsk, lanAnswer)
	}
	var calls atomic.Int32
	beacon, err := startLANBeacon("127.0.0.1:0", func() (Lobby, bool) {
		calls.Add(1)
		return Lobby{LobbyID: 55, OwnerID: 7, Members: 1, MaxMembers: 16, Name: "X1 LAN", HostName: "Host", Version: versionTag}, true
	})
	if err != nil {
		t.Fatal(err)
	}
	defer beacon.Close()

	// Stable v66 LAN query must be ignored by X1 beacon.
	conn, err := net.Dial("udp4", beacon.conn.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("WARBAND-TOGETHER-LAN?1"))
	_ = conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	buf := make([]byte, 512)
	if n, err := conn.Read(buf); err == nil {
		t.Fatalf("X1 beacon answered stable v66 LAN query: %q", buf[:n])
	}
	if calls.Load() != 0 {
		t.Fatalf("X1 beacon room callback invoked %d times for v66 query", calls.Load())
	}

	// Fake stable v66 responder (both old prefix and X1 prefix carrying version v66) must be ignored by X1 askLAN.
	v66Peer, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer v66Peer.Close()
	v66Body, _ := json.Marshal(Lobby{LobbyID: 77, OwnerID: 8, Members: 2, MaxMembers: 16, Name: "Stable LAN", HostName: "V66", Version: "v66"})
	go func() {
		in := make([]byte, 256)
		for {
			_, from, err := v66Peer.ReadFrom(in)
			if err != nil {
				return
			}
			_, _ = v66Peer.WriteTo(append([]byte("WARBAND-TOGETHER-LAN!1"), v66Body...), from)
			_, _ = v66Peer.WriteTo(append([]byte(lanAnswer), v66Body...), from)
		}
	}()
	rooms, err := askLAN([]*net.UDPAddr{v66Peer.LocalAddr().(*net.UDPAddr)}, 300*time.Millisecond)
	if err != nil || len(rooms) != 0 {
		t.Fatalf("X1 askLAN accepted v66 LAN answers: rooms=%+v err=%v", rooms, err)
	}

	// Genuine X1 beacon is discovered by X1 askLAN.
	rooms, err = askLAN([]*net.UDPAddr{beacon.conn.LocalAddr().(*net.UDPAddr)}, 400*time.Millisecond)
	if err != nil || len(rooms) != 1 || rooms[0].LobbyID != 55 || rooms[0].Version != "x1" {
		t.Fatalf("X1 askLAN did not discover X1 beacon: rooms=%+v err=%v", rooms, err)
	}
}

func TestIsolatedPathsStorageLogsAndBattleConfigs(t *testing.T) {
	root := t.TempDir()
	t.Setenv("APPDATA", filepath.Join(root, "appdata"))
	app := &App{root: root, diagnosticRole: "host", diagnosticID: "iso"}

	// WSE storage paths are under WSE/CoopCampaignX.
	if got := filepath.ToSlash(app.scenePoolPath()); !strings.HasSuffix(got, "/WSE/CoopCampaignX/coop_scene_pool.txt") {
		t.Fatalf("scenePoolPath = %q", got)
	}
	if got := filepath.ToSlash(clientMetricPath(root)); !strings.HasSuffix(got, "/WSE/CoopCampaignX/coop_metrics_client.log") {
		t.Fatalf("clientMetricPath = %q", got)
	}
	if list, pic := fontFiles(root, "tr"); !strings.Contains(filepath.ToSlash(list), "/Modules/CoopCampaignX/") || !strings.Contains(filepath.ToSlash(pic), "/Modules/CoopCampaignX/") {
		t.Fatalf("fontFiles not isolated: %q %q", list, pic)
	}

	// Temp IPC request files use coopx_ prefix.
	for _, path := range []string{saveRequestFile(42), pauseRequestFile(42), resumeRequestFile(42)} {
		if !strings.HasPrefix(filepath.Base(path), "coopx_") {
			t.Fatalf("temp IPC file not isolated: %q", path)
		}
	}

	// Client config targets Modules/CoopCampaignX and sets sLogPath=rgl_coopx_log.txt.
	ensureClientConfig(root, func(string) {})
	clientCfg, err := os.ReadFile(filepath.Join(root, "Modules", "CoopCampaignX", "client", "rgl_config.ini"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"sLogPath=rgl_coopx_log.txt", "bHasMultiplayerCampaign=true", "iNumPlayersLimit=250"} {
		if !strings.Contains(string(clientCfg), want) {
			t.Fatalf("client rgl_config.ini missing %q:\n%s", want, clientCfg)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "Modules", "CoopCampaign")); err == nil {
		t.Fatal("ensureClientConfig touched stable Modules/CoopCampaign")
	}

	// Campaign log path rewriting and battle server config generation/upgrade use CoopBattleX and coopx_battle_N.log.
	if got := string(ensureCampaignLogConfig([]byte("[Log]\r\nsLogPath=Logs/coop_campaign_server.log\r\n"))); !strings.Contains(got, "sLogPath=Logs/coopx_campaign_server.log") {
		t.Fatalf("ensureCampaignLogConfig = %q", got)
	}
	sdir := filepath.Join(root, "Modules", "CoopCampaignX", "server")
	if err := os.MkdirAll(sdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sdir, "battle_0.txt"), []byte("set_port 7241\r\nset_server_name CoopBattle0\r\nstart\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sdir, "battle_config_0.ini"), []byte("[Network]\r\niServerPort=7241\r\niMaxFrameRate=120\r\n[Log]\r\nsLogPath=Logs/coop_battle_0.log\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ensureBattleFiles(root, 0, func(string) {})
	ensureBattleFiles(root, 1, func(string) {})
	for _, tc := range []struct {
		file string
		want []string
	}{
		{"battle_0.txt", []string{"set_server_name CoopBattleX0"}},
		{"battle_config_0.ini", []string{"iMaxFrameRate=60", "sLogPath=Logs/coopx_battle_0.log"}},
		{"battle_1.txt", []string{"set_port 7243", "set_server_name CoopBattleX1"}},
		{"battle_config_1.ini", []string{"iServerPort=7243", "iMaxFrameRate=60", "sLogPath=Logs/coopx_battle_1.log"}},
	} {
		data, err := os.ReadFile(filepath.Join(sdir, tc.file))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range tc.want {
			if !strings.Contains(string(data), want) {
				t.Fatalf("%s missing %q:\n%s", tc.file, want, data)
			}
		}
	}

	// Save discovery only reads CoopCampaignX savegames and never stable CoopCampaign savegames.
	stableSave := filepath.Join(root, "Mount&Blade Warband WSE2", "CoopCampaign", "Savegames", "sg09.sav")
	x1Save := filepath.Join(root, "Mount&Blade Warband WSE2", "CoopCampaignX", "Savegames", "sg09.sav")
	for _, p := range []string{stableSave, x1Save} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("save"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	foundSaves, err := worldSaveFiles(root, 9)
	if err != nil {
		t.Fatal(err)
	}
	sawX1 := false
	for _, p := range foundSaves {
		sl := filepath.ToSlash(p)
		if strings.Contains(sl, "/CoopCampaign/") {
			t.Fatalf("worldSaveFiles leaked stable save: %q", p)
		}
		if filepath.Clean(p) == filepath.Clean(x1Save) {
			sawX1 = true
		}
	}
	if !sawX1 {
		t.Fatalf("worldSaveFiles did not find X1 save %q in %v", x1Save, foundSaves)
	}

	// Archiving and session/diagnostics exports ignore stable logs and stable eski directory.
	now := time.Date(2026, 12, 20, 15, 10, 0, 0, time.Local)
	writeLog := func(rel, body string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, now, now)
	}
	writeLog("rgl_log.txt", "15:10:00 - Launching game... STABLE_CLIENT_MARKER\r\n")
	writeLog("rgl_coopx_log.txt", "15:10:00 - Launching game... X1_CLIENT_MARKER\r\n")
	writeLog("Logs/coop_campaign_server.log", "15:10:00 - [COOP] STABLE_SERVER_MARKER\r\n")
	writeLog("Logs/coop_battle_0.log", "15:10:00 - [COOP] STABLE_BATTLE_MARKER\r\n")
	writeLog("Logs/eski/2026-12-20_15.09.00_coop_campaign_server.log", "15:10:00 - [COOP] STABLE_ARCHIVE_MARKER\r\n")
	writeLog("Logs/coopx_campaign_server.log", "15:10:00 - [COOP] X1_SERVER_MARKER\r\n")
	writeLog("Logs/coopx_battle_0.log", "15:10:00 - [COOP] X1_BATTLE_MARKER\r\n")

	var report strings.Builder
	writeSessionLogs(&report, root, "", true, false, now.Add(-time.Minute), now.Add(time.Minute))
	exported := report.String()
	for _, want := range []string{"X1_CLIENT_MARKER", "X1_SERVER_MARKER", "X1_BATTLE_MARKER"} {
		if !strings.Contains(exported, want) {
			t.Fatalf("session report missing %q:\n%s", want, exported)
		}
	}
	for _, leak := range []string{"STABLE_CLIENT_MARKER", "STABLE_SERVER_MARKER", "STABLE_BATTLE_MARKER", "STABLE_ARCHIVE_MARKER"} {
		if strings.Contains(exported, leak) {
			t.Fatalf("session report leaked stable log %q:\n%s", leak, exported)
		}
	}

	archiveLogs(root, now.Add(time.Second), func(s string) { t.Error(s) }, campaignLogFile, battleLogFile(0))
	if _, err := os.Stat(filepath.Join(root, "Logs", "coop_campaign_server.log")); err != nil {
		t.Fatal("archiveLogs moved or deleted stable coop_campaign_server.log")
	}
	if _, err := os.Stat(filepath.Join(root, "Logs", "coop_battle_0.log")); err != nil {
		t.Fatal("archiveLogs moved or deleted stable coop_battle_0.log")
	}
	if archived, _ := filepath.Glob(filepath.Join(root, "Logs", oldLogDir, "*")); len(archived) != 2 {
		t.Fatalf("expected 2 archived X1 logs in %s, got %v", oldLogDir, archived)
	}

	// Diagnostics endpoint header and filename reflect Experimental X1.
	rec := httptest.NewRecorder()
	app.serveDiagnostics(rec, httptest.NewRequest(http.MethodGet, "/api/diagnostics", nil))
	if got := rec.Header().Get("Content-Disposition"); !strings.Contains(got, "warband-coopx-incident.txt") {
		t.Fatalf("Content-Disposition = %q", got)
	}
	if got := rec.Body.String(); !strings.HasPrefix(got, "Warband Together Experimental X1 X1\nProtocol: x1\n") {
		t.Fatalf("diagnostics header = %q", got[:min(len(got), 120)])
	}
}
