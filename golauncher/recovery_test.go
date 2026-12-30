package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func waitFor(t *testing.T, what string, limit time.Duration, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timeout: " + what)
}

func TestGuestFollowsWorldRestart(t *testing.T) {
	p := newTunnelPair(t, nil)
	defer p.host.Stop()
	var mu sync.Mutex
	var news []bool
	p.client.onWorld = func(up bool) { mu.Lock(); news = append(news, up); mu.Unlock() }
	count := func(n int) func() bool {
		return func() bool { mu.Lock(); defer mu.Unlock(); return len(news) == n }
	}
	p.connect(t)
	defer p.client.Stop()
	waitFor(t, "first state", time.Second, func() bool { return p.client.world.Load() == 1 })
	time.Sleep(300 * time.Millisecond) // repeated with every PONG, but nothing changed
	if !count(0)() || !p.client.WorldUp() {
		t.Fatalf("a healthy world was reported as a change: %v", news)
	}
	p.host.SetWorld(false)
	p.host.SetWorld(false)
	waitFor(t, "down", time.Second, count(1))
	if p.client.WorldUp() {
		t.Fatal("world should be down")
	}
	p.host.SetWorld(true)
	waitFor(t, "up", time.Second, count(2))
	// The game traffic of the same tunnel survives the restart.
	if s := sampleUDP(t, p.port, 10, 1, time.Second); s.Received != 10 {
		t.Fatalf("after restart: %+v", s)
	}
	// A guest that is cut off during the whole restart still learns about it.
	p.setDead(true)
	p.waitState(t, "weak")
	p.host.SetWorld(false)
	p.host.SetWorld(true)
	p.setDead(false)
	waitFor(t, "missed restart", 5*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(news) > 2 && news[len(news)-1] && p.client.world.Load() == 5
	})
}

func TestPeakRateIsMeasuredPerReport(t *testing.T) {
	var s sendStats
	steam := simulatedSteam{id: 1, link: newSimulatedLink()}
	for i := 0; i < 200; i++ {
		s.send(steam, 2, make([]byte, 1024), chData)
	}
	first, second := s.line(steam, 2), s.line(steam, 2)
	if !strings.Contains(first, "kb=200 peak_kbs=") || strings.Contains(first, "peak_kbs=0") || !strings.HasSuffix(second, "peak_kbs=0") {
		t.Fatalf("%s\n%s", first, second)
	}
	var out strings.Builder
	collectDiagnosticEvents(&out, strings.NewReader("[10:11:12] "+first+"\n"))
	if !strings.Contains(out.String(), "peak_kbs=") {
		t.Fatal("report lost the rate: " + out.String())
	}
}

// fakeServer stands in for the campaign server: it writes the lines the launcher waits for.
const fakeServer = `mkdir -p Logs
printf '%s\n' "start $*" >> starts.txt
n=$(wc -l < starts.txt)
{ echo "run $n"; echo "[COOP] Campaign server world initialized"; echo "[COOP] Kampanya sunucusu kayit yuklendi"
echo "[COOP] HAZIR: x"; echo "[COOP] Konsol IPC tetigi aktif."; } > Logs/coopx_campaign_server.log
exec sleep 60
`

