package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestCampaignStartChecksSaveVersionBeforeLaunch(t *testing.T) {
	for _, test := range []struct {
		name   string
		isNew  bool
		saves  int
		header []byte
		want   string
	}{
		{"empty", true, 0, nil, ""},
		{"occupied", true, 1, nil, "err_save_exists"},
		{"missing", false, 0, nil, "err_save_missing"},
		{"ambiguous", false, 2, nil, "err_save_ambiguous"},
		{"unversioned", false, 1, saveHeader("WRDR", 1174, 0), "err_save_incompatible"},
		{"future", false, 1, saveHeader("WRDR", 1174, campaignSaveVersion+1), "err_save_incompatible"},
		{"wrong-engine", false, 1, saveHeader("WRDR", 1143, campaignSaveVersion), "err_save_incompatible"},
		{"invalid-format", false, 1, saveHeader("BAD!", 1174, campaignSaveVersion), "err_save_incompatible"},
		{"short", false, 1, []byte("WRDR"), "err_save_incompatible"},
		{"current", false, 1, saveHeader("WRDR", 1174, campaignSaveVersion), ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			var paths []string
			for i := 0; i < test.saves; i++ {
				path := filepath.Join(dir, fmt.Sprintf("sg%02d.sav", i))
				if err := os.WriteFile(path, test.header, 0o600); err != nil {
					t.Fatal(err)
				}
				paths = append(paths, path)
			}
			if got := campaignStartError(paths, test.isNew); got != test.want {
				t.Fatalf("got %q, want %q", got, test.want)
			}
			for _, path := range paths {
				source, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(source, test.header) {
					t.Fatal("save preflight changed the input")
				}
			}
		})
	}
}

func saveHeader(magic string, gameVersion, moduleVersion uint32) []byte {
	header := binary.LittleEndian.AppendUint32([]byte(magic), gameVersion)
	return binary.LittleEndian.AppendUint32(header, moduleVersion)
}

func TestExistingLegacySaveIsRejectedWithoutWriting(t *testing.T) {
	path := os.Getenv("COOP_TEST_LEGACY_SAVE")
	if path == "" {
		t.Skip("COOP_TEST_LEGACY_SAVE is unset")
	}
	before := fileSHA256(path)
	if before == "" {
		t.Fatal("could not read the legacy fixture")
	}
	if got := campaignStartError([]string{path}, false); got != "err_save_incompatible" {
		t.Fatalf("unexpected compatibility decision: %q", got)
	}
	if after := fileSHA256(path); after != before {
		t.Fatal("legacy fixture changed")
	}
}

func TestCampaignModuleVersionRequiresBothFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "module.ini")
	current := fmt.Sprintf("module_version = %d # schema\r\ncompatible_savegame_module_version = %d\r\n",
		campaignSaveVersion, campaignSaveVersion)
	for _, test := range []struct {
		ini  string
		want bool
	}{
		{current, true},
		{"#" + current, false},
		{current + "module_version = 0\n", false},
		{"module_version = 0\ncompatible_savegame_module_version = 0\n", false},
	} {
		if err := os.WriteFile(path, []byte(test.ini), 0o600); err != nil {
			t.Fatal(err)
		}
		if campaignModuleVersionMatches(path) != test.want {
			t.Fatalf("unexpected result for %q", test.ini)
		}
	}
}

func TestCampaignModuleRejectsPartialInstallation(t *testing.T) {
	dir := t.TempDir()
	hashes := make(map[string]string, len(campaignModuleFiles))
	for _, name := range campaignModuleFiles {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		payload := name
		if name == "module.ini" {
			payload = fmt.Sprintf("module_version = %d\ncompatible_savegame_module_version = %d\n",
				campaignSaveVersion, campaignSaveVersion)
		}
		if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		hashes[name] = fileSHA256(path)
	}
	manifest, err := json.Marshal(map[string]any{"protocol": protocolVersion, "channel": manifestChannel, "files": hashes})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "build-manifest.json"), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	if !verifyCampaignModule(dir) {
		t.Fatal("complete campaign module rejected")
	}
	if err := os.WriteFile(filepath.Join(dir, "factions.txt"), []byte("older layout"), 0o600); err != nil {
		t.Fatal(err)
	}
	if verifyCampaignModule(dir) {
		t.Fatal("mixed module was accepted with the new save version")
	}
}

