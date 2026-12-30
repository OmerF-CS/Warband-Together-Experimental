package main

import (
	"encoding/json"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type innTestLobby struct {
	mu      sync.Mutex
	members map[uint64]map[uint64]bool
}

func newInnTestLobby(lobby uint64, peers ...uint64) *innTestLobby {
	m := map[uint64]bool{}
	for _, p := range peers {
		m[p] = true
	}
	return &innTestLobby{members: map[uint64]map[uint64]bool{lobby: m}}
}

func (l *innTestLobby) setMember(lobby, peer uint64, present bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.members[lobby] == nil {
		l.members[lobby] = map[uint64]bool{}
	}
	if present {
		l.members[lobby][peer] = true
	} else {
		delete(l.members[lobby], peer)
	}
}

func (l *innTestLobby) hasMember(lobby, peer uint64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.members[lobby][peer]
}

type innTestSteam struct {
	simulatedSteam
	lobby *innTestLobby
}

func (s innTestSteam) LobbyHasMember(lobby, user uint64) bool {
	return s.lobby != nil && s.lobby.hasMember(lobby, user)
}

func newInnSimulatedLink(peers ...uint64) *simulatedLink {
	link := newSimulatedLink()
	for _, p := range peers {
		if link.inbox[p] == nil {
			link.inbox[p] = map[int][]scheduledPacket{}
		}
	}
	return link
}

func reserveInnPorts(t *testing.T, count int) []int {
	t.Helper()
	conns := make([]*net.UDPConn, count)
	ports := make([]int, count)
	for i := range count {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			for j := 0; j < i; j++ {
				_ = conns[j].Close()
			}
			t.Fatal(err)
		}
		conns[i] = conn
		ports[i] = conn.LocalAddr().(*net.UDPAddr).Port
	}
	for _, conn := range conns {
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return ports
}

func reserveInnPort(t *testing.T) int {
	t.Helper()
	return reserveInnPorts(t, 1)[0]
}

type trackingEcho struct {
	port  int
	mu    sync.Mutex
	peers map[string]int
}

func startTrackingEcho(t *testing.T, marker byte) *trackingEcho {
	t.Helper()
	conn := localSocket(t)
	te := &trackingEcho{port: localPort(conn), peers: map[string]int{}}
	go func() {
		buf := make([]byte, 2048)
		for {
			n, addr, err := conn.ReadFromUDP(buf[1:])
			if err != nil {
				return
			}
			te.mu.Lock()
			te.peers[addr.String()]++
			te.mu.Unlock()
			buf[0] = marker
			_, _ = conn.WriteToUDP(buf[:n+1], addr)
		}
	}()
	return te
}

func (te *trackingEcho) distinctPeers() int {
	te.mu.Lock()
	defer te.mu.Unlock()
	return len(te.peers)
}

func makeInnDataFrame(lease innLease, srcPort uint16, payload []byte) []byte {
	frame := make([]byte, innDataHeader+len(payload))
	writeInnDataHeader(frame, lease, innWorldTag(lease.World, lease.SceneKind), srcPort)
	copy(frame[innDataHeader:], payload)
	return frame
}

func TestInnRouteEndToEndCrossDeliveryWithRealTunnels(t *testing.T) {
	const (
		hostPeer   uint64 = 1
		workerPeer uint64 = 2
		guestPeer  uint64 = 3
		lobbyID    uint64 = 555
		worldID           = "world-x1-0"
		innSlot           = 1
	)
	link := newInnSimulatedLink(hostPeer, workerPeer, guestPeer)
	lobby := newInnTestLobby(lobbyID, hostPeer, workerPeer, guestPeer)
	hostSteam := innTestSteam{simulatedSteam: simulatedSteam{id: hostPeer, link: link}, lobby: lobby}
	workerSteam := innTestSteam{simulatedSteam: simulatedSteam{id: workerPeer, link: link}, lobby: lobby}
	guestSteam := innTestSteam{simulatedSteam: simulatedSteam{id: guestPeer, link: link}, lobby: lobby}

	// Campaign and slot 0 scene stay on the campaign host; inn (slot 1) runs on workerPeer (peer 2).
	hostCampaignPort := echoBackend(t, 0xC1)
	hostBattle0Port := echoBackend(t, 0xB0)
	workerInnServer := startTrackingEcho(t, 0xAA)
	ports := reserveInnPorts(t, 7)
	hostInnProxyPort := ports[0]
	p2CampaignPort, p2Battle0Port, p2InnPort := ports[1], ports[2], ports[3]
	p3CampaignPort, p3Battle0Port, p3InnPort := ports[4], ports[5], ports[6]

	quiet := func(string) {}
	hostTun := NewHostTunnel(hostSteam, hostCampaignPort, "pw", []int{hostBattle0Port, hostInnProxyPort}, quiet)
	hostTun.member = func(peer uint64) bool { return hostSteam.LobbyHasMember(lobbyID, peer) }
	hostTun.Start()
	t.Cleanup(hostTun.Stop)

	client2 := NewClientTunnel(workerSteam, hostPeer, p2CampaignPort, "pw", []int{p2Battle0Port, p2InnPort}, quiet)
	if code, err := client2.ConnectAndStart(2 * time.Second); err != nil {
		t.Fatalf("worker client connect: %s %v", code, err)
	}
	t.Cleanup(client2.Stop)

	client3 := NewClientTunnel(guestSteam, hostPeer, p3CampaignPort, "pw", []int{p3Battle0Port, p3InnPort}, quiet)
	if code, err := client3.ConnectAndStart(2 * time.Second); err != nil {
		t.Fatalf("guest client connect: %s %v", code, err)
	}
	t.Cleanup(client3.Stop)

	innHost := NewInnHostRoute(hostSteam, innMemberChecker(hostTun, hostSteam, lobbyID), quiet)
	innHost.Start()
	t.Cleanup(innHost.Stop)

	lease := innLease{
		World:      worldID,
		Slot:       innSlot,
		Channel:    innSceneChannel(innSlot),
		BattleID:   401,
		Generation: 1,
		SceneKind:  innSceneKind,
		WorkerPeer: workerPeer,
	}
	if err := innHost.Assign(lease, hostInnProxyPort); err != nil {
		t.Fatalf("Assign failed: %v", err)
	}
	if innHost.Ready() {
		t.Fatal("host inn route must not be ready before worker READY")
	}

	// Before READY, packets sent to the inn proxy must be rejected and never answered.
	if pre := sampleUDP(t, hostInnProxyPort, 5, 0xAA, 200*time.Millisecond); pre.Received != 0 {
		t.Fatalf("traffic forwarded before READY: %+v", pre)
	}
	if innHost.stats.rejectedNotReady.Load() == 0 {
		t.Fatal("expected rejectedNotReady count before READY")
	}

	var workerHostUp atomic.Bool
	workerHostUp.Store(true)
	workerAllowHost := func() bool { return workerHostUp.Load() && workerSteam.LobbyHasMember(lobbyID, hostPeer) }
	innWorker, err := NewInnWorkerRoute(workerSteam, hostPeer, worldID, innSlot, workerInnServer.port, workerAllowHost, quiet)
	if err != nil {
		t.Fatal(err)
	}
	innWorker.Start()
	t.Cleanup(innWorker.Stop)

	waitFor(t, "inn route ready", 2*time.Second, func() bool { return innHost.Ready() && innWorker.Ready() })

	// 1. Campaign stays on the campaign host for host, worker guest, and third-party guest.
	for name, port := range map[string]int{
		"host-campaign":   hostCampaignPort,
		"worker-campaign": p2CampaignPort,
		"guest-campaign":  p3CampaignPort,
	} {
		if stats := sampleUDP(t, port, 15, 0xC1, 2*time.Second); stats.Received != stats.Sent {
			t.Fatalf("%s failed: %+v", name, stats)
		}
	}

	// 2. Other scene slots (slot 0) stay on the campaign host.
	for name, port := range map[string]int{
		"host-battle0":   hostBattle0Port,
		"worker-battle0": p2Battle0Port,
		"guest-battle0":  p3Battle0Port,
	} {
		if stats := sampleUDP(t, port, 15, 0xB0, 2*time.Second); stats.Received != stats.Sent {
			t.Fatalf("%s failed: %+v", name, stats)
		}
	}

	// 3. Inn runs on workerPeer (peer 2) with full cross-delivery via Steam.Send/Receive:
	//    host client, third-party guest (peer 3), and worker's own game client (peer 2).
	for name, port := range map[string]int{
		"host-to-remote-inn":   hostInnProxyPort,
		"guest3-to-remote-inn": p3InnPort,
		"worker-to-remote-inn": p2InnPort,
	} {
		if stats := sampleUDP(t, port, 20, 0xAA, 2*time.Second); stats.Received != stats.Sent {
			t.Fatalf("%s failed: %+v", name, stats)
		}
	}

	if got := workerInnServer.distinctPeers(); got < 3 {
		t.Fatalf("remote inn saw %d distinct client endpoints, want at least 3", got)
	}
	if innHost.stats.forwardedUp.Load() < 60 || innHost.stats.forwardedDown.Load() < 60 {
		t.Fatalf("unexpected host forward counts: up=%d down=%d", innHost.stats.forwardedUp.Load(), innHost.stats.forwardedDown.Load())
	}
	if innWorker.stats.forwardedUp.Load() < 60 || innWorker.stats.forwardedDown.Load() < 60 {
		t.Fatalf("unexpected worker forward counts: up=%d down=%d", innWorker.stats.forwardedUp.Load(), innWorker.stats.forwardedDown.Load())
	}
}

func TestInnRouteRejectsBeforeReadyAndInvalidAssignments(t *testing.T) {
	const (
		hostPeer   uint64 = 1
		workerPeer uint64 = 2
		otherPeer  uint64 = 3
		lobbyID    uint64 = 700
	)
	link := newInnSimulatedLink(hostPeer, workerPeer, otherPeer)
	lobby := newInnTestLobby(lobbyID, hostPeer, workerPeer) // otherPeer is NOT a lobby member
	hostSteam := innTestSteam{simulatedSteam: simulatedSteam{id: hostPeer, link: link}, lobby: lobby}

	hostTun := NewHostTunnel(hostSteam, echoBackend(t, 0xC1), "pw", nil, func(string) {})
	hostTun.mu.Lock()
	hostTun.authorized[workerPeer] = true
	hostTun.known[workerPeer] = 42
	hostTun.mu.Unlock()

	// Fail-closed when allow callback is nil or Steam/lobby context is missing.
	nilAllow := NewInnHostRoute(hostSteam, nil, nil)
	if err := nilAllow.Assign(innLease{World: "w", Slot: 1, Channel: 3, BattleID: 1, Generation: 1, SceneKind: innSceneKind, WorkerPeer: workerPeer}, reserveInnPort(t)); err == nil {
		t.Fatal("accepted assignment with nil allow checker")
	}
	if innMemberChecker(hostTun, nil, lobbyID)(workerPeer) || innMemberChecker(hostTun, hostSteam, 0)(workerPeer) {
		t.Fatal("innMemberChecker must fail closed without Steam handle or lobby ID")
	}

	innHost := NewInnHostRoute(hostSteam, innMemberChecker(hostTun, hostSteam, lobbyID), nil)
	proxyPort := reserveInnPort(t)

	// Invalid leases: non-inn kind, campaign channel, control channel, mismatched channel, bad slot, unauthenticated peer.
	badLeases := []innLease{
		{World: "w", Slot: 1, Channel: 3, BattleID: 1, Generation: 1, SceneKind: "battle", WorkerPeer: workerPeer},
		{World: "w", Slot: 1, Channel: 3, BattleID: 1, Generation: 1, SceneKind: "", WorkerPeer: workerPeer},
		{World: "w", Slot: -1, Channel: chData, BattleID: 1, Generation: 1, SceneKind: innSceneKind, WorkerPeer: workerPeer},
		{World: "w", Slot: 0, Channel: chData, BattleID: 1, Generation: 1, SceneKind: innSceneKind, WorkerPeer: workerPeer},
		{World: "w", Slot: 0, Channel: chCtrl, BattleID: 1, Generation: 1, SceneKind: innSceneKind, WorkerPeer: workerPeer},
		{World: "w", Slot: 1, Channel: 2, BattleID: 1, Generation: 1, SceneKind: innSceneKind, WorkerPeer: workerPeer},
		{World: "w", Slot: battleSlots, Channel: 2 + battleSlots, BattleID: 1, Generation: 1, SceneKind: innSceneKind, WorkerPeer: workerPeer},
		{World: "", Slot: 1, Channel: 3, BattleID: 1, Generation: 1, SceneKind: innSceneKind, WorkerPeer: workerPeer},
		{World: "w", Slot: 1, Channel: 3, BattleID: 0, Generation: 1, SceneKind: innSceneKind, WorkerPeer: workerPeer},
		{World: "w", Slot: 1, Channel: 3, BattleID: 1, Generation: 0, SceneKind: innSceneKind, WorkerPeer: workerPeer},
		{World: "w", Slot: 1, Channel: 3, BattleID: 1, Generation: 1, SceneKind: innSceneKind, WorkerPeer: otherPeer},
	}
	for i, bad := range badLeases {
		if err := innHost.Assign(bad, proxyPort); err == nil {
			t.Fatalf("case %d: accepted invalid lease %+v", i, bad)
		}
	}

	// Valid pending assignment on slot 1.
	valid := innLease{World: "w", Slot: 1, Channel: 3, BattleID: 10, Generation: 5, SceneKind: innSceneKind, WorkerPeer: workerPeer}
	if err := innHost.Assign(valid, proxyPort); err != nil {
		t.Fatalf("valid Assign failed: %v", err)
	}
	t.Cleanup(innHost.Clear)

	// Single-session rule: second concurrent Assign is rejected.
	if err := innHost.Assign(innLease{World: "w", Slot: 2, Channel: 4, BattleID: 11, Generation: 6, SceneKind: innSceneKind, WorkerPeer: workerPeer}, reserveInnPort(t)); err == nil {
		t.Fatal("accepted second concurrent remote inn session")
	}

	// Spoofed READY messages (wrong peer, wrong generation, wrong channel, wrong scene kind, wrong world/battle) must not authorize the route.
	innHost.handleCtrl(otherPeer, encodeInnCtrl("READY", valid))
	if innHost.Ready() || innHost.stats.rejectedPeer.Load() != 1 {
		t.Fatal("READY from wrong peer was not rejected")
	}
	wrongGen := valid
	wrongGen.Generation = 4
	innHost.handleCtrl(workerPeer, encodeInnCtrl("READY", wrongGen))
	if innHost.Ready() || innHost.stats.rejectedStaleGen.Load() != 1 {
		t.Fatal("READY with stale generation was not rejected")
	}
	wrongCh := valid
	wrongCh.Channel = 2
	innHost.handleCtrl(workerPeer, encodeInnCtrl("READY", wrongCh))
	if innHost.Ready() || innHost.stats.rejectedChannel.Load() != 1 {
		t.Fatal("READY with wrong channel was not rejected")
	}
	beforeLease := innHost.stats.rejectedLease.Load()
	wrongKind := valid
	wrongKind.SceneKind = "battle"
	innHost.handleCtrl(workerPeer, encodeInnCtrl("READY", wrongKind))
	wrongWorld := valid
	wrongWorld.World = "other-world"
	innHost.handleCtrl(workerPeer, encodeInnCtrl("READY", wrongWorld))
	wrongBattle := valid
	wrongBattle.BattleID = 99
	innHost.handleCtrl(workerPeer, encodeInnCtrl("READY", wrongBattle))
	if innHost.Ready() || innHost.stats.rejectedLease.Load() != beforeLease+3 {
		t.Fatal("READY with wrong kind/world/battle was not rejected")
	}

	// Data sent by worker before READY must be rejected.
	innHost.handleData(workerPeer, makeInnDataFrame(valid, 12345, []byte("early")))
	if innHost.stats.rejectedNotReady.Load() == 0 || innHost.stats.forwardedDown.Load() != 0 {
		t.Fatal("data from worker accepted before READY")
	}

	// Valid READY transitions route to authorized.
	innHost.handleCtrl(workerPeer, encodeInnCtrl("READY", valid))
	if !innHost.Ready() {
		t.Fatal("valid READY did not authorize host route")
	}

	// Worker constructor rejects invalid slot (campaign / out of range), and nil allowHost fails closed.
	if _, err := NewInnWorkerRoute(hostSteam, hostPeer, "w", -1, 12345, func() bool { return true }, nil); err == nil {
		t.Fatal("worker accepted negative slot")
	}
	if _, err := NewInnWorkerRoute(hostSteam, hostPeer, "w", battleSlots, 12345, func() bool { return true }, nil); err == nil {
		t.Fatal("worker accepted out-of-range slot")
	}
	nilHostWorker, err := NewInnWorkerRoute(hostSteam, hostPeer, "w", 1, 12345, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	nilHostWorker.handleCtrl(hostPeer, encodeInnCtrl("ASSIGN", valid))
	if nilHostWorker.Ready() || nilHostWorker.stats.rejectedInactive.Load() != 1 {
		t.Fatal("worker with nil allowHost did not fail closed")
	}
}

func TestInnRouteRejectsStaleGenerationWrongPeerAndWrongChannel(t *testing.T) {
	const (
		hostPeer   uint64 = 1
		workerPeer uint64 = 2
		otherPeer  uint64 = 3
	)
	link := newInnSimulatedLink(hostPeer, workerPeer, otherPeer)
	hostSteam := simulatedSteam{id: hostPeer, link: link}
	workerSteam := simulatedSteam{id: workerPeer, link: link}

	innServer := startTrackingEcho(t, 0xEE)
	proxyPort := reserveInnPort(t)
	lease := innLease{World: "w-x1", Slot: 2, Channel: 4, BattleID: 77, Generation: 2, SceneKind: innSceneKind, WorkerPeer: workerPeer}

	innHost := NewInnHostRoute(hostSteam, func(peer uint64) bool { return peer == workerPeer }, nil)
	if err := innHost.Assign(lease, proxyPort); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(innHost.Clear)
	innHost.handleCtrl(workerPeer, encodeInnCtrl("READY", lease))
	if !innHost.Ready() {
		t.Fatal("host not ready")
	}

	// Register a real local receiver on host proxy to ensure rejected frames are never delivered.
	recvSock := localSocket(t)
	recvPort := uint16(localPort(recvSock))
	innHost.mu.Lock()
	innHost.clients[recvPort] = &innClientAddr{addr: recvSock.LocalAddr().(*net.UDPAddr), last: time.Now()}
	innHost.mu.Unlock()

	// Host-side data rejections: wrong peer, stale generation, wrong channel/slot, wrong world/battle.
	innHost.handleData(otherPeer, makeInnDataFrame(lease, recvPort, []byte("from-stranger")))
	staleLease := lease
	staleLease.Generation = 1
	innHost.handleData(workerPeer, makeInnDataFrame(staleLease, recvPort, []byte("stale-gen")))
	wrongChLease := lease
	wrongChLease.Channel = chData
	innHost.handleData(workerPeer, makeInnDataFrame(wrongChLease, recvPort, []byte("campaign-ch")))
	wrongSlotLease := lease
	wrongSlotLease.Slot = 0
	wrongSlotLease.Channel = 2
	innHost.handleData(workerPeer, makeInnDataFrame(wrongSlotLease, recvPort, []byte("other-slot")))
	wrongWorldLease := lease
	wrongWorldLease.World = "other-world"
	innHost.handleData(workerPeer, makeInnDataFrame(wrongWorldLease, recvPort, []byte("other-world")))
	wrongKindFrame := make([]byte, innDataHeader+4)
	writeInnDataHeader(wrongKindFrame, lease, innWorldTag(lease.World, "battle"), recvPort)
	copy(wrongKindFrame[innDataHeader:], []byte("kind"))
	innHost.handleData(workerPeer, wrongKindFrame)

	// Stale STOP must not tear down generation 2.
	innHost.handleCtrl(workerPeer, encodeInnCtrl("STOP", staleLease))
	if !innHost.Ready() {
		t.Fatal("stale STOP tore down active generation")
	}
	if innHost.stats.rejectedPeer.Load() != 1 || innHost.stats.rejectedStaleGen.Load() != 2 || innHost.stats.rejectedChannel.Load() != 2 || innHost.stats.rejectedLease.Load() != 2 {
		t.Fatalf("unexpected host rejection stats: peer=%d stale=%d ch=%d lease=%d",
			innHost.stats.rejectedPeer.Load(), innHost.stats.rejectedStaleGen.Load(), innHost.stats.rejectedChannel.Load(), innHost.stats.rejectedLease.Load())
	}
	if innHost.stats.forwardedDown.Load() != 0 {
		t.Fatalf("rejected data frames were forwarded: %d", innHost.stats.forwardedDown.Load())
	}

	// Worker-side rejections: wrong host peer, non-inn kind, wrong slot/channel, stale ASSIGN/STOP/data.
	worker, err := NewInnWorkerRoute(workerSteam, hostPeer, lease.World, lease.Slot, innServer.port, func() bool { return true }, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(worker.Stop)

	worker.handleCtrl(otherPeer, encodeInnCtrl("ASSIGN", lease))
	if worker.Ready() || worker.stats.rejectedPeer.Load() != 1 {
		t.Fatal("worker accepted ASSIGN from non-host peer")
	}
	badKindMsg, _ := json.Marshal(innCtrlMsg{Type: "ASSIGN", World: lease.World, Slot: lease.Slot, Channel: lease.Channel, BattleID: lease.BattleID, Generation: 2, SceneKind: "battle"})
	worker.handleCtrl(hostPeer, badKindMsg)
	badChMsg, _ := json.Marshal(innCtrlMsg{Type: "ASSIGN", World: lease.World, Slot: 0, Channel: 2, BattleID: lease.BattleID, Generation: 2, SceneKind: innSceneKind})
	worker.handleCtrl(hostPeer, badChMsg)
	if worker.Ready() || worker.stats.rejectedLease.Load() != 1 || worker.stats.rejectedChannel.Load() != 1 {
		t.Fatal("worker accepted non-inn or wrong-channel ASSIGN")
	}

	// Activate generation 2 on worker.
	worker.handleCtrl(hostPeer, encodeInnCtrl("ASSIGN", lease))
	if !worker.Ready() {
		t.Fatal("worker did not activate valid generation 2")
	}
	// Stale generation 1 ASSIGN, STOP, and data must be rejected; wrong peer and wrong channel data rejected.
	worker.handleCtrl(hostPeer, encodeInnCtrl("ASSIGN", staleLease))
	worker.handleCtrl(hostPeer, encodeInnCtrl("STOP", staleLease))
	worker.handleData(otherPeer, makeInnDataFrame(lease, 5000, []byte("stranger")))
	worker.handleData(hostPeer, makeInnDataFrame(staleLease, 5000, []byte("stale")))
	worker.handleData(hostPeer, makeInnDataFrame(wrongChLease, 5000, []byte("bad-ch")))
	if !worker.Ready() || worker.stats.forwardedUp.Load() != 0 {
		t.Fatalf("worker accepted invalid traffic or dropped gen 2: ready=%v up=%d", worker.Ready(), worker.stats.forwardedUp.Load())
	}
	if worker.stats.rejectedStaleGen.Load() != 3 || worker.stats.rejectedPeer.Load() != 2 || worker.stats.rejectedChannel.Load() != 2 {
		t.Fatalf("unexpected worker rejection stats: peer=%d stale=%d ch=%d",
			worker.stats.rejectedPeer.Load(), worker.stats.rejectedStaleGen.Load(), worker.stats.rejectedChannel.Load())
	}
}

func TestInnRouteCleanupOnStopLobbyLeaveAndDisconnectRestart(t *testing.T) {
	const (
		hostPeer   uint64 = 1
		workerPeer uint64 = 2
		guestPeer  uint64 = 3
		lobbyID    uint64 = 888
		worldID           = "world-restart"
		innSlot           = 1
	)
	link := newInnSimulatedLink(hostPeer, workerPeer, guestPeer)
	lobby := newInnTestLobby(lobbyID, hostPeer, workerPeer, guestPeer)
	hostSteam := innTestSteam{simulatedSteam: simulatedSteam{id: hostPeer, link: link}, lobby: lobby}
	workerSteam := innTestSteam{simulatedSteam: simulatedSteam{id: workerPeer, link: link}, lobby: lobby}
	guestSteam := innTestSteam{simulatedSteam: simulatedSteam{id: guestPeer, link: link}, lobby: lobby}

	hostCampaignPort := echoBackend(t, 0xC1)
	hostBattle0Port := echoBackend(t, 0xB0)
	ports := reserveInnPorts(t, 7)
	hostInnProxyPort := ports[0]
	p2CampaignPort, p2Battle0Port, p2InnPort := ports[1], ports[2], ports[3]
	p3CampaignPort, p3Battle0Port, p3InnPort := ports[4], ports[5], ports[6]

	quiet := func(string) {}
	hostTun := NewHostTunnel(hostSteam, hostCampaignPort, "pw", []int{hostBattle0Port, hostInnProxyPort}, quiet)
	hostTun.member = func(peer uint64) bool { return hostSteam.LobbyHasMember(lobbyID, peer) }
	hostTun.Start()
	t.Cleanup(hostTun.Stop)

	client2 := NewClientTunnel(workerSteam, hostPeer, p2CampaignPort, "pw", []int{p2Battle0Port, p2InnPort}, quiet)
	if code, err := client2.ConnectAndStart(2 * time.Second); err != nil {
		t.Fatalf("client2 connect: %s %v", code, err)
	}

	client3 := NewClientTunnel(guestSteam, hostPeer, p3CampaignPort, "pw", []int{p3Battle0Port, p3InnPort}, quiet)
	if code, err := client3.ConnectAndStart(2 * time.Second); err != nil {
		t.Fatalf("client3 connect: %s %v", code, err)
	}
	t.Cleanup(client3.Stop)

	innHost := NewInnHostRoute(hostSteam, innMemberChecker(hostTun, hostSteam, lobbyID), quiet)
	innHost.Start()
	t.Cleanup(innHost.Stop)

	assertProxyPortFree := func(label string) {
		t.Helper()
		probe, err := listenLocal(hostInnProxyPort)
		if err != nil {
			t.Fatalf("%s: proxy port %d still held: %v", label, hostInnProxyPort, err)
		}
		_ = probe.Close()
	}

	// Phase A: Active gen 1 -> worker Stop() cleans up host and releases proxy port.
	innServer1 := startTrackingEcho(t, 0xA1)
	var hostUp1 atomic.Bool
	hostUp1.Store(true)
	worker1, err := NewInnWorkerRoute(workerSteam, hostPeer, worldID, innSlot, innServer1.port, hostUp1.Load, quiet)
	if err != nil {
		t.Fatal(err)
	}
	worker1.Start()

	lease1 := innLease{World: worldID, Slot: innSlot, Channel: innSceneChannel(innSlot), BattleID: 201, Generation: 1, SceneKind: innSceneKind, WorkerPeer: workerPeer}
	if err := innHost.Assign(lease1, hostInnProxyPort); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "gen 1 ready", 2*time.Second, func() bool { return innHost.Ready() && worker1.Ready() })
	if stats := sampleUDP(t, p3InnPort, 10, 0xA1, 2*time.Second); stats.Received != stats.Sent {
		t.Fatalf("gen 1 guest3 inn failed: %+v", stats)
	}

	worker1.Stop()
	waitFor(t, "host cleaned after worker stop", 2*time.Second, func() bool { return !innHost.Active() && !innHost.Ready() })
	assertProxyPortFree("after worker stop")
	if stats := sampleUDP(t, p3CampaignPort, 10, 0xC1, 2*time.Second); stats.Received != stats.Sent {
		t.Fatalf("campaign disrupted after worker stop: %+v", stats)
	}

	// Phase B: Stale gen 1 assignment rejected; gen 2 restarts cleanly, then lobby leave revokes it.
	if err := innHost.Assign(lease1, hostInnProxyPort); err == nil {
		t.Fatal("host accepted stale generation 1 after stop")
	}
	innServer2 := startTrackingEcho(t, 0xA2)
	var hostUp2 atomic.Bool
	hostUp2.Store(true)
	worker2, err := NewInnWorkerRoute(workerSteam, hostPeer, worldID, innSlot, innServer2.port, hostUp2.Load, quiet)
	if err != nil {
		t.Fatal(err)
	}
	worker2.Start()
	t.Cleanup(worker2.Stop)

	lease2 := innLease{World: worldID, Slot: innSlot, Channel: innSceneChannel(innSlot), BattleID: 202, Generation: 2, SceneKind: innSceneKind, WorkerPeer: workerPeer}
	if err := innHost.Assign(lease2, hostInnProxyPort); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "gen 2 ready", 2*time.Second, func() bool { return innHost.Ready() && worker2.Ready() })
	if stats := sampleUDP(t, hostInnProxyPort, 10, 0xA2, 2*time.Second); stats.Received != stats.Sent {
		t.Fatalf("gen 2 host inn failed: %+v", stats)
	}
	if stats := sampleUDP(t, p3InnPort, 10, 0xA2, 2*time.Second); stats.Received != stats.Sent {
		t.Fatalf("gen 2 guest3 inn failed: %+v", stats)
	}

	// Removing worker from Steam lobby revokes the host route and stops the worker.
	lobby.setMember(lobbyID, workerPeer, false)
	waitFor(t, "host revoked on lobby leave", 2*time.Second, func() bool { return !innHost.Active() })
	waitFor(t, "worker cleared on lobby leave STOP", 2*time.Second, func() bool { return !worker2.Active() })
	assertProxyPortFree("after lobby leave")
	if stats := sampleUDP(t, p3CampaignPort, 10, 0xC1, 2*time.Second); stats.Received != stats.Sent {
		t.Fatalf("campaign disrupted after lobby leave: %+v", stats)
	}

	// Phase C: Worker rejoins lobby -> gen 3 active -> worker tunnel disconnects (BYE) ->
	// both sides clean up -> worker reconnects -> gen 4 restarts and resumes cross-delivery.
	lobby.setMember(lobbyID, workerPeer, true)
	lease3 := innLease{World: worldID, Slot: innSlot, Channel: innSceneChannel(innSlot), BattleID: 203, Generation: 3, SceneKind: innSceneKind, WorkerPeer: workerPeer}
	if err := innHost.Assign(lease3, hostInnProxyPort); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "gen 3 ready", 2*time.Second, func() bool { return innHost.Ready() && worker2.Ready() })
	if stats := sampleUDP(t, p3InnPort, 10, 0xA2, 2*time.Second); stats.Received != stats.Sent {
		t.Fatalf("gen 3 guest3 inn failed: %+v", stats)
	}

	// Simulate worker disconnect from tunnel.
	hostUp2.Store(false)
	client2.Stop()
	waitFor(t, "host revoked on tunnel disconnect", 2*time.Second, func() bool { return !innHost.Active() })
	waitFor(t, "worker cleared on tunnel disconnect", 2*time.Second, func() bool { return !worker2.Active() })
	assertProxyPortFree("after tunnel disconnect")

	// Campaign and battle 0 remain uninterrupted on host for peer 3 during worker outage.
	if stats := sampleUDP(t, p3CampaignPort, 10, 0xC1, 2*time.Second); stats.Received != stats.Sent {
		t.Fatalf("campaign disrupted during worker outage: %+v", stats)
	}
	if stats := sampleUDP(t, p3Battle0Port, 10, 0xB0, 2*time.Second); stats.Received != stats.Sent {
		t.Fatalf("battle0 disrupted during worker outage: %+v", stats)
	}

	// Worker reconnects its tunnel and restarts inn on generation 4.
	client2Re := NewClientTunnel(workerSteam, hostPeer, p2CampaignPort, "pw", []int{p2Battle0Port, p2InnPort}, quiet)
	if code, err := client2Re.ConnectAndStart(2 * time.Second); err != nil {
		t.Fatalf("client2 reconnect: %s %v", code, err)
	}
	t.Cleanup(client2Re.Stop)
	hostUp2.Store(true)

	if err := innHost.Assign(lease3, hostInnProxyPort); err == nil {
		t.Fatal("host accepted stale generation 3 after reconnect")
	}
	lease4 := innLease{World: worldID, Slot: innSlot, Channel: innSceneChannel(innSlot), BattleID: 204, Generation: 4, SceneKind: innSceneKind, WorkerPeer: workerPeer}
	if err := innHost.Assign(lease4, hostInnProxyPort); err != nil {
		t.Fatalf("gen 4 assign failed: %v", err)
	}
	waitFor(t, "gen 4 ready", 2*time.Second, func() bool { return innHost.Ready() && worker2.Ready() })

	// Late packet carrying old generation 3 over Steam is still rejected.
	beforeStale := innHost.stats.rejectedStaleGen.Load()
	workerSteam.Send(hostPeer, makeInnDataFrame(lease3, 5555, []byte("late-gen3")), chInnData, false)
	waitFor(t, "late gen 3 rejected", 2*time.Second, func() bool {
		return innHost.stats.rejectedStaleGen.Load() >= beforeStale+1
	})

	// Cross-delivery resumes cleanly for host, worker, and guest 3.
	for name, port := range map[string]int{
		"gen4-host":   hostInnProxyPort,
		"gen4-worker": p2InnPort,
		"gen4-guest3": p3InnPort,
	} {
		if stats := sampleUDP(t, port, 15, 0xA2, 2*time.Second); stats.Received != stats.Sent {
			t.Fatalf("%s failed after restart: %+v", name, stats)
		}
	}
}