func newRecoveryApp(t *testing.T) *App {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the server")
	}
	root := t.TempDir()
	t.Setenv("APPDATA", filepath.Join(root, "appdata"))
	saves := filepath.Join(root, "Mount&Blade Warband WSE2", modName, "Savegames")
	header := binary.LittleEndian.AppendUint32(append([]byte("WRDR"), 0x96, 4, 0, 0), campaignSaveVersion)
	for path, data := range map[string][]byte{filepath.Join(saves, "sg00.sav"): header,
		filepath.Join(root, serverExe): []byte(fakeServer), filepath.Join(root, battleExe): []byte("exec sleep 60\n")} {
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < battleSlots; i++ {
		os.MkdirAll(filepath.Join(root, "Modules", modName, "server"), 0o755)
	}
	// startCampaign writes its session settings from the installed server_config.ini.
	if err := os.WriteFile(filepath.Join(root, "Modules", modName, "server", "server_config.ini"), []byte("[Network]\niServerPort=7240\n\n[Coop]\nbattle_size=200\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := NewApp(root, root)
	a.steam.Init(root)
	a.hostWorld = World{Name: "w", Slot: 0}
	a.worldMu.Lock()
	ph, mark, ok := a.startCampaign(true)
	a.worldMu.Unlock()
	if !ok {
		t.Fatal("start failed")
	}
	if ready, current := a.waitCampaignReady(ph, mark, true); !ready || !current {
		t.Fatal("fake server not ready")
	}
	if !a.openHostLobby("w", "") {
		t.Fatal("no lobby")
	}
	a.mu.Lock()
	a.waitingServer = false
	a.mu.Unlock()
	go a.pollLoop()
	t.Cleanup(func() {
		a.Shutdown()
		if t.Failed() {
			b, _ := os.ReadFile(filepath.Join(root, "starts.txt"))
			c, _ := os.ReadFile(filepath.Join(root, "Logs", campaignLogFile))
			t.Log(string(b), string(c))
			t.Log(strings.Join(a.logLines, "\n"), a.diagnosticLog, a.status)
		}
	})
	return a
}

func (a *App) snapshot() (srv *procHandle, waiting bool, tun *HostTunnel, lobby uint64, errs []Status) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.serverCmd, a.waitingServer, a.hostTun, a.hostLobby, append([]Status(nil), a.errors...)
}

func TestCrashedWorldComesBack(t *testing.T) {
	a := newRecoveryApp(t)
	game := exec.Command("sleep", "60")
	if err := game.Start(); err != nil {
		t.Fatal(err)
	}
	old := newProcHandle(game)
	a.mu.Lock()
	a.gameCmd = old
	a.mu.Unlock()
	first, _, tun, lobby, _ := a.snapshot()
	for crash := 1; crash <= recoveryLimit; crash++ {
		srv, _, _, _, _ := a.snapshot()
		srv.kill()
		waitFor(t, fmt.Sprint("recovery ", crash), 10*time.Second, func() bool {
			now, waiting, _, _, _ := a.snapshot()
			return now != nil && now != srv && now.alive() && !waiting && tun.world.Load() == int64(2*crash+1)
		})
	}
	now, _, tun2, lobby2, errs := a.snapshot()
	if now == first || tun2 != tun || lobby2 != lobby {
		t.Fatal("the room or the tunnel was not kept")
	}
	if old.alive() || len(errs) == 0 {
		t.Fatalf("the host's game was not reopened: %+v", errs) // without a real client the launch itself fails
	}
	starts, _ := os.ReadFile(filepath.Join(a.root, "starts.txt"))
	if n := strings.Count(string(starts), "--load-game --save-no 0"); n != recoveryLimit+1 {
		t.Fatalf("starts=%d\n%s", n, starts)
	}
	// One crash too many: stop instead of looping.
	now.kill()
	waitFor(t, "give up", 10*time.Second, func() bool {
		srv, _, tun, lobby, _ := a.snapshot()
		return srv == nil && tun == nil && lobby == 0
	})
}

func TestHostCanCloseWorldDuringRecovery(t *testing.T) {
	a := newRecoveryApp(t)
	os.WriteFile(filepath.Join(a.root, serverExe), []byte("exec sleep 60\n"), 0o755) // never gets ready
	srv, _, _, _, _ := a.snapshot()
	srv.kill()
	waitFor(t, "recovery start", 5*time.Second, func() bool { now, waiting, _, _, _ := a.snapshot(); return now != srv && waiting })
	done := make(chan struct{})
	go func() { a.StopHost(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("closing the world hangs during recovery")
	}
	time.Sleep(time.Second)
	if now, _, tun, lobby, _ := a.snapshot(); now != nil || tun != nil || lobby != 0 {
		t.Fatal("the world came back after it was closed")
	}
}

// The world opens with six scene servers. The campaign server asks for more through a file.
func TestMoreScenesOnDemand(t *testing.T) {
	a := newRecoveryApp(t)
	a.startBattleServers()
	count := func() int { a.mu.Lock(); defer a.mu.Unlock(); return len(a.battleCmds) }
	ask := func(text string) {
		os.MkdirAll(filepath.Dir(a.scenePoolPath()), 0o755)
		if err := os.WriteFile(a.scenePoolPath(), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	base := count()
	if base > battleStart {
		t.Fatalf("started=%d", base)
	}
	for text, want := range map[string]int{"8": 8, "99": battleSlots, "-3": 0, "x": 0, "123456789": 0, "": 0} {
		if ask(text); a.wantedScenes() != want {
			t.Fatalf("%q -> %d, want %d", text, a.wantedScenes(), want)
		}
	}
}