func TestFindWorldSavesDetectsOccupiedAndInvalidSlots(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sg00.sav")
	if err := os.WriteFile(path, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := findWorldSaves([]string{dir, dir}, 0)
	if err != nil || len(paths) != 1 || filepath.Base(paths[0]) != "sg00.sav" {
		t.Fatalf("save was not found uniquely: %v %v", paths, err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sg01.sav"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := findWorldSaves([]string{dir}, 1); err == nil {
		t.Fatal("save path with an unexpected file type was treated as empty")
	}
}

func TestWorldAPIDoesNotDefaultMissingSlotToZero(t *testing.T) {
	app := &App{settings: Settings{Worlds: []World{{Slot: 0, Name: "Keep"}}}}
	mux := http.NewServeMux()
	registerAPI(mux, app)
	for _, body := range []string{"{}", `{"slot":null}`, `{"slot":0`, "null", `{"slot":0} {}`} {
		request := httptest.NewRequest(http.MethodPost, "/api/world/delete", strings.NewReader(body))
		request.Header.Set("X-Coop", "1")
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		if len(app.settings.Worlds) != 1 || !strings.Contains(response.Body.String(), "error") {
			t.Fatalf("unexpected result for %q: %s", body, response.Body.String())
		}
	}
}

func TestCampaignReadinessRequiresFreshWorldConfirmation(t *testing.T) {
	old := []byte("old run\n[COOP] HAZIR: dunya calisiyor\n")
	mark := logMark{head: []byte("old run\n"), size: int64(len(old))}
	worldReady := "[COOP] HAZIR: dunya calisiyor\n"
	consoleReady := "[COOP] Konsol IPC tetigi aktif.\n"
	ready := worldReady + consoleReady
	initialized := "[COOP] Campaign server world initialized (game start).\n"
	loaded := "[COOP] Kampanya sunucusu kayit yuklendi (save no=0)\n"
	for _, test := range []struct {
		log  string
		load bool
		want bool
	}{
		{string(old), false, false},
		{string(old) + "TELEMETRI\n", false, false},
		{loaded, true, false},
		{ready, true, false},
		{ready + loaded, true, false},
		{loaded + worldReady, true, false},
		{consoleReady + loaded + worldReady, true, false},
		{loaded + ready, true, true},
		{ready, false, false},
		{initialized + ready, false, true},
		{initialized + ready + initialized, false, false},
		{string(old) + loaded + ready, true, true},
	} {
		if got := campaignReady([]byte(test.log), mark, test.load); got != test.want {
			t.Fatalf("readiness = %v for load=%v, log=%q", got, test.load, test.log)
		}
	}
}

func TestSteamInstallDirAndGuestDependencies(t *testing.T) {
	base := t.TempDir()
	unrelated, library := filepath.Join(base, "workshop library"), filepath.Join(base, "oyun kütüphanesi")
	apps := filepath.Join(library, "steamapps")
	root := filepath.Join(apps, "common", "Warband Özel")
	if err := os.MkdirAll(filepath.Join(root, "Modules", "Native"), 0o700); err != nil {
		t.Fatal(err)
	}
	put := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(apps, "appmanifest_48700.acf"), `"installdir" "Warband Özel"`)
	put(filepath.Join(root, "mb_warband.exe"), "")
	if got := findWarbandInLibraries([]string{unrelated, library}); got != root {
		t.Fatalf("incorrect appmanifest location: %q", got)
	}
	name, reason := clientDependency(root)
	if name != origExe || reason != "err_wse2_missing" {
		t.Fatalf("missing client: %s, %s", name, reason)
	}
	put(filepath.Join(root, origExe), "wrong binary")
	put(filepath.Join(root, "steam_api64.dll"), "")
	if name, reason = clientDependency(root); name != "" || reason != "" {
		t.Fatalf("guest requires host dependency: %s, %s", name, reason)
	}
	if got := ensurePatchedClient(root); got != "err_wse2_version" {
		t.Fatalf("wrong WSE2 binary accepted: %s", got)
	}
}

func TestGameCannotStartBeforeHostReadiness(t *testing.T) {
	app := &App{hostLobby: 10, serverOurs: true, waitingServer: true}
	if result := app.LaunchGame(); result != "not_ready" {
		t.Fatalf("launch during startup returned %s", result)
	}
}

func TestFailedCampaignStartupClearsPendingSession(t *testing.T) {
	process := &procHandle{done: make(chan struct{})}
	close(process.done)
	app := &App{serverCmd: process, waitingServer: true}
	app.waitServerThenLaunch(process, logMark{}, false, "", "")
	if app.serverCmd != nil || app.waitingServer || len(app.errors) != 1 || app.errors[0].Key != "err_campaign_not_ready" {
		t.Fatal("failed campaign startup left a pending host session")
	}
}

func TestModuleSyncCleanAndUpgrade(t *testing.T) {
	packageDir, installDir := t.TempDir(), t.TempDir()
	log := func(string) {}
	put := func(root, name, content string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name, want string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(installDir, name))
		if err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v; want %q", name, data, err, want)
		}
	}
	put(packageDir, "scripts.txt", "v1")
	put(packageDir, "lua/coop/battle_ipc.lua", "ipc-v1")
	put(packageDir, "server/battle_config_0.ini", "template-v1")
	put(packageDir, "server/battle_config_2.ini", "default")
	if count, err := syncModule(packageDir, installDir, log); err != nil || count != 4 {
		t.Fatalf("clean install copied %d files: %v", count, err)
	}
	check("scripts.txt", "v1")
	check("lua/coop/battle_ipc.lua", "ipc-v1")

	put(installDir, "server/battle_config_2.ini", "local override")
	put(packageDir, "scripts.txt", "v2")
	put(packageDir, "lua/coop/battle_ipc.lua", "ipc-v2")
	put(packageDir, "server/battle_config_0.ini", "template-v2")
	if count, err := syncModule(packageDir, installDir, log); err != nil || count != 3 {
		t.Fatalf("upgrade copied %d files: %v", count, err)
	}
	check("scripts.txt", "v2")
	check("lua/coop/battle_ipc.lua", "ipc-v2")
	check("server/battle_config_0.ini", "template-v2")
	check("server/battle_config_2.ini", "local override")
	if count, err := syncModule(packageDir, installDir, log); err != nil || count != 0 {
		t.Fatalf("identical upgrade copied %d files: %v", count, err)
	}
}