func TestInnRoutePinsNativeSessionAndBoundsConnections(t *testing.T) {
	link := newSimulatedLink()
	worker, err := NewInnWorkerRoute(simulatedSteam{id: 2, link: link}, 1, "fixture", 1, echoBackend(t, 0xaa), func() bool { return true }, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(worker.Stop)
	worker.expectedBattle, worker.expectedGeneration = 60200, 1
	lease := innLease{World: "fixture", SceneKind: innSceneKind, Slot: 1, Channel: 3, BattleID: 60200, Generation: 1, WorkerPeer: 2}
	for range 2 {
		bad := lease
		bad.Generation++
		worker.handleCtrl(1, encodeInnCtrl("ASSIGN", bad))
		bad.Generation--
		bad.BattleID++
		worker.handleCtrl(1, encodeInnCtrl("ASSIGN", bad))
	}
	if worker.Ready() {
		t.Fatal("assignment overrode native session")
	}
	worker.handleCtrl(1, encodeInnCtrl("ASSIGN", lease))
	for port := 1; port <= innMaxClients; port++ {
		if worker.connFor(uint16(port), lease) == nil {
			t.Fatal("connection rejected before limit")
		}
	}
	if worker.connFor(1000, lease) != nil || worker.connFor(1, lease) == nil {
		t.Fatal("connection quota broken")
	}
	worker.Stop()
	if worker.Active() {
		t.Fatal("worker active after shutdown")
	}
	worker.Start()
	worker.Stop()
	if worker.Active() {
		t.Fatal("lease resurrected after restart")
	}
}
