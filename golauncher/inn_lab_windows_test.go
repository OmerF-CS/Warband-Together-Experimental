package main

// Opt-in integration test only. Python owns the isolated WSE2 processes. The
// coordinator only passes the six single-use control messages between them.
import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

const innLabChannel = 3871

var innFrame = regexp.MustCompile(`^(WARM [0-9a-f]{32}|(START|READY|STOP|CLOSED|ACK) [0-9a-f]{32} [1-9][0-9]{0,9} 1 60200 1 103 2)$`)

func innLabWorker(ctx context.Context, role string, steam Steam, peer uint64, prefix string, cut chan struct{}) (failure error) {
	module, err := filepath.Abs(os.Getenv("X1_INN_MODULE"))
	if err != nil {
		return err
	}
	cmd := exec.Command("python", "-B", "-u", "../tools/remote_inn.py", role, module)
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	// Close stdin on link failure to unwind the fixture's ExitStack and WSE2.
	outgoing := make(chan string, 8)
	go func() {
		defer close(outgoing)
		scan := bufio.NewScanner(output)
		for scan.Scan() {
			if frame, ok := strings.CutPrefix(scan.Text(), "INN>"); ok {
				outgoing <- frame
			}
		}
	}()
	defer func() {
		input.Close()
		for range outgoing {
		}
		if err := cmd.Wait(); failure == nil {
			failure = err
		}
	}()
	tick := time.NewTicker(4 * time.Millisecond)
	defer tick.Stop()
	steps := []string{"WARM", "START", "READY", "STOP", "CLOSED", "ACK"}
	index := 0
	var nonce, identity string
	var port int
	var route *InnHostRoute
	var worker *InnWorkerRoute
	alive := func() bool {
		stats, ok := steam.SessionInfo(peer)
		return ok && stats.State == 3
	}
	defer func() {
		if route != nil {
			route.Stop()
		}
		if worker != nil {
			worker.Stop()
		}
	}()
	validate := func(frame string, local bool) bool {
		if index == len(steps) || (index%2 == 0) != ((role == "guest") == local) ||
			!innFrame.MatchString(frame) || !strings.HasPrefix(frame, steps[index]+" ") {
			return false
		}
		parts := strings.Fields(frame)
		switch index {
		case 0:
			nonce = parts[1]
		case 1:
			if parts[1] != nonce {
				return false
			}
			identity = strings.Join(parts[1:], " ")
		default:
			if strings.Join(parts[1:], " ") != identity {
				return false
			}
		}
		index++
		return true
	}
	for {
		select {
		case <-cut:
			if role != "guest" || index != 3 {
				return fmt.Errorf("premature simulated disconnect")
			}
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case frame, ok := <-outgoing:
			if !ok {
				if index != len(steps) {
					return fmt.Errorf("%s stopped at step %d", role, index)
				}
				// Keep the sender alive until the reliable ACK has left the queue.
				if role == "host" {
					deadline := time.Now().Add(5 * time.Second)
					for {
						steam.Pump()
						if stats, ok := steam.SessionInfo(peer); ok && stats.PendingReliable == 0 {
							break
						}
						if time.Now().After(deadline) {
							return fmt.Errorf("ACK not drained")
						}
						time.Sleep(20 * time.Millisecond)
					}
				}
				return nil
			}
			if role == "guest" && index == 2 && strings.HasPrefix(frame, "PORT ") && port == 0 {
				port, err = strconv.Atoi(frame[5:])
				if err != nil || port < 45000 || port >= 49000 {
					return fmt.Errorf("invalid local guest port")
				}
				continue
			}
			if !validate(frame, true) {
				return fmt.Errorf("unexpected %s output at step %d", role, index)
			}
			if index == 3 {
				// Only the local WSE2 READY can activate the guest's data path.
				worker, err = NewInnWorkerRoute(steam, peer, identity, 1, port, alive, nil)
				if err != nil {
					return err
				}
				worker.expectedBattle, worker.expectedGeneration = 60200, 1
				worker.Start()
			}
			if index == 4 {
				if route == nil || !route.Ready() {
					return fmt.Errorf("route lost before STOP")
				}
				if cut != nil {
					link := steam.(simulatedSteam).link
					link.mu.Lock()
					link.dead = true
					link.mu.Unlock()
					close(cut)
					return nil
				}
				route.Clear()
			}
			if steam.Send(peer, []byte(prefix+frame), innLabChannel, true) != steamResultOK {
				return fmt.Errorf("%s Steam send failed", role)
			}
		case <-tick.C:
			steam.Pump()
			for _, msg := range steam.Receive(innLabChannel, 8) {
				if msg.Peer != peer || len(msg.Data) > 192 {
					continue
				}
				frame, ok := strings.CutPrefix(string(msg.Data), prefix)
				if !ok {
					continue
				}
				if !validate(frame, false) {
					return fmt.Errorf("bad frame at step %d", index)
				}
				if index == 4 {
					worker.Stop()
					worker = nil
				}
				if _, err := fmt.Fprintln(input, frame); err != nil {
					return err
				}
				if index == 3 {
					sock, err := net.ListenUDP("udp4", localhost(0))
					if err != nil {
						return err
					}
					port = sock.LocalAddr().(*net.UDPAddr).Port
					sock.Close()
					route = NewInnHostRoute(steam, func(id uint64) bool { return id == peer && alive() }, nil)
					route.Start()
					lease := innLease{World: identity, Slot: 1, Channel: innSceneChannel(1), BattleID: 60200, Generation: 1, SceneKind: innSceneKind, WorkerPeer: peer}
					if err := route.Assign(lease, port); err != nil {
						return err
					}
					until := time.Now().Add(6 * time.Second)
					for !route.Ready() {
						if !route.Active() || time.Now().After(until) {
							return fmt.Errorf("route handshake failed")
						}
						steam.Pump()
						time.Sleep(4 * time.Millisecond)
					}
					if _, err := fmt.Fprintln(input, "ROUTED "+identity); err != nil {
						return err
					}
				}
			}
		}
	}
}