func TestServerPatchList(t *testing.T) {
	want := append(append([]patch{}, serverCrashPatches...), patch{0xC599C, "74", "eb"},
		patch{0x80D70, "4c", "c3"}, patch{0x80ED0, "40", "c3"}, patch{0x7BAE0, "88", "80"}, patch{0x7BB27, "88", "80"},
		patch{0xDD543, "e8284ff9ff", "e818d21e00"},
		patch{0x2CA760, "0000000000000000000000000000000000000000000000000000000000000000", "83791001750d8b570c395148740d39514c74088b570ce9558adaffe9f07cdaff"})
	if !reflect.DeepEqual(serverLeavePatches, want) || !reflect.DeepEqual(serverPacePatches, want[:len(serverCrashPatches)+1]) ||
		!reflect.DeepEqual(serverSavePatches, want[:len(want)-2]) {
		t.Fatalf("%+v", serverLeavePatches)
	}
	if !reflect.DeepEqual(serverPatches[:len(want)], want) || len(serverPatches) != len(want)+4 {
		t.Fatalf("%+v", serverPatches)
	}
	// The amount that empties the experience of a troop is the same in both builds and in the module (coop_xp_wipe).
	for _, list := range [][]patch{serverPatches, server1159} {
		if last := list[len(list)-3].new; !strings.HasPrefix(last, "4181f8dcdf19ff7522") {
			t.Fatal(last)
		}
	}
	// v61: the same few instructions in both programs of both builds, only the two addresses differ.
	for _, list := range [][]patch{serverPatches, server1159, patches, client1159} {
		last := list[len(list)-1].new
		if last[:8] != "f30f1005" || last[16:20] != "8b05" || last[28:] != "ffc883f802770affc0f30f2ad0f30f59c2c3" {
			t.Fatal(last)
		}
	}
	for i, p := range serverCrashPatches {
		if serverPatches[i] != p || len(p.old) != len(p.new) {
			t.Fatalf("crash patch %d changed", i)
		}
	}
}

