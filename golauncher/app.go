package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	serverPort         = 7240
	battleSlots        = 12 // module_coop_constants.coop_battle_max_slots ile ayni
	battleStart        = 6  // dunya acilirken; gerisini kampanya sunucusu isteyince (scenePoolFile)
	battleMinFreeMB    = 1536
	scenePoolFile      = "coop_scene_pool.txt"
	serverReadyTimeout = 150 * time.Second
)

func battlePorts() []int {
	out := []int{}
	for i := 0; i < battleSlots; i++ {
		out = append(out, 7241+2*i)
	}
	return out
}

type Status struct {
	Key    string            `json:"key"`
	Params map[string]string `json:"params"`
	Tone   string            `json:"tone"` // "", ok, warn, err
	Seq    int               `json:"seq"`
}

type App struct {
	mu       sync.Mutex
	worldMu  sync.Mutex
	gameMu   sync.Mutex
	root     string
	exeDir   string
	settings Settings
	steam    Steam
	relay    int

	hostLobby         uint64
	clientLobby       uint64
	hostTun           *HostTunnel
	clientTun         *ClientTunnel
	hostRoom          string
	hostPass          string
	hostCompatibility string
	hostRoomToken     string
	lobbyMisses       int
	battleRetry       map[int]battleBackoff
	stopPoll          chan struct{}

	serverCmd                *procHandle
	serverOurs               bool
	adminPass                string
	battleCmds               map[int]*procHandle
	battleRun                string    // file name of the scene server, see battleServerExe
	sceneGrown               time.Time // last extra scene server, see growScenes
	sceneMemoryLow           bool
	gameCmd                  *procHandle
	waitingServer            bool
	worldPaused              bool
	hostKey                  int   // the server and the game of the host know it, see newHostKey
	hostWorld                World // what the recovery needs to start the same world again
	hostTesters              string
	recoveries               []time.Time
	guestMu                  sync.Mutex // serializes reactions to the host's world state
	guestRelaunch            bool       // guarded by guestMu: the game was open when the world went down
	guestWorld               int64      // guarded by guestMu: last world state acted on
	diagnosticRole           string
	diagnosticID             string
	diagnosticLog            []diagnosticEvent
	metricRun, metricAttempt string
	metricStart              time.Time
	metricGame               int
	sessions                 []playSession
	busy                     bool
	friends                  []Friend
	lobbies                  []Lobby
	status                   Status
	errors                   []Status
	logLines                 []string
	setupError               string
	setupFile                string
	setupRunning             bool
	steamError               bool
	pendingJoinPwd           uint64 // sifreli odaya Steam daveti: arayuz parola sorar
	lastPoll                 time.Time
	lanBeacon                *lanBeacon // pollLoop only, see lan.go
	lanTried                 time.Time  // pollLoop only
	lanRooms                 []Lobby
	lanBusy, lanAsked        bool

	voice       *voiceEngine
	voiceNumber uint32   // of the game that runs: the scene server knows its player by it
	voiceOwn    [][]byte // voiceLoop only: what the host himself says
}

type battleBackoff struct {
	started time.Time
	wait    time.Duration
}

type logMark struct {
	size int64
	head []byte
}

type procHandle struct {
	cmd      *exec.Cmd
	done     chan struct{}
	exitCode int
	ended    time.Time // valid once done is closed
}

func newProcHandle(cmd *exec.Cmd) *procHandle {
	h := &procHandle{cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		h.exitCode = cmd.ProcessState.ExitCode()
		h.ended = time.Now()
		close(h.done)
	}()
	return h
}

func (h *procHandle) alive() bool {
	if h == nil {
		return false
	}
	select {
	case <-h.done:
		return false
	default:
		return true
	}
}

func (h *procHandle) kill() {
	if h != nil && h.alive() && h.cmd != nil && h.cmd.Process != nil {
		_ = h.cmd.Process.Kill()
	}
}

func NewApp(root, exeDir string) *App {
	a := &App{root: root, exeDir: exeDir, steam: newSteam(), battleCmds: map[int]*procHandle{},
		battleRetry: map[int]battleBackoff{}, stopPoll: make(chan struct{})}
	a.settings = loadSettings(root)
	if a.settings.VoiceVolume == 0 {
		a.settings.VoiceVolume = 100
	}
	a.voice = newVoiceEngine(a.steam, openVoiceOut, voicePressed)
	a.voice.configure(a.settings.Voice, a.settings.VoiceKey, a.settings.VoiceVolume, a.settings.VoiceHold)
	trimLauncherLog()
	a.loadSessions()
	a.status = Status{Key: "st_idle"}
	a.diagnosticID = newDiagnosticID()
	return a
}

// ---------------------------------------------------------------- yardimcilar

func (a *App) logf(format string, args ...interface{}) {
	now, text := time.Now(), fmt.Sprintf(format, args...)
	line := fmt.Sprintf("[%s] %s", now.Format("15:04:05"), text)
	a.mu.Lock()
	a.logLines = append(a.logLines, line)
	if len(a.logLines) > 400 {
		a.logLines = a.logLines[len(a.logLines)-400:]
	}
	a.mu.Unlock()
	os.MkdirAll(settingsDir(), 0o755)
	if f, err := os.OpenFile(filepath.Join(settingsDir(), "launcher.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		f.WriteString("[" + now.Format(time.DateTime) + "] " + text + "\n")
		f.Close()
	}
}

func (a *App) log(s string) { a.logf("%s", s) }

func (a *App) setStatus(key, tone string, kv ...string) {
	p := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		p[kv[i]] = kv[i+1]
	}
	a.mu.Lock()
	a.status = Status{Key: key, Params: p, Tone: tone, Seq: a.status.Seq + 1}
	if key != "st_server_wait" {
		a.addDiagnosticLocked(key, 0)
	}
	a.mu.Unlock()
}

func (a *App) fail(key string, kv ...string) {
	p := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		p[kv[i]] = kv[i+1]
	}
	a.mu.Lock()
	a.errors = append(a.errors, Status{Key: key, Params: p, Tone: "err", Seq: len(a.errors) + 1})
	a.addDiagnosticLocked(key, 0)
	active := len(a.sessions) > 0 && a.sessions[len(a.sessions)-1].End.IsZero()
	a.mu.Unlock()
	if active && diagnosticKey.MatchString(key) {
		a.connectionMetric(key, -time.Millisecond, 0)
	}
}

