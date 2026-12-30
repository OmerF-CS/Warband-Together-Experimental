package main

import (
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// Use the real tunnel and UDP sockets, replacing Steam's transport only.
// This measures the local forwarding path, not Warband clients or SDR.
func TestX1VirtualPeers(t *testing.T) {
	if os.Getenv("X1_LOAD") != "1" {
		t.Skip("set X1_LOAD=1 to exercise local sockets")
	}
	for _, count := range []int{16, 32, 48, 64} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			link := newSimulatedLink()
			link.rtt = 30 * time.Millisecond
			for i := 0; i < count; i++ {
				link.inbox[uint64(i+2)] = map[int][]scheduledPacket{}
			}
			discard := func(string) {}
			host := NewHostTunnel(simulatedSteam{id: 1, link: link}, echoBackend(t, 7), "x1", nil, discard)
			host.Start()
			t.Cleanup(host.Stop)
			type endpoint struct {
				conn *net.UDPConn
				addr *net.UDPAddr
			}
			var peers []endpoint
			for i := 0; i < count; i++ {
				r := localSocket(t)
				port := localPort(r)
				r.Close()
				c := NewClientTunnel(simulatedSteam{id: uint64(i + 2), link: link}, 1, port, "x1", nil, discard)
				if code, err := c.ConnectAndStart(3 * time.Second); err != nil {
					t.Fatalf("peer %d: %s %v", i, code, err)
				}
				t.Cleanup(c.Stop)
				peers = append(peers, endpoint{localSocket(t), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}})
			}
			const packets = 100
			start := time.Now()
			results := make(chan []float64, count)
			for i, p := range peers {
				go func() {
					var times []float64
					defer func() { results <- times }()
					for seq := 0; seq < packets; seq++ {
						time.Sleep(time.Until(start.Add(time.Duration(seq) * 100 * time.Millisecond)))
						var payload [24]byte
						binary.BigEndian.PutUint32(payload[:], uint32(i))
						binary.BigEndian.PutUint32(payload[4:], uint32(seq))
						sent := time.Now()
						if _, err := p.conn.WriteToUDP(payload[:], p.addr); err != nil {
							t.Error(err)
							return
						}
						if err := p.conn.SetReadDeadline(sent.Add(time.Second)); err != nil {
							t.Error(err)
							return
						}
						var data [64]byte
						n, from, err := p.conn.ReadFromUDP(data[:])
						if err != nil || n != len(payload)+1 || from.Port != p.addr.Port || data[0] != 7 || string(data[1:n]) != string(payload[:]) {
							t.Errorf("wrong/missing echo for peer %d sequence %d: %v", i, seq, err)
							return
						}
						times = append(times, float64(time.Since(sent))/float64(time.Millisecond))
					}
				}()
			}
			var all []float64
			for range peers {
				all = append(all, (<-results)...)
			}
			if len(all) != count*packets {
				t.Fatalf("received %d of %d", len(all), count*packets)
			}
			sort.Float64s(all)
			t.Logf("X1 peers=%d echoed=%d seconds=%.3f p50_ms=%.3f p95_ms=%.3f p99_ms=%.3f max_ms=%.3f", count, len(all), time.Since(start).Seconds(), all[len(all)/2-1], all[len(all)*95/100-1], all[len(all)*99/100-1], all[len(all)-1])
		})
	}
}

// Exercise the actual staged files without starting the UI or touching any installed module.
func TestX1StagedInstallation(t *testing.T) {
	src := os.Getenv("X1_STAGED_MODULE")
	if src == "" {
		t.Skip("set X1_STAGED_MODULE to a local X1 build")
	}
	root := t.TempDir()
	t.Setenv("APPDATA", filepath.Join(root, "appdata"))
	stable := filepath.Join(root, "Modules", "CoopCampaign")
	dst := filepath.Join(root, "Modules", modName)
	if modName != "CoopCampaignX" || settingsDir() != filepath.Join(root, "appdata", "WarbandCoopCampaignX") {
		t.Fatal("X1 paths not isolated")
	}
	if err := os.MkdirAll(stable, 0700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(stable, "module.ini")
	if err := os.WriteFile(sentinel, []byte("v66"), 0600); err != nil {
		t.Fatal(err)
	}
	native := filepath.Join(root, "Modules", "Native")
	if err := os.MkdirAll(native, 0700); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(filepath.Join(src, "map.txt"), filepath.Join(native, "map.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := syncWorkshopModule(src, dst, func(line string) { t.Log(line) }); err != nil {
		t.Fatal(err)
	}
	if err := prepareLocalNativeMap(root); err != nil {
		t.Fatal(err)
	}
	if !verifyCampaignModule(dst) {
		t.Fatal("X1 manifest not accepted after staging")
	}
	for slot := 0; slot < battleSlots; slot++ {
		ensureBattleFiles(root, slot, func(line string) { t.Log(line) })
		for _, file := range []struct{ name, need string }{
			{fmt.Sprintf("battle_%d.txt", slot), fmt.Sprintf("set_server_name CoopBattleX%d", slot)},
			{fmt.Sprintf("battle_config_%d.ini", slot), fmt.Sprintf("sLogPath=Logs/coopx_battle_%d.log", slot)},
		} {
			data, err := os.ReadFile(filepath.Join(dst, "server", file.name))
			if err != nil || !strings.Contains(string(data), file.need) {
				t.Fatalf("wrong X1 template %s: %v", file.name, err)
			}
		}
	}
	if b, err := os.ReadFile(sentinel); err != nil || string(b) != "v66" {
		t.Fatal("stable installation changed")
	}
	if err := os.WriteFile(filepath.Join(root, "legacy.sav"), saveHeader("WRDR", 1174, 1601), 0600); err != nil {
		t.Fatal(err)
	}
	if campaignStartError([]string{filepath.Join(root, "legacy.sav")}, false) != "err_save_incompatible" {
		t.Fatal("v66 save accepted")
	}
}