func TestBuildPatchedReplacesAnOlderCopy(t *testing.T) {
	root := t.TempDir()
	src, dst := filepath.Join(root, "a"), filepath.Join(root, "b")
	os.WriteFile(src, []byte{1, 0x74, 3}, 0o644)
	os.WriteFile(dst, []byte("older patch"), 0o644)
	want := []byte{1, 0xeb, 3}
	for i := 0; i < 2; i++ {
		if problem := buildPatched(src, dst, sha([]byte{1, 0x74, 3}), sha(want), []patch{{1, "74", "eb"}}); problem != "" {
			t.Fatal(problem)
		}
		if got, _ := os.ReadFile(dst); !bytes.Equal(got, want) {
			t.Fatalf("%x", got)
		}
	}
	if problem := buildPatched(src, dst, sha([]byte{1, 0x74, 3}), "other", []patch{{1, "74", "eb"}}); problem != "err_patch" {
		t.Fatal(problem)
	}
}

func TestServerSettingsSurviveAnUpdate(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	name := filepath.Join("server", "server_config.ini")
	for _, dir := range []string{src, dst} {
		os.MkdirAll(filepath.Join(dir, "server"), 0o755)
	}
	os.WriteFile(filepath.Join(src, name), []byte("[Network]\r\niServerPort=7240\r\n[Coop]\r\nnative_menus=1\r\nbattle_size=150\r\n"), 0o644)
	os.WriteFile(filepath.Join(dst, name), []byte("[Network]\r\niServerPort=1\r\n[Coop]\r\nbattle_size=220\r\n"), 0o644)
	for i := 0; i < 2; i++ {
		n, err := syncModule(src, dst, func(string) {})
		if err != nil || n != 1-i {
			t.Fatal(i, n, err)
		}
		got, _ := os.ReadFile(filepath.Join(dst, name))
		if string(got) != "[Network]\r\niServerPort=7240\r\n[Coop]\r\nnative_menus=1\r\nbattle_size=220\r\n" {
			t.Fatalf("%q", got)
		}
	}
}

func TestOldDefaultBattleSizeIsReplaced(t *testing.T) {
	fresh := "[Coop]\r\n# varsayilan 200\r\nbattle_size=200\r\n"
	if got := keepCoopSettings(fresh, "[Coop]\r\nbattle_size=150\r\n"); got != fresh {
		t.Fatalf("%q", got)
	}
	if got := keepCoopSettings(fresh, "[Coop]\r\n# varsayilan 200\r\nbattle_size=150\r\n"); !strings.Contains(got, "battle_size=150") {
		t.Fatalf("%q", got)
	}
}

func TestTurkishSuffixTokens(t *testing.T) {
	for in, want := range map[string]string{
		"{s1}{.e} git": "{s1}'e git", "{s1}{'nin} adamı": "{s1}'nin adamı", "{s1}'{.den}": "{s1}'den",
		"{reg1?s:} {sir/madam} {!}{s5}": "{reg1?s:} {sir/madam} {!}{s5}", "{s1}{.ın}": "{s1}'ın",
	} {
		if got := cleanSuffixTokens(in); got != want {
			t.Fatalf("%q -> %q, want %q", in, got, want)
		}
	}
	root := t.TempDir()
	put := func(path, text string) string {
		full := filepath.Join(root, path)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(text), 0o644)
		return full
	}
	game := put("languages/tr/quests.csv", "\ufeffqst_a|{s1}{.e} mektup\r\nqst_b|düz\r\n")
	native := put("Modules/Native/languages/tr/quests.csv", "qst_c|{s2}{'nin} işi\r\n")
	own := put("Modules/"+modName+"/languages/tr/quests.csv", "qst_c|bizim\r\n")
	for i := 0; i < 2; i++ {
		cleanTurkishTexts(root, func(string) {})
		if got, _ := os.ReadFile(own); string(got) != "qst_c|bizim\r\nqst_a|{s1}'e mektup\r\n" {
			t.Fatalf("%q", got)
		}
	}
	for _, path := range []string{game, native} {
		if got, _ := os.ReadFile(path); !bytes.Contains(got, []byte("{")) || !bytes.Contains(got, []byte("}")) || cleanSuffixTokens(string(got)) == string(got) {
			t.Fatal("a game file was changed")
		}
	}
}