// path accepts the Windows spelling the server arguments use; the tests also run elsewhere.
func (a *App) path(rel string) string {
	return filepath.Join(a.root, filepath.FromSlash(strings.ReplaceAll(rel, `\`, "/")))
}

// inSession reports whether closing the launcher would end somebody's game.
func (a *App) inSession() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.serverCmd != nil || a.hostLobby != 0 || a.clientLobby != 0
}

func (a *App) setBusy(b bool) {
	a.mu.Lock()
	a.busy = b
	a.mu.Unlock()
}

// ---------------------------------------------------------------- acilis

// Setup: modulu kur, Native kaynaklari kopyala, yamali istemciyi uret, Steam'i baslat
func (a *App) Setup() {
	defer func() {
		a.mu.Lock()
		a.setupRunning = false
		a.mu.Unlock()
	}()
	a.recordDiagnostic("setup_begin", 0)
	raisePriority()
	if name, key := clientDependency(a.root); key != "" {
		a.setSetupFailure(key, name)
		return
	}
	a.logf("Surum: %s", buildName)
	a.logf("Warband: %s", a.root)
	modDir := a.path(filepath.Join("Modules", modName))
	if err := checkModuleDestination(modDir, a.root); err != nil {
		a.mu.Lock()
		a.setupError = "err_save_module"
		a.mu.Unlock()
		a.log("[KURULUM] Unexpected module destination.")
		return
	}
	if !sameDir(a.exeDir, modDir) {
		if _, err := os.Stat(filepath.Join(a.exeDir, "module.ini")); err == nil {
			a.setStatus("st_installing", "warn")
			if _, err := syncWorkshopModule(a.exeDir, modDir, a.log); err != nil {
				var bad *incompleteDownload
				if errors.As(err, &bad) {
					a.setSetupFailure("err_download", bad.file)
					a.setStatus("st_download", "err")
					a.logf("[KURULUM] Hata: %v", err)
					return
				}
				a.mu.Lock()
				a.setupError = "err_save_module"
				a.mu.Unlock()
				a.logf("[KURULUM] Hata: %v", err)
				return
			}
		}
	}
	copyNativeResources(a.root, a.log)
	cleanTurkishTexts(a.root, a.log)
	writeTextLists(a.root, a.log)
	if err := prepareLocalNativeMap(a.root); err != nil {
		a.mu.Lock()
		a.setupError = "err_save_module"
		a.mu.Unlock()
		a.log("[KURULUM] Native map did not match the module manifest.")
		return
	}
	ensureClientConfig(a.root, a.log)
	if exePath, err := os.Executable(); err == nil {
		if ensureDesktopShortcut(exePath) {
			a.log("[KURULUM] Masaustu kisayolu olusturuldu (" + desktopShortcutName + ").")
		}
	}
	if e := ensurePatchedClient(a.root); e != "" {
		a.setSetupFailure(e, origExe)
		a.logf("[YAMA] %s", e)
		return
	} else {
		a.logf("[YAMA] Yamali istemci hazir. WSE2 %s", wseOf(a.root).name)
		a.recordDiagnostic("client_dependency_ready", 0)
	}
	// Steam may be started (or finish signing in) after the launcher.
	for lastError := ""; ; {
		err := a.steam.Init(a.root)
		if err == nil {
			break
		}
		if err.Error() != lastError {
			lastError = err.Error()
			a.logf("[STEAM] %v", err)
			a.mu.Lock()
			a.steamError = true
			a.mu.Unlock()
			a.setStatus("st_steam_off", "err")
		}
		select {
		case <-a.stopPoll:
			return
		case <-time.After(5 * time.Second):
		}
	}
	a.mu.Lock()
	a.steamError = false
	a.mu.Unlock()
	a.steam.SetHandlers(a.onSessionRequest, a.onJoinRequested)
	a.mu.Lock()
	direct, lan := a.settings.Direct, a.settings.LAN
	a.mu.Unlock()
	if direct {
		a.steam.SetDirect(true)
	}
	a.steam.SetLAN(lan)
	a.steam.SetFailureHandler(func(peer uint64, reason int) {
		a.logf("[STEAM] Oturum koptu (neden=%d)", reason)
		a.connectionMetric("steam_session_failed", -time.Millisecond, reason)
		a.recordDiagnostic("steam_session_failed", reason)
	})
	a.log("Steam OK")
	a.recordDiagnostic("steam_initialized", 0)
	a.refreshFriends()
	a.setStatus("st_idle", "")
	go a.pollLoop()
	go a.voiceLoop()
}

func (a *App) setSetupFailure(key, filename string) {
	a.mu.Lock()
	a.setupError, a.setupFile = key, filename
	a.addDiagnosticLocked(key, 0)
	a.mu.Unlock()
}

func (a *App) selectWarbandRoot(input string) bool {
	root := filepath.Clean(strings.TrimSpace(strings.Trim(input, "\"")))
	if !filepath.IsAbs(root) {
		a.fail("err_invalid_warband", "file", "mb_warband.exe")
		return false
	}
	if missing := warbandRootProblem(root); missing != "" {
		a.logf("[KURULUM] Gecersiz Warband klasoru (%s): eksik=%s", root, missing)
		a.fail("err_invalid_warband", "file", missing)
		return false
	}
	a.mu.Lock()
	if a.setupRunning || a.setupError == "" || a.steam.Ready() {
		a.mu.Unlock()
		return false
	}
	a.root, a.settings.WarbandRoot = root, root
	a.setupError, a.setupFile, a.setupRunning = "", "", true
	saveSettings(a.settings)
	a.mu.Unlock()
	go a.Setup()
	return true
}

func (a *App) onSessionRequest(peer uint64) {
	a.mu.Lock()
	t := a.hostTun
	a.mu.Unlock()
	if t != nil {
		t.OnSessionRequest(peer)
	}
}

func (a *App) onJoinRequested(lobby, friend uint64) {
	a.mu.Lock()
	inRoom := a.hostLobby != 0 || a.clientLobby != 0 || a.serverCmd != nil
	a.mu.Unlock()
	if inRoom {
		a.fail("err_invite_busy")
		return
	}
	a.setStatus("st_invite_recv", "warn")
	go func() {
		if a.Join(lobby, "") == "need_password" {
			a.mu.Lock()
			a.pendingJoinPwd = lobby
			a.mu.Unlock()
		}
	}()
}

// createRoom opens a lobby and publishes everything a guest checks before connecting.
func (a *App) createRoom(roomName, password string) (uint64, int) {
	started := time.Now()
	lid, result := a.steam.CreateLobby(16)
	a.connectionMetric("lobby_create", time.Since(started), result)
	if lid == 0 {
		return 0, result
	}
	locked := "0"
	if password != "" {
		locked = "1"
	}
	a.mu.Lock()
	run := a.metricRun
	compatibility, roomToken := a.hostCompatibility, a.hostRoomToken
	cheatsOn := "0"
	if a.hostWorld.Rules != nil && a.hostWorld.Rules.clean().Cheats > 0 {
		cheatsOn = "1"
	}
	a.mu.Unlock()
	if reportLabel.MatchString(run) {
		a.steam.SetLobbyData(lid, "diagnostic_run", run)
	}
	for _, kv := range [][2]string{{lobbyTagKey, lobbyTagVal}, {"name", roomName}, {"host_name", a.steam.PersonaName()},
		{"has_password", locked}, {"cheats", cheatsOn}, {"version", versionTag}, {"compatibility", compatibility}, {"room_token", roomToken}, {"host_sid", strconv.FormatUint(a.steam.SteamID(), 10)}} {
		a.steam.SetLobbyData(lid, kv[0], kv[1])
	}
	a.log("Lobi hazir")
	return lid, result
}

// A Steam outage silently removes the lobby. Players already inside keep their tunnel;
// a new lobby lets others join again.
func (a *App) keepRoomOpen() {
	a.mu.Lock()
	lid, room, pass := a.hostLobby, a.hostRoom, a.hostPass
	a.mu.Unlock()
	if lid == 0 || a.steam.LobbyOwner(lid) == a.steam.SteamID() {
		a.lobbyMisses = 0
		return
	}
	if a.lobbyMisses++; a.lobbyMisses < 3 {
		return
	}
	a.lobbyMisses = 0
	a.log("[STEAM] Oda kaybolmus, yeniden aciliyor.")
	next, result := a.createRoom(room, pass)
	a.recordDiagnostic("steam_lobby_reopened", result)
	if next == 0 {
		return
	}
	a.mu.Lock()
	current := a.hostLobby == lid
	if current {
		a.hostLobby = next
	}
	a.mu.Unlock()
	if !current { // the world was closed meanwhile
		a.steam.LeaveLobby(next)
		return
	}
	a.steam.LeaveLobby(lid)
}

func (a *App) pollLoop() {
	lastRoomCheck := time.Now()
	var lastAwake time.Time
	for {
		a.mu.Lock()
		tunnels := a.hostTun != nil || a.clientTun != nil
		a.mu.Unlock()
		if !tunnels {
			a.steam.Pump()
		}
		r := a.steam.RelayAvailable()
		a.mu.Lock()
		a.relay = r
		srv := a.serverCmd
		ours := a.serverOurs
		hosting := a.hostLobby != 0
		a.mu.Unlock()
		if ours && srv != nil && !srv.alive() {
			a.mu.Lock()
			if a.serverCmd == srv {
				a.serverOurs = false
				a.addDiagnosticLocked("campaign_process_exit", srv.exitCode)
			}
			a.mu.Unlock()
			a.setStatus("st_server_died", "err")
			if hosting {
				a.worldMu.Lock()
				a.mu.Lock()
				current := a.serverCmd == srv
				a.mu.Unlock()
				if current && !a.recoverWorld() {
					a.stopHost()
				}
				a.worldMu.Unlock()
			}
		}
		if (hosting || tunnels) && time.Since(lastAwake) >= 30*time.Second {
			lastAwake = time.Now()
			keepAwake()
		}
		a.lanTick()
		if hosting {
			a.checkBattleServers()
			a.growScenes()
			if time.Since(lastRoomCheck) >= 5*time.Second {
				lastRoomCheck = time.Now()
				a.keepRoomOpen()
			}
		}
		select {
		case <-a.stopPoll:
			if a.lanBeacon != nil {
				a.lanBeacon.Close()
			}
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (a *App) refreshFriends() {
	if !a.steam.Ready() {
		return
	}
	fr := a.steam.Friends()
	sortFriends(fr)
	a.mu.Lock()
	a.friends = fr
	a.mu.Unlock()
}

func sortFriends(fr []Friend) {
	for i := 1; i < len(fr); i++ {
		for j := i; j > 0; j-- {
			a, b := fr[j-1], fr[j]
			ak := (a.State == 0)
			bk := (b.State == 0)
			if ak && !bk || (ak == bk && strings.ToLower(a.Name) > strings.ToLower(b.Name)) {
				fr[j-1], fr[j] = fr[j], fr[j-1]
			} else {
				break
			}
		}
	}
}

// ---------------------------------------------------------------- dunyalar

func (a *App) NewWorld(name string, testMode bool, rules Rules) (World, bool) {
	return a.newWorld(name, testMode, rules, worldSaveFiles)
}

func (a *App) newWorld(name string, testMode bool, rules Rules, savesForSlot func(string, int) ([]string, error)) (World, bool) {
	a.worldMu.Lock()
	defer a.worldMu.Unlock()
	a.mu.Lock()
	used := map[int]bool{}
	for _, w := range a.settings.Worlds {
		used[w.Slot] = true
	}
	a.mu.Unlock()
	slot := -1
	for i := 0; i < maxWorlds; i++ {
		if used[i] {
			continue
		}
		saves, err := savesForSlot(a.root, i)
		if err != nil {
			a.fail("err_save_inspect")
			return World{}, false
		}
		if len(saves) == 0 {
			slot = i
			break
		}
	}
	if slot < 0 {
		a.fail("err_worlds_full", "n", strconv.Itoa(maxWorlds))
		return World{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	name = strings.TrimSpace(name)
	if name == "" {
		name = fmt.Sprintf("World %d", len(a.settings.Worlds)+1)
	}
	if len([]rune(name)) > 40 {
		name = string([]rune(name)[:40])
	}
	if testMode {
		name = "[TEST] " + name
	}
	rules = rules.clean()
	w := World{Name: name, Slot: slot, TestMode: testMode, Rules: &rules}
	a.settings.Worlds = append(a.settings.Worlds, w)
	saveSettings(a.settings)
	return w, true
}

// SetRules changes the rules of a world. An open world keeps its rules until it is opened again.
func (a *App) SetRules(slot int, rules Rules) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.settings.Worlds {
		if a.settings.Worlds[i].Slot == slot {
			rules = rules.clean()
			a.settings.Worlds[i].Rules = &rules
			saveSettings(a.settings)
			return true
		}
	}
	return false
}

func (a *App) DeleteWorld(slot int) {
	a.worldMu.Lock()
	defer a.worldMu.Unlock()
	a.mu.Lock()
	hosting := a.hostLobby != 0
	var name string
	idx := -1
	for i := range a.settings.Worlds {
		if a.settings.Worlds[i].Slot == slot {
			name = a.settings.Worlds[i].Name
			idx = i
		}
	}
	a.mu.Unlock()
	if idx < 0 {
		a.fail("err_select_world")
		return
	}
	if hosting || campaignRunning() {
		a.fail("err_delete_open")
		return
	}
	saves, err := worldSaveFiles(a.root, slot)
	if err != nil {
		a.fail("err_save_inspect")
		return
	}
	if len(saves) > 1 {
		a.fail("err_save_ambiguous")
		return
	}
	if len(saves) == 1 {
		if err := backupWorldSave(saves[0]); err != nil {
			a.fail("err_save_backup")
			return
		}
	}
	n := len(saves)
	a.mu.Lock()
	a.settings.Worlds = append(a.settings.Worlds[:idx], a.settings.Worlds[idx+1:]...)
	saveSettings(a.settings)
	a.mu.Unlock()
	a.logf("[DUNYA] '%s' silindi, %d kayit yedege tasindi.", name, n)
	a.setStatus("st_world_deleted", "ok", "name", name, "n", strconv.Itoa(n))
}

// ---------------------------------------------------------------- ev sahibi

func (a *App) Host(slot int, isNew bool, password, testers string) {
	a.worldMu.Lock()
	defer a.worldMu.Unlock()
	a.mu.Lock()
	if a.busy || a.serverCmd != nil || a.hostLobby != 0 || a.clientLobby != 0 || !a.steam.Ready() {
		a.mu.Unlock()
		return
	}
	var world *World
	for i := range a.settings.Worlds {
		if a.settings.Worlds[i].Slot == slot {
			world = &a.settings.Worlds[i]
		}
	}
	if world == nil {
		a.mu.Unlock()
		a.fail("err_select_world")
		return
	}
	roomName := world.Name
	a.diagnosticRole = "host"
	a.busy = true
	a.mu.Unlock()
	defer a.setBusy(false)

	saves, err := worldSaveFiles(a.root, slot)
	if err != nil {
		a.fail("err_save_inspect")
		return
	}
	if key := campaignStartError(saves, isNew); key != "" {
		a.fail(key)
		return
	}
	if campaignRunning() {
		a.fail("err_campaign_process")
		return
	}
	if _, err := os.Stat(a.path(clientExe)); err != nil {
		a.fail("err_exe", "path", a.path(clientExe))
		return
	}
	compatibility := roomIdentity(a.root)
	if compatibility == "" {
		a.fail("err_save_module")
		return
	}

	for _, name := range []string{serverExe, battleExe} {
		if err := requireRegularFile(a.path(name)); err != nil {
			a.fail("err_host_dependency", "file", name, "path", a.root)
			return
		}
	}
	var roomToken [16]byte
	if _, err := rand.Read(roomToken[:]); err != nil {
		a.fail("err_lobby_create")
		return
	}
	a.beginSession("host")
	a.setStatus("st_server_start", "warn")
	a.mu.Lock()
	a.hostWorld, a.hostTesters, a.recoveries, a.worldPaused = *world, testers, nil, false
	a.hostCompatibility, a.hostRoomToken = compatibility, hex.EncodeToString(roomToken[:])
	a.mu.Unlock()
	started := time.Now()
	ph, mark, ok := a.startCampaign(!isNew)
	code := 0
	if !ok {
		code = 1
	}
	a.connectionMetric("campaign_process_start", time.Since(started), code)
	if !ok {
		a.endSession("host")
		return
	}
	a.mu.Lock()
	world.Last = time.Now().Unix()
	saveSettings(a.settings)
	a.mu.Unlock()
	a.logf("Dunya sunucusu baslatildi (PID %d, yuva %d, yeni=%v)", ph.cmd.Process.Pid, slot, isNew)
	a.recordDiagnostic("campaign_process_started", 0)
	go a.runCampaignTicker(ph, mark, !isNew)
	go a.waitServerThenLaunch(ph, mark, !isNew, roomName, password)
}

// startCampaign starts the server process of a.hostWorld. worldMu must be held.
func (a *App) startCampaign(load bool) (*procHandle, logMark, bool) {
	if err := prepareServerLogs(a.root); err != nil {
		a.logf("[GUNLUK] Logs hazirlanamadi: %v", err)
		a.fail("err_server_logs")
		return nil, logMark{}, false
	}
	a.mu.Lock()
	world, testers := a.hostWorld, a.hostTesters
	if a.hostKey == 0 {
		a.hostKey = newHostKey()
	}
	hostKey := a.hostKey // the same after a recovery: the game of the host may still be open
	a.adminPass = genAdminPassword()
	apass := a.adminPass
	a.mu.Unlock()
	a.useLauncherLanguage()
	campaignCfgRel := filepath.Join("Modules", modName, "server", "server_config.ini")
	campaignCmdRel := filepath.Join("Modules", modName, "server", "campaign.txt")
	args := []string{"--config-path", campaignCfgRel,
		"-r", campaignCmdRel, "--module", modName}
	if load {
		args = append(args, "--load-game")
	}
	args = append(args, "--save-no", strconv.Itoa(world.Slot))
	applyAdminPass(a.path(campaignCmdRel), apass)
	archiveLogs(a.root, time.Now(), a.log, campaignLogFile)
	mark := a.serverLogState()
	// A new test world is explicitly marked by the local launch configuration.
	// The campaign persists that flag; loading an old normal save cannot enable it.
	cfg, err := os.ReadFile(a.path(args[1]))
	if err != nil {
		a.fail("err_save_inspect")
		return nil, mark, false
	}
	if cfg, err = rulesConfig(cfg, world.Rules); err == nil {
		cfg, err = campaignSessionConfig(cfg, world.Slot, world.TestMode && testBuild == "1", testers, hostKey)
	}
	if err != nil {
		a.fail("err_save_inspect")
		return nil, mark, false
	}
	cfg = ensureCampaignLogConfig(cfg)
	file, err := os.CreateTemp(filepath.Dir(a.path(args[1])), "campaign-session-*.ini")
	if err != nil {
		a.fail("err_save_inspect")
		return nil, mark, false
	}
	_, writeErr := file.Write(cfg)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		os.Remove(file.Name())
		a.fail("err_save_inspect")
		return nil, mark, false
	}
	args[1] = filepath.Join(filepath.Dir(args[1]), filepath.Base(file.Name()))
	time.AfterFunc(2*time.Minute, func() { os.Remove(file.Name()) })
	exe, problem := campaignServerExe(a.root)
	if problem != "" {
		a.logf("[YAMA] Sunucu yamasi uygulanamadi (%s), orijinali kullaniliyor", problem)
	} else if fileSHA256(a.path(exe)) != wseOf(a.root).serverSets[0].sum {
		a.logf("[YAMA] Yamali sunucu hazir, ama son yamalar (ayak izi, kayit boyutu) uymadi")
	} else {
		a.logf("[YAMA] Yamali sunucu hazir")
	}
	cmd, err := startServerProcess(a.path(exe), args, a.root)
	if err != nil {
		a.logf("[SUNUCU] baslatilamadi: %v", err)
		a.fail("err_exe", "path", a.path(exe))
		return nil, mark, false
	}
	ph := newProcHandle(cmd)
	a.mu.Lock()
	a.serverCmd, a.serverOurs = ph, true
	a.waitingServer = true
	a.mu.Unlock()
	return ph, mark, true
}

const (
	recoveryLimit  = 3
	recoveryWindow = 15 * time.Minute
)

// recoverWorld starts a crashed campaign server again from its last save. The room and the
// tunnel stay open, and guests reopen their game when the world is back. worldMu must be held.
func (a *App) recoverWorld() bool {
	a.mu.Lock()
	recent := a.recoveries[:0:0]
	for _, at := range a.recoveries {
		if time.Since(at) < recoveryWindow {
			recent = append(recent, at)
		}
	}
	a.recoveries = recent
	ht, world := a.hostTun, a.hostWorld
	a.mu.Unlock()
	saves, err := worldSaveFiles(a.root, world.Slot)
	if ht == nil || len(recent) >= recoveryLimit || err != nil || campaignStartError(saves, false) != "" {
		return false
	}
	a.log("[KURTARMA] Dunya sunucusu kapandi, son kayittan yeniden aciliyor.")
	a.setStatus("st_world_recovering", "warn")
	ht.SetWorld(false)
	a.stopBattleServers()
	a.mu.Lock()
	a.recoveries = append(a.recoveries, time.Now())
	a.mu.Unlock()
	a.recordDiagnostic("campaign_recovery_started", 0)
	a.connectionMetric("campaign_recovery_started", 0, 0)
	relaunch := a.gameWanted()
	a.closeGame()
	ph, mark, ok := a.startCampaign(true)
	if !ok {
		return false
	}
	go a.runCampaignTicker(ph, mark, true)
	go a.finishRecovery(ph, mark, relaunch)
	return true
}

func (a *App) finishRecovery(process *procHandle, mark logMark, relaunch bool) {
	started := time.Now()
	ready, current := a.waitCampaignReady(process, mark, true)
	code := 0
	if !ready {
		code = 1
	}
	a.connectionMetric("campaign_recovery_ready", time.Since(started), code)
	if !current || (!ready && !process.alive()) {
		return // closed by the host, or pollLoop handles the next crash
	}
	a.worldMu.Lock()
	defer a.worldMu.Unlock()
	a.mu.Lock()
	current = a.serverCmd == process
	ht := a.hostTun
	a.mu.Unlock()
	if !current || !process.alive() {
		return
	}
	if !ready {
		a.stopHost()
		a.fail("err_campaign_not_ready")
		return
	}
	a.recordDiagnostic("campaign_recovery_ready", 0)
	a.log("[KURTARMA] Dunya yeniden hazir.")
	a.startBattleServers()
	a.mu.Lock()
	a.waitingServer = false
	a.mu.Unlock()
	a.setStatus("st_world_recovered", "ok")
	if ht != nil {
		ht.SetWorld(true)
	}
	if relaunch {
		a.LaunchGame()
	}
}

// gameWanted reports whether the player had the game open when the world went down.
// The game may close by itself a moment before the launcher hears about the crash.
func (a *App) gameWanted() bool {
	a.mu.Lock()
	gc := a.gameCmd
	a.mu.Unlock()
	return gc != nil && (gc.alive() || time.Since(gc.ended) < 90*time.Second)
}

// onWorldState runs on the tunnel goroutine, so the work happens in another one.
func (a *App) onWorldState(ct *ClientTunnel) {
	go func() {
		a.guestMu.Lock()
		defer a.guestMu.Unlock()
		a.mu.Lock()
		current := a.clientTun == ct
		a.mu.Unlock()
		if !current {
			return
		}
		state := ct.world.Load()
		if state == a.guestWorld {
			return
		}
		a.guestWorld = state
		a.guestRelaunch = a.guestRelaunch || a.gameWanted()
		a.closeGame()
		if state%2 == 0 {
			a.recordDiagnostic("tunnel_world_down", 0)
			a.connectionMetric("world_down", 0, 0)
			a.setStatus("st_world_recovering", "warn")
			return
		}
		a.recordDiagnostic("tunnel_world_up", 0)
		a.connectionMetric("world_up", 0, 0)
		if !a.guestRelaunch {
			a.setStatus("st_link_ok", "ok")
			return
		}
		a.guestRelaunch = false
		a.setStatus("st_world_recovered", "ok")
		a.LaunchGame()
	}()
}

// reconnectSteam opens a new connection to the Steam program. After Steam was restarted, or lost its own line,
// the old one still takes requests but never answers them (22.12.2026: nine lobbies in a row timed out).
func (a *App) reconnectSteam() {
	a.log("[STEAM] Cevap yok, Steam baglantisi yenileniyor")
	a.steam.Shutdown()
	time.Sleep(500 * time.Millisecond)
	err := a.steam.Init(a.root)
	code := 1
	if err != nil {
		a.logf("[STEAM] %v", err)
		code = 0
	}
	a.connectionMetric("steam_reconnect", 0, code)
}

func (a *App) openHostLobby(roomName, password string) bool {
	a.setStatus("st_lobby_creating", "warn")
	var lid uint64
	var result int
	for try := 0; try < 3; try++ {
		if lid, result = a.createRoom(roomName, password); lid != 0 {
			break
		}
		a.recordDiagnostic("steam_lobby_result", result)
		if result == steamNoAnswer {
			a.reconnectSteam()
		}
		time.Sleep(2 * time.Second)
	}
	a.recordDiagnostic("steam_lobby_result", result)
	if lid == 0 {
		if result == 3 {
			a.fail("err_lobby_offline")
		} else if result == steamNoAnswer {
			a.fail("err_steam_silent")
		} else {
			a.fail("err_lobby_create")
		}
		return false
	}
	ht := NewHostTunnel(a.steam, serverPort, password, battlePorts(), a.log)
	a.mu.Lock()
	ht.compatibility, ht.room = a.hostCompatibility, a.hostRoomToken
	a.mu.Unlock()
	ht.member = func(peer uint64) bool {
		a.mu.Lock()
		room := a.hostLobby
		a.mu.Unlock()
		return a.steam.LobbyHasMember(room, peer)
	}
	a.mu.Lock()
	a.hostLobby = lid
	a.hostRoom, a.hostPass = roomName, password
	a.hostTun = ht
	a.mu.Unlock()
	ht.Start()
	a.startBattleServers()
	return true
}

func (a *App) serverLogState() logMark {
	p := a.path(filepath.Join("Logs", campaignLogFile))
	st, err := os.Stat(p)
	if err != nil {
		return logMark{}
	}
	b, _ := os.ReadFile(p)
	if len(b) > 120 {
		b = b[:120]
	}
	return logMark{size: st.Size(), head: b}
}

// newServerLog returns what the server wrote after the mark.
func newServerLog(data []byte, mark logMark) []byte {
	if len(mark.head) > 0 && bytes.HasPrefix(data, mark.head) {
		if int64(len(data)) <= mark.size {
			return nil
		}
		data = data[mark.size:]
	}
	return data
}

func campaignWorldLog(data []byte, mark logMark, loadSave bool) []byte {
	data = newServerLog(data, mark)
	marker := []byte("[COOP] Campaign server world initialized")
	if loadSave {
		marker = []byte("[COOP] Kampanya sunucusu kayit yuklendi")
	}
	world := bytes.LastIndex(data, marker)
	if world < 0 {
		return nil
	}
	return data[world+len(marker):]
}

func campaignReady(data []byte, mark logMark, loadSave bool) bool {
	afterWorld := campaignWorldLog(data, mark, loadSave)
	return bytes.Contains(afterWorld, []byte("[COOP] HAZIR:")) &&
		bytes.Contains(afterWorld, []byte("[COOP] Konsol IPC tetigi aktif."))
}

// waitCampaignReady returns current=false when the host closed the world meanwhile.
func (a *App) waitCampaignReady(process *procHandle, mark logMark, loadSave bool) (ready, current bool) {
	t0 := time.Now()
	for time.Since(t0) < serverReadyTimeout {
		a.mu.Lock()
		current = a.serverCmd == process
		a.mu.Unlock()
		if !current {
			return false, false
		}
		if !process.alive() {
			break
		}
		data, err := os.ReadFile(a.path(filepath.Join("Logs", campaignLogFile)))
		if err == nil && campaignReady(data, mark, loadSave) {
			return true, true
		}
		a.setStatus("st_server_wait", "warn", "sec", strconv.Itoa(int(time.Since(t0).Seconds())))
		time.Sleep(500 * time.Millisecond)
	}
	return false, true
}

func (a *App) waitServerThenLaunch(process *procHandle, mark logMark, loadSave bool, roomName, password string) {
	started := time.Now()
	ready, current := a.waitCampaignReady(process, mark, loadSave)
	code := 0
	if !ready {
		code = 1
	}
	if !current {
		code = 2
	}
	a.connectionMetric("campaign_ready", time.Since(started), code)
	if !current {
		return
	}
	a.worldMu.Lock()
	defer a.worldMu.Unlock()
	a.mu.Lock()
	hosting := a.serverCmd == process
	a.mu.Unlock()
	if !hosting {
		return
	}
	if !ready || !process.alive() {
		a.stopHost()
		a.fail("err_campaign_not_ready")
		return
	}
	a.recordDiagnostic("campaign_ready", 0)
	if !a.openHostLobby(roomName, password) {
		a.stopServers()
		a.setStatus("st_idle", "")
		return
	}
	a.mu.Lock()
	a.waitingServer = false
	a.mu.Unlock()
	a.setStatus("st_host_ready", "ok")
	a.LaunchGame()
}

// A private console helper posts the tick to WSE2's game loop. The HTTP query
// worker must never execute campaign scripts or touch the shared Lua VM.
// watchSaveSize writes the size of the world file to the launcher log after every save.
func (a *App) watchSaveSize(process *procHandle) {
	a.mu.Lock()
	slot := a.hostWorld.Slot
	a.mu.Unlock()
	var seen, pending time.Time
	for {
		if files, err := worldSaveFiles(a.root, slot); err == nil && len(files) == 1 {
			if info, err := os.Stat(files[0]); err == nil {
				at := info.ModTime()
				if seen.IsZero() {
					seen = at // this one was loaded
				}
				if at.Equal(pending) && !at.Equal(seen) { // unchanged since the last look: complete
					seen = at
					a.logf("[KAYIT] dunya dosyasi %d bayt", info.Size())
				}
				pending = at
			}
		}
		select {
		case <-process.done:
			return
		case <-time.After(3 * time.Second):
		}
	}
}

func (a *App) runCampaignTicker(process *procHandle, mark logMark, loadSave bool) {
	go a.watchSaveSize(process)
	go a.watchPause(process, mark.size)
	// WSE2 replaces its console during startup. Wait for the world to initialize
	// before opening the console input handle.
	for process.alive() {
		data, err := os.ReadFile(a.path(filepath.Join("Logs", campaignLogFile)))
		if err == nil && bytes.Contains(campaignWorldLog(data, mark, loadSave), []byte("[COOP] HAZIR:")) {
			break
		}
		select {
		case <-process.done:
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
	for process.alive() {
		err := runCampaignTickerProcess(process.cmd.Process.Pid)
		if err == nil || !process.alive() {
			return
		}
		a.logf("[TICK] Kampanya konsolu tetigi kesildi, yeniden deneniyor: %v", err)
		select {
		case <-process.done:
			return
		case <-time.After(time.Second):
		}
	}
}

func (a *App) startBattleServers() {
	a.stopBattleServers()
	if _, err := os.Stat(a.path(battleExe)); err != nil {
		a.logf("[SAVAS] Bulunamadi: %s", a.path(battleExe))
		return
	}
	exe, problem := battleServerExe(a.root)
	if problem != "" {
		a.logf("[SAVAS] Sahne sunucusu yamasiz calisiyor: %s", problem)
	}
	a.mu.Lock()
	a.battleRun = exe
	a.mu.Unlock()
	names := []string{}
	for s := 0; s < battleSlots; s++ {
		names = append(names, battleLogFile(s))
	}
	archiveLogs(a.root, time.Now(), a.log, names...)
	_ = os.Remove(a.scenePoolPath())
	for s := 0; s < battleStart; s++ {
		a.launchBattle(s)
	}
}

// WSE2 keeps the storage of the dedicated servers under the game folder.
func (a *App) scenePoolPath() string {
	return a.path(filepath.Join("WSE", modName, scenePoolFile))
}

// wantedScenes: how many scene servers the campaign server asked for (battle_ipc.lua scene_pool_tick).
func (a *App) wantedScenes() int {
	b, err := os.ReadFile(a.scenePoolPath())
	if err != nil || len(b) > 8 {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 0
	}
	return min(max(n, 0), battleSlots)
}

// growScenes starts one more scene server when the open ones are nearly all in use. They stay until the world closes.
func (a *App) growScenes() {
	want := a.wantedScenes()
	a.mu.Lock()
	if want <= len(a.battleCmds) || len(a.battleCmds) == 0 || time.Since(a.sceneGrown) < 3*time.Second {
		a.mu.Unlock()
		return
	}
	slot := 0
	for a.battleCmds[slot] != nil {
		slot++
	}
	low := a.sceneMemoryLow
	a.sceneGrown = time.Now()
	a.mu.Unlock()
	if slot >= battleSlots {
		return
	}
	if free := freeMemoryMB(); free >= 0 && free < battleMinFreeMB {
		if !low {
			a.logf("[SAVAS] Bos bellek az (%d MB), yeni sahne sunucusu acilmadi", free)
		}
		a.mu.Lock()
		a.sceneMemoryLow = true
		a.mu.Unlock()
		return
	}
	a.mu.Lock()
	a.sceneMemoryLow = false
	a.mu.Unlock()
	a.logf("[SAVAS] Sahne sunuculari dolmak uzere, %s aciliyor (istenen %d)", battleServerName(slot), want)
	a.launchBattle(slot)
}

func (a *App) launchBattle(slot int) {
	if err := prepareServerLogs(a.root); err != nil {
		a.logf("[GUNLUK] %s icin Logs hazirlanamadi: %v", battleServerName(slot), err)
		return
	}
	ensureBattleFiles(a.root, slot, a.log)
	cmdFile := filepath.Join("Modules", modName, "server", fmt.Sprintf("battle_%d.txt", slot))
	if _, err := os.Stat(a.path(cmdFile)); err != nil {
		a.logf("[SAVAS] Komut dosyasi yok: %s", cmdFile)
		return
	}
	a.mu.Lock()
	apass, rules, exe := a.adminPass, a.hostWorld.Rules, a.battleRun
	a.mu.Unlock()
	if exe == "" {
		exe = battleExe
	}
	applyAdminPass(a.path(cmdFile), apass)
	applyBattleRules(a.path(cmdFile), rules)
	args := []string{"--config-path", filepath.Join("Modules", modName, "server", fmt.Sprintf("battle_config_%d.ini", slot)),
		"-r", cmdFile, "--module", modName}
	cmd, err := startServerProcess(a.path(exe), args, a.root)
	if err != nil {
		a.logf("[SAVAS] %s baslatilamadi: %v", battleServerName(slot), err)
		return
	}
	ph := newProcHandle(cmd)
	a.mu.Lock()
	a.battleCmds[slot] = ph
	if a.battleRetry != nil {
		retry := a.battleRetry[slot]
		retry.started = time.Now()
		a.battleRetry[slot] = retry
	}
	a.mu.Unlock()
	a.logf("[SAVAS] %s baslatildi (PID %d, UDP %d)", battleServerName(slot), cmd.Process.Pid, 7241+2*slot)
}

func (a *App) checkBattleServers() {
	a.mu.Lock()
	dead := []int{}
	for s, c := range a.battleCmds {
		if c.alive() {
			continue
		}
		// Back off when a scene server dies soon after each start (1, 2, 4 ... 30 s).
		retry := a.battleRetry[s]
		if time.Since(retry.started) < retry.wait {
			continue
		}
		if time.Since(retry.started) > time.Minute+retry.wait {
			retry.wait = time.Second
		} else {
			retry.wait = min(max(2*retry.wait, time.Second), 30*time.Second)
		}
		retry.started = time.Now()
		a.battleRetry[s] = retry
		dead = append(dead, s)
	}
	a.mu.Unlock()
	for _, s := range dead {
		a.logf("[SAVAS] %s kapandi, yeniden baslatiliyor...", battleServerName(s))
		a.launchBattle(s)
	}
}

func (a *App) stopBattleServers() {
	a.mu.Lock()
	cmds := a.battleCmds
	a.battleCmds = map[int]*procHandle{}
	a.mu.Unlock()
	for s, c := range cmds {
		if c.alive() {
			c.kill()
			a.logf("[SAVAS] %s durduruldu", battleServerName(s))
		}
	}
}

func (a *App) stopServers() {
	a.mu.Lock()
	cmd, ours := a.serverCmd, a.serverOurs
	ready, slot := !a.waitingServer, a.hostWorld.Slot
	a.serverCmd, a.serverOurs = nil, false // pollLoop must not take this for a crash
	a.waitingServer = false
	a.worldPaused = false
	a.mu.Unlock()
	if ours && ready && cmd != nil && cmd.alive() {
		a.saveBeforeClosing(cmd, slot)
	}
	a.stopBattleServers()
	if ours && cmd != nil && cmd.alive() {
		cmd.kill()
	}
	a.endSession("host")
}

// saveRequestFile is a mark for the console helper of one campaign server: save the world now.
func saveRequestFile(pid int) string {
	return filepath.Join(os.TempDir(), fmt.Sprintf("coopx_save_%d", pid))
}

func pauseRequestFile(pid int) string {
	return filepath.Join(os.TempDir(), fmt.Sprintf("coopx_pause_%d", pid))
}

func resumeRequestFile(pid int) string {
	return filepath.Join(os.TempDir(), fmt.Sprintf("coopx_resume_%d", pid))
}

var pauseState = regexp.MustCompile(`\[COOP\] PAUSE[ _]STATE: ([01])`)

// lastPause: what the server said last about a pause in this piece of its log.
func lastPause(log []byte) (paused, found bool) {
	all := pauseState.FindAllSubmatch(log, -1)
	if len(all) == 0 {
		return false, false
	}
	return all[len(all)-1][1][0] == '1', true
}

// newLines reads the whole lines written behind the offset and returns where the next look starts.
func newLines(path string, from int64) ([]byte, int64) {
	f, err := os.Open(path)
	if err != nil {
		return nil, from
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == from {
		return nil, from
	}
	if info.Size() < from {
		from = 0 // a new log
	}
	data := make([]byte, info.Size()-from)
	n, _ := f.ReadAt(data, from)
	end := bytes.LastIndexByte(data[:n], '\n') + 1
	return data[:end], from + int64(end)
}

// watchPause: the host can pause the map in the game too (Ctrl+P, camp menu). The button follows the server.
func (a *App) watchPause(process *procHandle, from int64) {
	path := a.path(filepath.Join("Logs", campaignLogFile))
	for {
		var data []byte
		data, from = newLines(path, from)
		if paused, found := lastPause(data); found {
			a.mu.Lock()
			if a.serverCmd == process {
				a.worldPaused = paused
			}
			a.mu.Unlock()
		}
		select {
		case <-process.done:
			return
		case <-time.After(time.Second):
		}
	}
}

// SetWorldPaused lets only the host pause or resume campaign map time via the local console helper.
func (a *App) SetWorldPaused(paused bool) bool {
	a.mu.Lock()
	cmd, ours, waiting := a.serverCmd, a.serverOurs, a.waitingServer
	a.mu.Unlock()
	if !ours || waiting || cmd == nil || !cmd.alive() || cmd.cmd == nil || cmd.cmd.Process == nil {
		return false
	}
	pid := cmd.cmd.Process.Pid
	var target, opposite string
	if paused {
		target, opposite = pauseRequestFile(pid), resumeRequestFile(pid)
	} else {
		target, opposite = resumeRequestFile(pid), pauseRequestFile(pid)
	}
	_ = os.Remove(opposite)
	if os.WriteFile(target, nil, 0o600) != nil {
		return false
	}
	a.mu.Lock()
	a.worldPaused = paused
	a.mu.Unlock()
	if paused {
		a.log("[HARITA] Ev sahibi haritayi duraklatma istegi gonderdi.")
	} else {
		a.log("[HARITA] Ev sahibi haritayi devam ettirme istegi gonderdi.")
	}
	return true
}

const closingSaveLimit = 10 * time.Second

// closingSaveResult only accepts the explicit verification marker for the selected slot.
func closingSaveResult(data []byte, slot int) int {
	result := 0
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.ReplaceAll(line, "KAYIT_ODA:", "KAYIT ODA:")
		_, value, ok := strings.Cut(line, "[COOP] KAYIT ODA: ")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if value == fmt.Sprintf("verified slot=%d", slot) {
			result = 1
		} else if value == "failed" || strings.HasPrefix(value, "verified slot=") {
			result = -1
		}
	}
	return result
}

// closeSaveDigest checks the actual selected file; an absent file is valid for a new world.
func closeSaveDigest(root string, slot int, backup bool) (string, bool) {
	paths, err := worldSaveFiles(root, slot)
	if err != nil || len(paths) > 1 {
		return "", false
	}
	if len(paths) == 0 {
		return "", true
	}
	data, err := os.ReadFile(paths[0])
	if err != nil || len(data) == 0 {
		return "", false
	}
	digest := sha(data)
	if backup {
		// Keep one independently verified prior file per slot, outside the save scan.
		target := paths[0] + ".closing-backup"
		if err := writeFileAtomic(target, data); err != nil {
			return "", false
		}
		copy, err := os.ReadFile(target)
		if err != nil || sha(copy) != digest {
			return "", false
		}
	}
	return digest, true
}

// saveBeforeClosing asks the running world for a verified final save. Retry once on an explicit failure.
func (a *App) saveBeforeClosing(process *procHandle, slot int) {
	if process.cmd == nil || process.cmd.Process == nil {
		return
	}
	before, inspectOK := closeSaveDigest(a.root, slot, true)
	request := saveRequestFile(process.cmd.Process.Pid)
	defer os.Remove(request)
	deadline := time.Now().Add(closingSaveLimit)
	a.logf("[KAYIT] Oda kapanmadan dunya kaydediliyor (yuva %d) / Saving world before closing", slot)
	for attempt := 0; attempt < 2 && inspectOK && process.alive() && time.Now().Before(deadline); attempt++ {
		mark := a.serverLogState()
		if os.WriteFile(request, nil, 0o600) != nil {
			break
		}
		result := 0
		received := waitForSave(process, time.Until(deadline), func() bool {
			data, err := os.ReadFile(a.path(filepath.Join("Logs", campaignLogFile)))
			if err != nil {
				return false
			}
			result = closingSaveResult(newServerLog(data, mark), slot)
			return result != 0
		})
		if !received {
			break
		}
		if result == 1 {
			after, ok := closeSaveDigest(a.root, slot, false)
			if ok && after != "" && after != before {
				a.log("[KAYIT] Dunya kaydi dogrulandi. / World save verified.")
				return
			}
		}
	}
	a.log("[KAYIT] Son kayit dogrulanamadi; ilerleme kaybi olabilir. / Final save could not be verified; progress may be lost.")
}

func waitForSave(process *procHandle, limit time.Duration, saved func() bool) bool {
	for end := time.Now().Add(limit); time.Now().Before(end) && process.alive(); time.Sleep(100 * time.Millisecond) {
		if saved() {
			return true
		}
	}
	return false
}

func (a *App) StopHost() {
	a.worldMu.Lock()
	defer a.worldMu.Unlock()
	a.stopHost()
}

func (a *App) stopHost() {
	a.mu.Lock()
	ht, lid := a.hostTun, a.hostLobby
	a.hostTun, a.hostLobby = nil, 0
	a.mu.Unlock()
	if ht != nil {
		ht.Stop()
	}
	if lid != 0 {
		a.steam.LeaveLobby(lid)
	}
	a.stopServers()
	a.closeGame()
	if lid != 0 {
		a.log("Dunya kapatildi.")
	}
}

func (a *App) Invite(friend uint64) {
	a.mu.Lock()
	lid := a.hostLobby
	name := ""
	for _, f := range a.friends {
		if f.SteamID == friend {
			name = f.Name
		}
	}
	a.mu.Unlock()
	if lid == 0 {
		return
	}
	if a.steam.Invite(lid, friend) {
		a.setStatus("st_invite_sent", "ok", "name", name)
	} else {
		a.setStatus("st_invite_sent", "err", "name", name)
	}
}

// ---------------------------------------------------------------- katilma

func (a *App) RefreshLobbies() {
	a.mu.Lock()
	if a.busy || !a.steam.Ready() || a.clientLobby != 0 {
		a.mu.Unlock()
		return
	}
	a.busy = true
	own := a.hostLobby
	a.mu.Unlock()
	defer a.setBusy(false)
	a.setStatus("st_searching", "")
	ls := []Lobby{}
	for _, l := range a.steam.ListLobbies() {
		if l.LobbyID != own && l.Version == versionTag {
			ls = append(ls, l)
		}
	}
	a.mu.Lock()
	a.lobbies = ls
	a.mu.Unlock()
	a.setStatus("st_rooms", "", "count", strconv.Itoa(len(ls)))
}

// Join: password bos ve oda sifreliyse arayuze "need_password" doner
func (a *App) Join(lobby uint64, password string) (result string) {
	// A room search that is still running must not swallow the click or the invite.
	for wait := time.Now(); time.Since(wait) < 10*time.Second; time.Sleep(100 * time.Millisecond) {
		a.mu.Lock()
		searching := a.busy && a.clientLobby == 0 && a.hostLobby == 0 && a.serverCmd == nil
		a.mu.Unlock()
		if !searching {
			break
		}
	}
	a.mu.Lock()
	if a.busy || a.clientLobby != 0 || a.hostLobby != 0 || !a.steam.Ready() {
		a.mu.Unlock()
		return "busy"
	}
	a.busy = true
	a.diagnosticRole = "guest"
	name := ""
	for _, l := range a.lobbies {
		if l.LobbyID == lobby {
			name = l.Name
		}
	}
	for _, l := range a.lanRooms {
		if l.LobbyID == lobby {
			name = l.Name
		}
	}
	shown := a.settings.LAN
	a.mu.Unlock()
	defer a.setBusy(false)
	a.steam.SetLAN(shown || a.isLANRoom(lobby)) // counts for this connection
	if _, err := os.Stat(a.path(clientExe)); err != nil {
		a.fail("err_exe", "path", a.path(clientExe))
		return "error"
	}
	compatibility := roomIdentity(a.root)
	if compatibility == "" {
		a.fail("err_save_module")
		return "error"
	}
	a.beginSession("guest")
	defer func() {
		if result != "ok" {
			a.endSession("guest")
		}
	}()
	a.setStatus("st_joining", "warn", "name", name)
	joined := false
	lobbyStart := time.Now()
	resultCode := -1
	for try := 0; try < 3 && !joined; try++ {
		if try > 0 {
			time.Sleep(time.Second)
		}
		started := time.Now()
		joined, resultCode = a.steam.JoinLobby(lobby)
		a.connectionMetric("lobby_join_attempt", time.Since(started), resultCode)
	}
	a.connectionMetric("lobby_join", time.Since(lobbyStart), resultCode)
	if !joined {
		a.setStatus("st_idle", "")
		a.fail("err_lobby_join")
		return "error"
	}
	a.recordDiagnostic("steam_lobby_joined", 0)
	if name == "" {
		name = a.steam.LobbyData(lobby, "name")
	}
	hostVersion := a.steam.LobbyData(lobby, "version")
	hostCompatibility := a.steam.LobbyData(lobby, "compatibility")
	roomToken := a.steam.LobbyData(lobby, "room_token")
	for wait := time.Now(); (hostVersion == "" || hostCompatibility == "" || roomToken == "") && time.Since(wait) < 5*time.Second; hostVersion = a.steam.LobbyData(lobby, "version") {
		a.steam.Pump() // room data can arrive shortly after the join
		time.Sleep(100 * time.Millisecond)
		hostCompatibility = a.steam.LobbyData(lobby, "compatibility")
		roomToken = a.steam.LobbyData(lobby, "room_token")
	}
	if hostVersion != versionTag || a.steam.LobbyData(lobby, lobbyTagKey) != lobbyTagVal {
		a.steam.LeaveLobby(lobby)
		a.setStatus("st_idle", "")
		a.failVersion(hostVersion)
		return "error"
	}
	if hostCompatibility != compatibility || len(roomToken) != 32 {
		a.steam.LeaveLobby(lobby)
		a.setStatus("st_idle", "")
		if theirs, mine, other := otherWSE(hostCompatibility, compatibility); other {
			a.fail("err_wse2_room", "host", theirs, "mine", mine)
			return "error"
		}
		a.fail("err_package_compatibility")
		return "error"
	}
	if a.steam.LobbyData(lobby, "has_password") == "1" && password == "" {
		a.steam.LeaveLobby(lobby)
		a.setStatus("st_idle", "")
		return "need_password"
	}
	host := a.steam.LobbyOwner(lobby)
	advertised, _ := strconv.ParseUint(a.steam.LobbyData(lobby, "host_sid"), 10, 64)
	if host == 0 || (advertised != 0 && advertised != host) {
		a.steam.LeaveLobby(lobby)
		a.setStatus("st_idle", "")
		a.fail("err_host_id")
		return "error"
	}
	if run := a.steam.LobbyData(lobby, "diagnostic_run"); reportLabel.MatchString(run) {
		a.mu.Lock()
		a.metricRun = run
		a.mu.Unlock()
		a.connectionMetric("room_linked", 0, 0)
	}
	a.log("Dunyaya baglaniliyor")
	ct := NewClientTunnel(a.steam, host, serverPort, password, battlePorts(), a.log)
	ct.compatibility, ct.room = compatibility, roomToken
	ct.onState = func(state string) { a.onLinkState(ct, state) }
	ct.onWorld = func(bool) { a.onWorldState(ct) }
	a.guestMu.Lock()
	a.guestRelaunch, a.guestWorld = false, 0
	a.guestMu.Unlock()
	if code, err := ct.ConnectAndStart(60 * time.Second); err != nil {
		a.steam.LeaveLobby(lobby)
		a.setStatus("st_idle", "")
		a.log("[TUNEL-ISTEMCI] Baglanti basarisiz")
		switch code {
		case "bad_pass":
			a.fail("err_bad_pass")
		case "bad_package", "bad_room":
			a.fail("err_package_compatibility")
		case "duplicate":
			a.fail("err_duplicate_connection")
		case "bad_version":
			a.failVersion(ct.hostVersion)
		case "port":
			a.fail("err_port")
		default:
			if a.steam.RelayAvailable() != 100 {
				a.fail("err_relay")
			} else {
				a.fail("err_host_timeout")
			}
		}
		return "error"
	}
	a.mu.Lock()
	a.clientLobby = lobby
	a.clientTun = ct
	a.mu.Unlock()
	if ct.hostClosed.Load() {
		a.onLinkState(ct, "closed")
		return "error"
	}
	a.recordDiagnostic("tunnel_authenticated", 0)
	if !ct.WorldUp() { // joined while the host's world restarts: open the game when it is back
		a.guestMu.Lock()
		a.guestRelaunch = true
		a.guestMu.Unlock()
		a.setStatus("st_world_recovering", "warn")
		if ct.WorldUp() { // it came back in between
			a.onWorldState(ct)
		}
		return "ok"
	}
	a.setStatus("st_join_ready", "ok")
	if result := a.LaunchGame(); result != "ok" && result != "running" {
		a.Leave()
		return "error"
	}
	return "ok"
}

func (a *App) failVersion(host string) {
	if host == "" {
		host = "?"
	}
	a.fail("err_lobby_version", "host", host, "mine", versionTag)
}

// onLinkState runs on the tunnel goroutine: only report, and leave from another goroutine.
func (a *App) onLinkState(ct *ClientTunnel, state string) {
	a.mu.Lock()
	current := a.clientTun == ct
	a.mu.Unlock()
	if !current {
		return
	}
	a.recordDiagnostic("tunnel_state_"+state, 0)
	a.connectionMetric("link_"+state, 0, 0)
	switch state {
	case "weak":
		a.setStatus("st_link_weak", "warn")
	case "lost":
		a.setStatus("st_link_lost", "err")
	case "ok":
		a.setStatus("st_link_ok", "ok")
	case "closed":
		go func() {
			a.Leave()
			a.fail("err_host_closed")
		}()
	}
}

func (a *App) Leave() {
	a.mu.Lock()
	ct, lid := a.clientTun, a.clientLobby
	a.clientTun, a.clientLobby = nil, 0
	a.mu.Unlock()
	if ct != nil {
		ct.Stop()
		a.endSession("guest")
	}
	if lid != 0 {
		a.steam.LeaveLobby(lid)
		a.closeGame()
		a.setStatus("st_left", "")
	}
}

// ---------------------------------------------------------------- oyun

func (a *App) LaunchGame() string {
	a.gameMu.Lock()
	defer a.gameMu.Unlock()
	a.mu.Lock()
	gc := a.gameCmd
	canLaunch := !a.waitingServer && ((a.hostLobby != 0 && a.serverOurs) || a.clientLobby != 0)
	a.mu.Unlock()
	if !canLaunch {
		a.fail("err_launch_not_ready")
		return "not_ready"
	}
	if gc != nil && gc.alive() {
		return "running"
	}
	if processRunning(clientExe) {
		a.fail("err_game_process")
		return "error"
	}
	if !verifyCampaignModule(a.path(filepath.Join("Modules", modName))) {
		a.fail("err_save_module")
		return "error"
	}
	if fileSHA256(a.path(clientExe)) != wseOf(a.root).clientSum {
		a.fail("err_wse2_version")
		return "error"
	}
	args := []string{"--config-path", filepath.Join("Modules", modName, "client", "rgl_config.ini"), "--module", modName,
		"--no-intro", "--address", "127.0.0.1", "--campaign"}
	a.useLauncherLanguage()
	a.mu.Lock()
	key := 0
	if a.hostLobby != 0 && a.serverOurs {
		key = a.hostKey
	}
	a.mu.Unlock()
	if err := setClientHostKey(a.root, key); err != nil {
		a.logf("[EV] Ev sahibi numarasi yazilamadi: %v", err) // the first character of the world stays the host
	}
	voiceNumber := newHostKey()
	if err := setClientNumber(a.root, "voice_key", voiceNumber); err != nil {
		a.logf("[SES] Ses numarasi yazilamadi: %v", err) // everything but the voice works
		voiceNumber = 0
	}
	cursor := newClientLogCursor(clientMetricPath(a.root))
	started := time.Now()
	cmd, err := startGameProcess(a.path(clientExe), args, a.root)
	if err != nil {
		a.logf("Oyun baslatilamadi: %v", err)
		a.fail("err_exe", "path", a.path(clientExe))
		return "error"
	}
	ph := newProcHandle(cmd)
	a.mu.Lock()
	a.gameCmd, a.voiceNumber = ph, uint32(voiceNumber)
	a.metricGame++
	game, run, attempt, role := a.metricGame, a.metricRun, a.metricAttempt, a.diagnosticRole
	sessionStart := a.metricStart
	a.mu.Unlock()
	a.logf("Oyun acildi (PID %d)", cmd.Process.Pid)
	a.recordDiagnostic("game_process_started", 0)
	a.connectionMetric("game_process_started", time.Since(started), game)
	go a.watchClientConnection(ph, cursor, started, game, run, attempt, role)
	go func() {
		<-ph.done
		a.recordDiagnostic("game_process_exit", ph.exitCode)
		a.logf("Oyun kapandi: kod=0x%X, %.0f sn acik kaldi", uint32(ph.exitCode), time.Since(started).Seconds()) // v56b: 0 = he left, anything else = it fell
		a.connectionMetricFor(run, attempt, role, sessionStart, "game_process_exit", time.Since(started), ph.exitCode)
	}()
	return "ok"
}

func (a *App) closeGame() {
	a.gameMu.Lock()
	defer a.gameMu.Unlock()
	a.mu.Lock()
	gc := a.gameCmd
	a.gameCmd = nil
	a.mu.Unlock()
	if gc != nil && gc.alive() {
		gc.kill()
		select { // a restart right after this must not find the old game still closing
		case <-gc.done:
		case <-time.After(5 * time.Second):
		}
	}
}

func (a *App) Shutdown() {
	if a.stopPoll != nil {
		close(a.stopPoll)
	}
	a.StopHost()
	a.Leave()
	a.steam.Shutdown()
}