func TestInnLab(t *testing.T) {
	role := os.Getenv("X1_INN_ROLE")
	if role == "" || os.Getenv("X1_INN_MODULE") == "" {
		t.Skip("opt-in WSE2 lab")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Second)
	defer cancel()
	if role == "local" || role == "drop" {
		var cut chan struct{}
		if role == "drop" {
			cut = make(chan struct{})
		}
		link := newSimulatedLink()
		link.rtt = 80 * time.Millisecond
		results := make(chan error, 2)
		for id, side := range []string{"host", "guest"} {
			go func() {
				err := innLabWorker(ctx, side, simulatedSteam{id: uint64(id + 1), link: link}, uint64(2-id), "X1-INN ", cut)
				if err != nil {
					cancel()
				}
				results <- err
			}()
		}
		for range 2 {
			if err := <-results; err != nil {
				t.Error(err)
			}
		}
		return
	}
	// Two separate PCs opt in by naming one another. No lobby, invitation,
	// public discovery, shared directory, arbitrary path or direct IP transport.
	peer, err := strconv.ParseUint(os.Getenv("X1_INN_PEER"), 10, 64)
	pair := os.Getenv("X1_INN_PAIR")
	root := os.Getenv("WARBAND_DIR")
	if (role != "guest" && role != "host") || err != nil || peer == 0 || !filepath.IsAbs(root) ||
		!regexp.MustCompile("^[0-9a-f]{32}$").MatchString(pair) {
		t.Fatal("invalid private lab settings")
	}
	s := newSteam().(*winSteam)
	if err := s.Init(root); err != nil {
		t.Fatal(err)
	}
	defer s.Shutdown()
	config, err := s.dll.FindProc("SteamAPI_ISteamNetworkingUtils_SetGlobalConfigValueInt32")
	if err != nil {
		t.Fatal(err)
	}
	if ok, _, _ := config.Call(s.netUtil, 104, 0); ok&255 == 0 {
		t.Fatal("cannot disable ICE")
	}
	if peer == s.SteamID() {
		t.Fatal("select the other Steam account")
	}
	s.SetHandlers(func(id uint64) {
		if id == peer {
			s.AcceptSession(id)
		}
	}, nil)
	defer s.CloseSession(peer)
	if err := innLabWorker(ctx, role, s, peer, "X1-INN "+pair+" ", nil); err != nil {
		t.Fatal(err)
	}
}

func TestInnLabFrame(t *testing.T) {
	prefix := "START " + strings.Repeat("a", 32)
	if !innFrame.MatchString(prefix + " 5 1 60200 1 103 2") {
		t.Fatal("missing tavern")
	}
	for _, bad := range []string{" 5 1 60200 2 103 2", " 5 1 60200 1 497 2", " 5 1 60200 1 103 2\nEND", " 5 1 60200 1 103 2 reward"} {
		if innFrame.MatchString(prefix + bad) {
			t.Fatal("accepted non-fixture data")
		}
	}
}