func TestWaitForSave(t *testing.T) {
	process := &procHandle{done: make(chan struct{})}
	calls := 0
	if !waitForSave(process, time.Second, func() bool { calls++; return calls == 3 }) {
		t.Fatal("a finished save was not seen")
	}
	if waitForSave(process, 250*time.Millisecond, func() bool { return false }) {
		t.Fatal("waited for nothing")
	}
	close(process.done)
	start := time.Now()
	if waitForSave(process, 5*time.Second, func() bool { return false }) || time.Since(start) > time.Second {
		t.Fatal("a dead server cannot save")
	}
}

// WARBAND_SERVER_EXE points at the WSE2 1.1.5.8 campaign server to check the real bytes.
func TestCampaignServerPatch(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, serverExe), []byte("another build"), 0o755)
	if name, problem := campaignServerExe(root); name != serverExe || problem != "err_wse2_version" {
		t.Fatalf("unknown build must run unpatched: %s %s", name, problem)
	}
	real := os.Getenv("WARBAND_SERVER_EXE")
	if real == "" {
		t.Skip("no server file")
	}
	data, err := os.ReadFile(real)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, serverExe), data, 0o755)
	for i := 0; i < 2; i++ {
		if name, problem := campaignServerExe(root); name != patchedServerExe || problem != "" {
			t.Fatalf("%s %s", name, problem)
		}
	}
	if after, _ := os.ReadFile(filepath.Join(root, serverExe)); !bytes.Equal(after, data) {
		t.Fatal("the original was changed")
	}
}

// WARBAND_BATTLE_EXE points at the WSE2 1.1.5.8 scene server.
func TestSceneServerPatch(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, battleExe), []byte("another build"), 0o755)
	if name, problem := battleServerExe(root); name != battleExe || problem != "err_wse2_version" {
		t.Fatalf("unknown build must run unpatched: %s %s", name, problem)
	}
	real := os.Getenv("WARBAND_BATTLE_EXE")
	if real == "" {
		t.Skip("no scene server file")
	}
	data, err := os.ReadFile(real)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, battleExe), data, 0o755)
	for i := 0; i < 2; i++ {
		if name, problem := battleServerExe(root); name != patchedBattleExe || problem != "" {
			t.Fatalf("%s %s", name, problem)
		}
	}
	after, _ := os.ReadFile(filepath.Join(root, battleExe))
	copied, _ := os.ReadFile(filepath.Join(root, patchedBattleExe))
	if !bytes.Equal(after, data) || len(copied) != len(data) {
		t.Fatal("the original was changed")
	}
	changed := 0
	for i := range data {
		if data[i] != copied[i] {
			changed++
		}
	}
	if changed != 1 {
		t.Fatalf("%d bytes changed", changed)
	}
}

func TestDirectConnectionIsRemembered(t *testing.T) {
	root := t.TempDir()
	t.Setenv("APPDATA", filepath.Join(root, "appdata"))
	if loadSettings(root).Direct {
		t.Fatal("nobody shows his address without being asked")
	}
	s := loadSettings(root)
	s.Direct = true
	saveSettings(s)
	if !loadSettings(root).Direct {
		t.Fatal("the choice was lost")
	}
}

