package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"
)

//go:embed ui
var uiFS embed.FS

const uiAddr = "127.0.0.1:7388"
const appVersion = "X1"

// The package a player runs. Packages of one protocol look alike otherwise.
const buildName = "X1"

// Only packages for testers offer test worlds with the cheat menu:
// go build -ldflags "-H=windowsgui -X main.testBuild=1"
var testBuild = ""

var (
	lastPing   time.Time
	uiLeft     bool // the page said good-bye and has not been seen since
	pingMu     sync.Mutex
	worldCache struct {
		sync.Mutex
		t    time.Time
		data map[int]bool
	}
)

func touchPing() { pingMu.Lock(); lastPing, uiLeft = time.Now(), false; pingMu.Unlock() }

// uiGone decides that nobody looks at the launcher any more. A browser wakes the page of a covered or
// minimised window only once a minute, and that must not close a world people are playing in.
func uiGone(inSession bool) bool {
	pingMu.Lock()
	defer pingMu.Unlock()
	limit := 8 * time.Second
	if inSession && !uiLeft {
		limit = 150 * time.Second
	}
	return time.Since(lastPing) >= limit
}

func main() {
	if len(os.Args) == 3 && os.Args[1] == "--campaign-tick-helper" {
		pid, err := strconv.ParseUint(os.Args[2], 10, 32)
		if err == nil && pid != 0 {
			err = campaignTickHelper(uint32(pid))
		} else {
			err = fmt.Errorf("invalid campaign process ID")
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	exe, _ := os.Executable()
	exe, _ = filepath.EvalSymlinks(exe)
	exeDir := filepath.Dir(exe)
	if d := os.Getenv("COOP_EXEDIR"); d != "" { // gelistirme
		exeDir = d
	}

	ln, err := net.Listen("tcp", uiAddr)
	if err != nil {
		// zaten acik: mevcut pencereyi tekrar ac
		openAppWindow("http://"+uiAddr+"/", filepath.Join(settingsDir(), "ui-profile"))
		return
	}

	root := os.Getenv("COOP_ROOT")
	if root == "" {
		if saved := loadSettings("").WarbandRoot; isWarbandRoot(saved) && saved != "" {
			root = saved
		}
	}
	if root == "" {
		root = findWarbandRoot(exeDir)
	}
	app := NewApp(root, exeDir)
	if root == "" || !isWarbandRoot(root) {
		app.setupError = "err_no_warband"
	} else {
		app.setupRunning = true
		go app.Setup()
	}

	mux := http.NewServeMux()
	sub, _ := fs.Sub(uiFS, "ui")
	mux.Handle("/", noCache(http.FileServer(http.FS(sub))))
	registerAPI(mux, app)
	srv := &http.Server{Handler: localUI(mux), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	go srv.Serve(ln)

	touchPing()
	win := openAppWindow("http://"+uiAddr+"/", filepath.Join(settingsDir(), "ui-profile"))
	done := make(chan struct{})
	if win != nil {
		go func() {
			win.Wait()
			// Edge pencereyi baska bir surece devrettiyse hemen biter: o zaman nabza bak
			for !uiGone(app.inSession()) {
				time.Sleep(time.Second)
			}
			close(done)
		}()
	} else {
		go func() {
			time.Sleep(20 * time.Second)
			for !uiGone(app.inSession()) {
				time.Sleep(time.Second)
			}
			close(done)
		}()
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	select {
	case <-done:
	case <-sig:
	case <-quitCh:
	}
	app.Shutdown()
	srv.Close()
}

var quitCh = make(chan struct{})
var quitOnce sync.Once

func noCache(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		h.ServeHTTP(w, r)
	})
}

func localUI(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if r.Host != uiAddr || (origin != "" && origin != "http://"+uiAddr) ||
			r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

type req struct {
	On       bool   `json:"on"`
	TestMode bool   `json:"test_mode"`
	Testers  string `json:"testers"`
	Name     string `json:"name"`
	Slot     *int   `json:"slot"`
	New      bool   `json:"new"`
	Password string `json:"password"`
	ID       string `json:"id"`
	Lang     string `json:"lang"`
	Root     string `json:"root"`
	Rules    *Rules `json:"rules"`
	Key      string `json:"key"`
	Volume   int    `json:"volume"`
	Hold     bool   `json:"hold"`
}

func worldsWithSaves(a *App, ws []World) map[int]bool {
	a.mu.Lock()
	root := a.root
	a.mu.Unlock()
	worldCache.Lock()
	defer worldCache.Unlock()
	if worldCache.data != nil && time.Since(worldCache.t) < 4*time.Second && len(worldCache.data) == len(ws) {
		return worldCache.data
	}
	m := map[int]bool{}
	for _, w := range ws {
		if root != "" {
			saves, err := worldSaveFiles(root, w.Slot)
			m[w.Slot] = err != nil || len(saves) > 0
		}
	}
	worldCache.data, worldCache.t = m, time.Now()
	return m
}

func registerAPI(mux *http.ServeMux, a *App) {
	mux.HandleFunc("/api/diagnostics", a.serveDiagnostics)
	post := func(path string, fn func(r req) interface{}) {
		mux.HandleFunc(path, func(w http.ResponseWriter, hr *http.Request) {
			// Yalnizca kendi arayuzumuzden gelen istekler (baska sitelerin yerel API'ye erismesini engeller)
			if hr.Method != http.MethodPost || hr.Header.Get("X-Coop") != "1" {
				http.Error(w, "forbidden", 403)
				return
			}
			decoder := json.NewDecoder(http.MaxBytesReader(w, hr.Body, 8192))
			var r *req
			if err := decoder.Decode(&r); err != nil || r == nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
				w.WriteHeader(http.StatusBadRequest)
				writeJSON(w, map[string]string{"result": "error"})
				return
			}
			res := fn(*r)
			if res == nil {
				res = map[string]string{"result": "ok"}
			}
			writeJSON(w, res)
		})
	}
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, hr *http.Request) {
		touchPing()
		a.mu.Lock()
		ws := sortedWorlds(a.settings.Worlds)
		a.mu.Unlock()
		saves := worldsWithSaves(a, ws)
		type wv struct {
			World
			HasSave bool `json:"has_save"`
		}
		wl := []wv{}
		for _, x := range ws {
			wl = append(wl, wv{x, saves[x.Slot]})
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		running := 0
		for _, c := range a.battleCmds {
			if c.alive() {
				running++
			}
		}
		game := a.gameCmd != nil && a.gameCmd.alive()
		logs := a.logLines
		if len(logs) > 200 {
			logs = logs[len(logs)-200:]
		}
		name := ""
		ready := a.steam.Ready()
		if ready {
			name = a.steam.PersonaName()
		}
		invite := ""
		if a.pendingJoinPwd != 0 {
			invite = strconv.FormatUint(a.pendingJoinPwd, 10)
			a.pendingJoinPwd = 0
		}
		writeJSON(w, map[string]interface{}{
			"invite_locked": invite,
			"version":       appVersion,
			"build":         buildName,
			"lang":          a.settings.Lang,
			"direct":        a.settings.Direct,
			"lan":           a.settings.LAN,
			"voice":         a.voice.view(time.Now()),
			"lan_rooms":     a.lanRooms,
			"lan_busy":      a.lanBusy,
			"lan_asked":     a.lanAsked,
			"rules":         defaultRules(),
			"test_build":    testBuild == "1",
			"steam_ready":   ready,
			"steam_error":   a.steamError,
			"persona":       name,
			"relay":         a.relay,
			"busy":          a.busy,
			"hosting":       a.serverCmd != nil,
			"paused":        a.worldPaused,
			"joined":        a.clientLobby != 0,
			"waiting":       a.waitingServer,
			"game":          game,
			"battles":       running,
			"battle_max":    battleSlots,
			"status":        a.status,
			"errors":        a.errors,
			"worlds":        wl,
			"friends":       a.friends,
			"lobbies":       a.lobbies,
			"log":           logs,
			"setup_error":   a.setupError,
			"setup_file":    a.setupFile,
			"root":          a.root,
			"world_max":     maxWorlds,
		})
	})
	post("/api/setup/root", func(r req) interface{} {
		if !a.selectWarbandRoot(r.Root) {
			return map[string]string{"result": "error"}
		}
		worldCache.Lock()
		worldCache.data = nil
		worldCache.Unlock()
		return nil
	})
	mux.HandleFunc("/api/strings", func(w http.ResponseWriter, hr *http.Request) {
		b, _ := uiFS.ReadFile("ui/strings.json")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Write(b)
	})
	post("/api/lang", func(r req) interface{} {
		if r.Lang == "pt" || slices.Contains(gameLanguages, r.Lang) {
			a.mu.Lock()
			a.settings.Lang = r.Lang
			saveSettings(a.settings)
			a.mu.Unlock()
			if written, err := setGameLanguage(r.Lang); err != nil {
				a.logf("[DIL] Oyunun dili yazilamadi: %v", err)
			} else if written {
				a.logf("[DIL] Oyunun dili: %s", r.Lang)
				a.setStatus("st_game_lang", "ok")
			}
		}
		return nil
	})
	post("/api/direct", func(r req) interface{} {
		a.mu.Lock()
		a.settings.Direct = r.On
		saveSettings(a.settings)
		a.mu.Unlock()
		a.steam.SetDirect(r.On) // counts for the next connection
		a.logf("[STEAM] Dogrudan baglanti: %v", r.On)
		return nil
	})
	post("/api/voice", func(r req) interface{} { a.SetVoice(r.On, r.Key, r.Volume, r.Hold); return nil })
	post("/api/voice/test", func(r req) interface{} { a.voice.startTest(time.Now()); return nil })
	post("/api/voice/mute", func(r req) interface{} {
		if id, err := strconv.ParseUint(r.ID, 10, 8); err == nil {
			a.voice.mute(uint8(id), r.On)
		}
		return nil
	})
	post("/api/lan", func(r req) interface{} { a.setLAN(r.On); return nil })
	post("/api/lan/search", func(r req) interface{} { go a.SearchLAN(); return nil })
	// The page closes or reloads. A reload is back within the second.
	post("/api/bye", func(r req) interface{} {
		pingMu.Lock()
		uiLeft = true
		pingMu.Unlock()
		return nil
	})
	post("/api/world/rules", func(r req) interface{} {
		if r.Slot == nil || r.Rules == nil || !a.SetRules(*r.Slot, *r.Rules) {
			return map[string]string{"result": "error"}
		}
		return nil
	})
	post("/api/world/new", func(r req) interface{} {
		rules := defaultRules()
		if r.Rules != nil {
			rules = *r.Rules
		}
		w, ok := a.NewWorld(r.Name, r.TestMode && testBuild == "1", rules)
		if !ok {
			return map[string]string{"result": "error"}
		}
		worldCache.Lock()
		worldCache.data = nil
		worldCache.Unlock()
		return map[string]interface{}{"result": "ok", "slot": w.Slot}
	})
	post("/api/world/delete", func(r req) interface{} {
		if r.Slot == nil {
			return map[string]string{"result": "error"}
		}
		a.DeleteWorld(*r.Slot)
		worldCache.Lock()
		worldCache.data = nil
		worldCache.Unlock()
		return nil
	})
	post("/api/host", func(r req) interface{} {
		if r.Slot == nil {
			return map[string]string{"result": "error"}
		}
		go a.Host(*r.Slot, r.New, r.Password, r.Testers)
		return nil
	})
	post("/api/stop", func(r req) interface{} {
		go func() {
			a.StopHost()
			a.setStatus("st_world_closed", "")
		}()
		return nil
	})
	post("/api/pause", func(r req) interface{} {
		if !a.SetWorldPaused(r.On) {
			return map[string]string{"result": "error"}
		}
		return map[string]interface{}{"result": "ok", "paused": r.On}
	})
	post("/api/refresh", func(r req) interface{} {
		go a.RefreshLobbies()
		go a.refreshFriends()
		return nil
	})
	post("/api/join", func(r req) interface{} {
		id, _ := strconv.ParseUint(r.ID, 10, 64)
		return map[string]string{"result": a.Join(id, r.Password)}
	})
	post("/api/leave", func(r req) interface{} { a.Leave(); return nil })
	post("/api/invite", func(r req) interface{} {
		id, _ := strconv.ParseUint(r.ID, 10, 64)
		a.Invite(id)
		return nil
	})
	post("/api/game", func(r req) interface{} {
		res := a.LaunchGame()
		if res == "ok" {
			a.setStatus("st_game", "ok")
		}
		return map[string]string{"result": res}
	})
	post("/api/quit", func(r req) interface{} {
		quitOnce.Do(func() { close(quitCh) })
		return nil
	})
	_ = fmt.Sprint
}