func TestTheGameSpeaksTheChosenLanguage(t *testing.T) {
	root := t.TempDir()
	t.Setenv("APPDATA", root)
	path := filepath.Join(root, "Mount&Blade Warband WSE2", "language.txt")
	if changed, err := setGameLanguage("tr"); !changed || err != nil {
		t.Fatal(changed, err)
	}
	if changed, err := setGameLanguage("pt"); !changed || err != nil {
		t.Fatal("the game has no Portuguese and must not stay in Turkish", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "en" {
		t.Fatalf("%q", b)
	}
	for _, lang := range []string{"de", "cns"} {
		if changed, err := setGameLanguage(lang); !changed || err != nil {
			t.Fatal(lang, changed, err)
		}
		if b, _ := os.ReadFile(path); string(b) != lang {
			t.Fatalf("%q", b)
		}
		if changed, _ := setGameLanguage(lang); changed {
			t.Fatal("nothing changed")
		}
	}
}

func TestTheLauncherSpeaksEveryLanguage(t *testing.T) {
	b, _ := uiFS.ReadFile("ui/strings.json")
	var texts map[string]map[string]string
	if err := json.Unmarshal(b, &texts); err != nil {
		t.Fatal(err)
	}
	page, _ := uiFS.ReadFile("ui/index.html")
	for _, lang := range append([]string{"pt"}, gameLanguages...) {
		if len(texts[lang]) != len(texts["en"]) || !bytes.Contains(page, []byte(`<option value="`+lang+`">`)) {
			t.Errorf("%s: %d of %d texts", lang, len(texts[lang]), len(texts["en"]))
		}
	}
}

func TestClosingSaveMarker(t *testing.T) {
	for _, tc := range []struct {
		line string
		want int
	}{
		{"[COOP] KAYIT ODA: son kayit bitti", 0},
		{"[COOP] KAYIT ODA: failed", -1},
		{"[COOP] KAYIT ODA: verified slot=4", -1},
		{"12:00 - [COOP] KAYIT ODA: verified slot=3", 1},
		{"[COOP] KAYIT ODA: verified slot=30", -1},
		{"[COOP] KAYIT ODA: verified slot=3\n[COOP] KAYIT ODA: failed", -1},
	} {
		if got := closingSaveResult([]byte(tc.line), 3); got != tc.want {
			t.Errorf("%q: got %d, want %d", tc.line, got, tc.want)
		}
	}
}

func TestCampaignSessionConfigSeparatesNormalAndTestWorlds(t *testing.T) {
	input := []byte("[General]\nbHttpServerQueries=false\n[Coop]\nnative_menus=1\ntest_world=1\ntest_uids=444\nsave_slot=0\n")
	normal, err := campaignSessionConfig(input, 9, false, "123", 7)
	if err != nil || !strings.Contains(string(normal), "test_world=0\n") || strings.Contains(string(normal), "444") || !strings.Contains(string(normal), "save_slot=9\n") {
		t.Fatal("normal world did not discard the old test settings")
	}
	test, err := campaignSessionConfig(input, 3, true, "123,invalid,-2,456", 7)
	if err != nil || !strings.Contains(string(test), "test_world=1\n") || !strings.Contains(string(test), "test_uids=123,456\n") || !strings.Contains(string(test), "save_slot=3\n") {
		t.Fatal("wrong test world settings")
	}
	if all, err := campaignSessionConfig(input, 3, true, "", 7); err != nil || !strings.Contains(string(all), "test_uids=all\n") {
		t.Fatal("a test world without named players must be open to everybody in it")
	}
}

// A download that is not finished names the missing file and touches nothing.
func TestIncompleteDownloadIsNamed(t *testing.T) {
	src, dst := t.TempDir(), filepath.Join(t.TempDir(), "Modules", modName)
	files := map[string]string{}
	for _, name := range campaignModuleFiles {
		if name == "map.txt" || name == "build-manifest.json" {
			files[name] = strings.Repeat("0", 64)
			continue
		}
		path := filepath.Join(src, filepath.FromSlash(name))
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		files[name] = fileSHA256(path)
	}
	raw, _ := json.Marshal(map[string]any{"protocol": protocolVersion, "channel": manifestChannel, "files": files})
	_ = os.WriteFile(filepath.Join(src, "build-manifest.json"), raw, 0o644)
	_ = os.Remove(filepath.Join(src, "scripts.txt"))
	_, err := syncWorkshopModule(src, dst, func(string) {})
	var bad *incompleteDownload
	if !errors.As(err, &bad) || bad.file != "scripts.txt" {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(dst); err == nil {
		t.Fatal("something was installed")
	}
}
