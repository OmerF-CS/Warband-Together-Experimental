package main

// Experimental single-session remote inn router.
//
// Keeps the normal campaign and scene tunnel flow unchanged: when the campaign host
// explicitly delegates one scene slot of fixed kind "inn" to an active, authenticated
// lobby member, InnHostRoute binds that slot's local loopback UDP port and bridges
// UDP datagrams bidirectionally over dedicated SteamNetworkingMessages channels
// (chInnCtrl / chInnData) to InnWorkerRoute on the guest running the inn server.
//
// Campaign (chData=0), all other scene slots, saves, economy, and SQLite state remain
// strictly on the campaign host. No direct IP addresses or external dependencies are used.

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// Dedicated Steam channels outside campaign (0), tunnel ctrl (1), scenes (2..13), and voice (900).
	chInnCtrl = 910
	chInnData = 911

	// Fixed scene kind permitted for remote delegation.
	innSceneKind = "inn"

	// Binary data frame on chInnData (34-byte header + UDP payload):
	//   [0..3]   magic "INNR"
	//   [4]      version (1)
	//   [5]      slot (uint8)
	//   [6..7]   channel (uint16 big-endian, must equal 2+slot)
	//   [8..15]  worldTag (8-byte SHA-256 prefix of world+"\x00"+sceneKind)
	//   [16..23] battleID (uint64 big-endian)
	//   [24..31] generation (uint64 big-endian)
	//   [32..33] srcPort (uint16 big-endian, host loopback client UDP port)
	//   [34..]   UDP payload
	innDataMagic  = "INNR"
	innDataVer    = 1
	innDataHeader = 34

	innAssignRetry   = 150 * time.Millisecond
	innLivenessCheck = 25 * time.Millisecond
	innIdleConnLimit = 5 * time.Minute
	innMaxClients    = 16
	innPollSleep     = 1 * time.Millisecond
)

// innLease identifies one delegated remote inn scene session.
type innLease struct {
	World      string `json:"world"`
	Slot       int    `json:"slot"`
	Channel    int    `json:"channel"`
	BattleID   uint64 `json:"battle"`
	Generation uint64 `json:"generation"`
	SceneKind  string `json:"scene_kind"`
	WorkerPeer uint64 `json:"worker_peer,omitempty"`
}

type innCtrlMsg struct {
	Type       string `json:"type"` // "ASSIGN", "READY", "STOP"
	World      string `json:"world"`
	Slot       int    `json:"slot"`
	Channel    int    `json:"channel"`
	BattleID   uint64 `json:"battle"`
	Generation uint64 `json:"generation"`
	SceneKind  string `json:"scene_kind"`
}

type innStats struct {
	forwardedUp      atomic.Uint64
	forwardedDown    atomic.Uint64
	rejectedNotReady atomic.Uint64
	rejectedPeer     atomic.Uint64
	rejectedStaleGen atomic.Uint64
	rejectedChannel  atomic.Uint64
	rejectedLease    atomic.Uint64
	rejectedInactive atomic.Uint64
}

// innSceneChannel returns the Steam tunnel channel for a scene slot, or 0 if invalid.
// Campaign (chData=0) and tunnel control (chCtrl=1) are never valid remote inn channels.
func innSceneChannel(slot int) int {
	if slot < 0 || slot >= battleSlots {
		return 0
	}
	return 2 + slot
}

func validateInnLease(l innLease, requireWorker bool) error {
	if l.World == "" || len(l.World) > 128 {
		return errors.New("invalid inn world")
	}
	if l.SceneKind != innSceneKind {
		return fmt.Errorf("unsupported remote scene kind: %q", l.SceneKind)
	}
	wantCh := innSceneChannel(l.Slot)
	if wantCh == 0 || l.Channel != wantCh {
		return fmt.Errorf("invalid remote inn slot/channel: slot=%d channel=%d", l.Slot, l.Channel)
	}
	if l.BattleID == 0 {
		return errors.New("missing inn battle id")
	}
	if l.Generation == 0 {
		return errors.New("missing inn generation")
	}
	if requireWorker && l.WorkerPeer == 0 {
		return errors.New("missing inn worker peer")
	}
	return nil
}

func innWorldTag(world, sceneKind string) [8]byte {
	sum := sha256.Sum256([]byte(world + "\x00" + sceneKind))
	var tag [8]byte
	copy(tag[:], sum[:8])
	return tag
}

func encodeInnCtrl(msgType string, l innLease) []byte {
	b, _ := json.Marshal(innCtrlMsg{
		Type:       msgType,
		World:      l.World,
		Slot:       l.Slot,
		Channel:    l.Channel,
		BattleID:   l.BattleID,
		Generation: l.Generation,
		SceneKind:  l.SceneKind,
	})
	return b
}

func writeInnDataHeader(buf []byte, l innLease, worldTag [8]byte, srcPort uint16) {
	copy(buf[0:4], innDataMagic)
	buf[4] = innDataVer
	buf[5] = uint8(l.Slot)
	binary.BigEndian.PutUint16(buf[6:8], uint16(l.Channel))
	copy(buf[8:16], worldTag[:])
	binary.BigEndian.PutUint64(buf[16:24], l.BattleID)
	binary.BigEndian.PutUint64(buf[24:32], l.Generation)
	binary.BigEndian.PutUint16(buf[32:34], srcPort)
}

func parseInnData(data []byte) (slot, channel int, worldTag [8]byte, battleID, generation uint64, srcPort uint16, payload []byte, ok bool) {
	if len(data) <= innDataHeader || len(data) > innDataHeader+65507 || string(data[0:4]) != innDataMagic || data[4] != innDataVer {
		return 0, 0, [8]byte{}, 0, 0, 0, nil, false
	}
	slot = int(data[5])
	channel = int(binary.BigEndian.Uint16(data[6:8]))
	copy(worldTag[:], data[8:16])
	battleID = binary.BigEndian.Uint64(data[16:24])
	generation = binary.BigEndian.Uint64(data[24:32])
	srcPort = binary.BigEndian.Uint16(data[32:34])
	if srcPort == 0 {
		return 0, 0, [8]byte{}, 0, 0, 0, nil, false
	}
	return slot, channel, worldTag, battleID, generation, srcPort, data[innDataHeader:], true
}

// hostTunnelPeerActive reports whether peer has an active authenticated HostTunnel session.
func hostTunnelPeerActive(ht *HostTunnel, peer uint64) bool {
	if ht == nil || peer == 0 {
		return false
	}
	ht.mu.Lock()
	defer ht.mu.Unlock()
	return ht.authorized[peer] && ht.known[peer] != 0
}

// innMemberChecker requires an active authenticated HostTunnel session and current Steam lobby membership.
// Fails closed if the Steam handle or lobby ID is missing.
func innMemberChecker(ht *HostTunnel, steam Steam, lobby uint64) func(uint64) bool {
	return func(peer uint64) bool {
		if peer == 0 || steam == nil || lobby == 0 {
			return false
		}
		if !hostTunnelPeerActive(ht, peer) {
			return false
		}
		return steam.LobbyHasMember(lobby, peer)
	}
}

// ---------------------------------------------------------------- CAMPAIGN HOST SIDE

type innClientAddr struct {
	addr *net.UDPAddr
	last time.Time
}

// InnHostRoute runs on the campaign host and proxies one selected inn scene slot's local
// loopback UDP port over Steam.Send/Receive to one authorized guest worker after READY.
type InnHostRoute struct {
	lifecycle sync.Mutex
	steam     Steam
	allow     func(uint64) bool
	log       func(string)

	mu         sync.Mutex
	active     *innLease
	ready      bool
	closing    bool
	closeDone  chan struct{}
	lastGen    uint64
	lastAssign time.Time
	localPort  int
	sock       localUDP
	sockDone   chan struct{}
	clients    map[uint16]*innClientAddr
	running    bool
	stop       chan struct{}
	done       chan struct{}

	stats innStats
}

func NewInnHostRoute(steam Steam, allow func(uint64) bool, log func(string)) *InnHostRoute {
	if log == nil {
		log = func(string) {}
	}
	return &InnHostRoute{steam: steam, allow: allow, log: log}
}

func (r *InnHostRoute) isAllowed(peer uint64) bool {
	return peer != 0 && r.allow != nil && r.allow(peer)
}

func (r *InnHostRoute) Start() {
	r.lifecycle.Lock()
	defer r.lifecycle.Unlock()
	if r.running {
		return
	}
	r.running = true
	r.stop = make(chan struct{})
	r.done = make(chan struct{})
	go r.loop()
}

func (r *InnHostRoute) Stop() {
	r.lifecycle.Lock()
	defer r.lifecycle.Unlock()
	// Drain the control loop first so a queued ASSIGN cannot reopen a closed route.
	if r.running {
		close(r.stop)
		<-r.done
		r.running = false
	}
	r.Clear()
}

// Active reports whether a remote inn lease is currently assigned or tearing down.
func (r *InnHostRoute) Active() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active != nil || r.closing
}

// Ready reports whether the assigned worker has completed the READY handshake.
func (r *InnHostRoute) Ready() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active != nil && r.ready
}

// Assign starts a single pending remote inn session on localPort. Traffic is not
// authorized until the assigned worker confirms READY with the exact same lease.
func (r *InnHostRoute) Assign(lease innLease, localPort int) error {
	r.lifecycle.Lock()
	defer r.lifecycle.Unlock()
	if err := validateInnLease(lease, true); err != nil {
		r.stats.rejectedLease.Add(1)
		return err
	}
	if localPort <= 0 || localPort > 65535 {
		r.stats.rejectedChannel.Add(1)
		return fmt.Errorf("invalid local proxy port: %d", localPort)
	}
	if !r.isAllowed(lease.WorkerPeer) {
		r.stats.rejectedInactive.Add(1)
		return errors.New("inn worker is not an active authenticated lobby member")
	}

	r.mu.Lock()
	if r.active != nil || r.closing {
		r.mu.Unlock()
		r.stats.rejectedLease.Add(1)
		return errors.New("remote inn route already active")
	}
	if lease.Generation <= r.lastGen {
		last := r.lastGen
		r.mu.Unlock()
		r.stats.rejectedStaleGen.Add(1)
		return fmt.Errorf("stale inn generation %d <= %d", lease.Generation, last)
	}
	sock, err := listenLocal(localPort)
	if err != nil {
		r.mu.Unlock()
		return fmt.Errorf("bind inn proxy port %d: %w", localPort, err)
	}
	_ = sock.SetReadBuffer(1048576)
	_ = sock.SetWriteBuffer(1048576)

	copyLease := lease
	sockDone := make(chan struct{})
	r.active = &copyLease
	r.ready = false
	r.lastGen = lease.Generation
	r.lastAssign = time.Now()
	r.localPort = localPort
	r.sock = sock
	r.sockDone = sockDone
	r.clients = map[uint16]*innClientAddr{}
	r.mu.Unlock()

	go r.readLocal(sock, sockDone, copyLease)
	if r.steam != nil {
		r.steam.Send(copyLease.WorkerPeer, encodeInnCtrl("ASSIGN", copyLease), chInnCtrl, true)
	}
	return nil
}

// Clear revokes the current inn session, notifies the worker, and releases local resources.
func (r *InnHostRoute) Clear() {
	r.mu.Lock()
	if r.active == nil {
		wait := r.closeDone
		r.mu.Unlock()
		if wait != nil {
			<-wait
		}
		return
	}
	gen := r.active.Generation
	r.mu.Unlock()
	r.clearIf(gen, true)
}

func (r *InnHostRoute) clearIf(gen uint64, notifyWorker bool) {
	r.mu.Lock()
	if r.active == nil || r.active.Generation != gen {
		wait := r.closeDone
		r.mu.Unlock()
		if wait != nil {
			<-wait
		}
		return
	}
	old := *r.active
	sock, sockDone := r.sock, r.sockDone
	closeDone := make(chan struct{})
	r.active = nil
	r.ready = false
	r.localPort = 0
	r.sock = nil
	r.sockDone = nil
	r.clients = nil
	r.closing = true
	r.closeDone = closeDone
	r.mu.Unlock()

	if notifyWorker && r.steam != nil {
		r.steam.Send(old.WorkerPeer, encodeInnCtrl("STOP", old), chInnCtrl, true)
	}
	if sock != nil {
		_ = sock.Close()
	}
	if sockDone != nil {
		<-sockDone
	}
	r.mu.Lock()
	r.closing = false
	r.closeDone = nil
	close(closeDone)
	r.mu.Unlock()
}

func (r *InnHostRoute) readLocal(sock localUDP, done chan struct{}, lease innLease) {
	defer close(done)
	worldTag := innWorldTag(lease.World, lease.SceneKind)
	framed := make([]byte, innDataHeader+maxDatagram)
	for {
		n, addr, err := sock.ReadFromUDP(framed[innDataHeader:])
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil || addr == nil {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if n <= 0 || addr.Port <= 0 || addr.Port > 65535 {
			continue
		}
		r.mu.Lock()
		if r.active == nil || r.active.Generation != lease.Generation {
			r.mu.Unlock()
			return
		}
		if !r.ready {
			r.mu.Unlock()
			r.stats.rejectedNotReady.Add(1)
			continue
		}
		r.mu.Unlock()

		if !r.isAllowed(lease.WorkerPeer) {
			r.stats.rejectedInactive.Add(1)
			go r.clearIf(lease.Generation, true)
			return
		}
		srcPort := uint16(addr.Port)
		r.mu.Lock()
		if r.active == nil || !r.ready || r.active.Generation != lease.Generation {
			r.mu.Unlock()
			return
		}
		if len(r.clients) >= innMaxClients && r.clients[srcPort] == nil {
			r.mu.Unlock()
			continue
		}
		if r.clients == nil {
			r.clients = map[uint16]*innClientAddr{}
		}
		r.clients[srcPort] = &innClientAddr{addr: addr, last: time.Now()}
		r.mu.Unlock()

		if r.steam == nil {
			continue
		}
		writeInnDataHeader(framed, lease, worldTag, srcPort)
		if r.steam.Send(lease.WorkerPeer, framed[:innDataHeader+n], chInnData, false) == steamResultOK {
			r.stats.forwardedUp.Add(1)
		}
	}
}

func (r *InnHostRoute) loop() {
	defer close(r.done)
	lastCheck := time.Now()
	lastClean := time.Now()
	for {
		select {
		case <-r.stop:
			return
		default:
		}
		got := 0
		if r.steam != nil {
			for _, m := range r.steam.Receive(chInnCtrl, 32) {
				got++
				r.handleCtrl(m.Peer, m.Data)
			}
			for _, m := range r.steam.Receive(chInnData, 128) {
				got++
				r.handleData(m.Peer, m.Data)
			}
		}
		if time.Since(lastCheck) >= innLivenessCheck {
			lastCheck = time.Now()
			r.checkActive()
		}
		if time.Since(lastClean) >= 10*time.Second {
			lastClean = time.Now()
			r.mu.Lock()
			for port, c := range r.clients {
				if time.Since(c.last) > innIdleConnLimit {
					delete(r.clients, port)
				}
			}
			r.mu.Unlock()
		}
		if got == 0 {
			time.Sleep(innPollSleep)
		}
	}
}

func (r *InnHostRoute) checkActive() {
	r.mu.Lock()
	if r.active == nil {
		r.mu.Unlock()
		return
	}
	lease := *r.active
	needAssign := !r.ready && time.Since(r.lastAssign) >= innAssignRetry
	if needAssign {
		r.lastAssign = time.Now()
	}
	r.mu.Unlock()

	if !r.isAllowed(lease.WorkerPeer) {
		r.stats.rejectedInactive.Add(1)
		r.clearIf(lease.Generation, true)
		return
	}
	if needAssign && r.steam != nil {
		r.steam.Send(lease.WorkerPeer, encodeInnCtrl("ASSIGN", lease), chInnCtrl, true)
	}
}

func (r *InnHostRoute) handleCtrl(peer uint64, data []byte) {
	var msg innCtrlMsg
	if len(data) > 1024 || json.Unmarshal(data, &msg) != nil {
		r.stats.rejectedLease.Add(1)
		return
	}

	r.mu.Lock()
	if r.active == nil {
		r.mu.Unlock()
		r.stats.rejectedNotReady.Add(1)
		return
	}
	lease := *r.active
	r.mu.Unlock()

	if peer != lease.WorkerPeer {
		r.stats.rejectedPeer.Add(1)
		return
	}
	if !r.isAllowed(peer) {
		r.stats.rejectedInactive.Add(1)
		r.clearIf(lease.Generation, true)
		return
	}
	if msg.SceneKind != innSceneKind {
		r.stats.rejectedLease.Add(1)
		return
	}
	if msg.Slot != lease.Slot || msg.Channel != lease.Channel || innSceneChannel(msg.Slot) != msg.Channel {
		r.stats.rejectedChannel.Add(1)
		return
	}
	if msg.Generation != lease.Generation {
		r.stats.rejectedStaleGen.Add(1)
		return
	}
	if msg.World != lease.World || msg.BattleID != lease.BattleID {
		r.stats.rejectedLease.Add(1)
		return
	}

	switch msg.Type {
	case "READY":
		r.mu.Lock()
		if r.active != nil && r.active.Generation == lease.Generation {
			r.ready = true
		}
		r.mu.Unlock()
	case "STOP":
		r.clearIf(lease.Generation, false)
	default:
		r.stats.rejectedLease.Add(1)
	}
}

func (r *InnHostRoute) handleData(peer uint64, data []byte) {
	slot, channel, worldTag, battleID, gen, srcPort, payload, ok := parseInnData(data)
	if !ok {
		r.stats.rejectedLease.Add(1)
		return
	}

	r.mu.Lock()
	if r.active == nil {
		r.mu.Unlock()
		r.stats.rejectedNotReady.Add(1)
		return
	}
	lease := *r.active
	ready := r.ready
	r.mu.Unlock()

	if peer != lease.WorkerPeer {
		r.stats.rejectedPeer.Add(1)
		return
	}
	if !ready {
		r.stats.rejectedNotReady.Add(1)
		return
	}
	if !r.isAllowed(peer) {
		r.stats.rejectedInactive.Add(1)
		r.clearIf(lease.Generation, true)
		return
	}
	if slot != lease.Slot || channel != lease.Channel || innSceneChannel(slot) != channel {
		r.stats.rejectedChannel.Add(1)
		return
	}
	if gen != lease.Generation {
		r.stats.rejectedStaleGen.Add(1)
		return
	}
	if worldTag != innWorldTag(lease.World, lease.SceneKind) || battleID != lease.BattleID {
		r.stats.rejectedLease.Add(1)
		return
	}

	r.mu.Lock()
	if r.active == nil || !r.ready || r.active.Generation != lease.Generation {
		r.mu.Unlock()
		return
	}
	sock := r.sock
	var target *net.UDPAddr
	if c := r.clients[srcPort]; c != nil {
		c.last = time.Now()
		target = c.addr
	}
	r.mu.Unlock()

	if sock == nil || target == nil {
		return
	}
	if _, err := sock.WriteToUDP(payload, target); err == nil {
		r.stats.forwardedDown.Add(1)
	}
}

// ---------------------------------------------------------------- REMOTE INN WORKER SIDE

type innBackendConn struct {
	conn localUDP
	done chan struct{}
	last time.Time
}

// InnWorkerRoute runs on the authorized guest hosting the inn scene server locally
// on 127.0.0.1:<targetPort>. It accepts assignments only from hostPeer for one fixed
// world/slot of scene kind "inn", replies READY, and bridges traffic over Steam.
type InnWorkerRoute struct {
	lifecycle                          sync.Mutex
	steam                              Steam
	hostPeer                           uint64
	expectedBattle, expectedGeneration uint64 // pinned by the native lab before Start
	expectedWorld                      string
	expectedSlot                       int
	targetPort                         int
	allowHost                          func() bool
	log                                func(string)

	mu        sync.Mutex
	active    *innLease
	ready     bool
	closing   bool
	closeDone chan struct{}
	lastGen   uint64
	conns     map[uint16]*innBackendConn
	running   bool
	stop      chan struct{}
	done      chan struct{}

	stats innStats
}

func NewInnWorkerRoute(steam Steam, hostPeer uint64, world string, slot, targetPort int, allowHost func() bool, log func(string)) (*InnWorkerRoute, error) {
	if hostPeer == 0 {
		return nil, errors.New("missing inn host peer")
	}
	if world == "" || len(world) > 128 {
		return nil, errors.New("invalid inn world")
	}
	if innSceneChannel(slot) == 0 {
		return nil, fmt.Errorf("invalid inn slot: %d", slot)
	}
	if targetPort <= 0 || targetPort > 65535 {
		return nil, fmt.Errorf("invalid local inn target port: %d", targetPort)
	}
	if log == nil {
		log = func(string) {}
	}
	return &InnWorkerRoute{
		steam:         steam,
		hostPeer:      hostPeer,
		expectedWorld: world,
		expectedSlot:  slot,
		targetPort:    targetPort,
		allowHost:     allowHost,
		log:           log,
		conns:         map[uint16]*innBackendConn{},
	}, nil
}

func (r *InnWorkerRoute) hostAllowed() bool {
	return r.allowHost != nil && r.allowHost()
}

func (r *InnWorkerRoute) Start() {
	r.lifecycle.Lock()
	defer r.lifecycle.Unlock()
	if r.running {
		return
	}
	r.running = true
	r.stop = make(chan struct{})
	r.done = make(chan struct{})
	go r.loop()
}

func (r *InnWorkerRoute) Stop() {
	r.lifecycle.Lock()
	defer r.lifecycle.Unlock()
	// Drain the control loop first so a queued ASSIGN cannot reopen a closed route.
	if r.running {
		close(r.stop)
		<-r.done
		r.running = false
	}
	r.clearLocal(true)
}

func (r *InnWorkerRoute) Ready() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active != nil && r.ready
}

func (r *InnWorkerRoute) Active() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active != nil || r.closing
}

func (r *InnWorkerRoute) clearLocal(notifyHost bool) {
	r.mu.Lock()
	if r.active == nil && len(r.conns) == 0 {
		wait := r.closeDone
		r.mu.Unlock()
		if wait != nil {
			<-wait
		}
		return
	}
	var old innLease
	hasOld := r.active != nil
	if hasOld {
		old = *r.active
	}
	conns := r.conns
	closeDone := make(chan struct{})
	r.active = nil
	r.ready = false
	r.conns = map[uint16]*innBackendConn{}
	r.closing = true
	r.closeDone = closeDone
	r.mu.Unlock()

	if notifyHost && hasOld && r.steam != nil {
		r.steam.Send(r.hostPeer, encodeInnCtrl("STOP", old), chInnCtrl, true)
	}
	for _, c := range conns {
		_ = c.conn.Close()
	}
	for _, c := range conns {
		<-c.done
	}
	r.mu.Lock()
	r.closing = false
	r.closeDone = nil
	close(closeDone)
	r.mu.Unlock()
}

func (r *InnWorkerRoute) loop() {
	defer close(r.done)
	lastCheck := time.Now()
	lastClean := time.Now()
	for {
		select {
		case <-r.stop:
			return
		default:
		}
		got := 0
		if r.steam != nil {
			for _, m := range r.steam.Receive(chInnCtrl, 32) {
				got++
				r.handleCtrl(m.Peer, m.Data)
			}
			for _, m := range r.steam.Receive(chInnData, 128) {
				got++
				r.handleData(m.Peer, m.Data)
			}
		}
		if time.Since(lastCheck) >= innLivenessCheck {
			lastCheck = time.Now()
			if r.Active() && !r.hostAllowed() {
				r.stats.rejectedInactive.Add(1)
				r.clearLocal(false)
			}
		}
		if time.Since(lastClean) >= 10*time.Second {
			lastClean = time.Now()
			var expired []*innBackendConn
			r.mu.Lock()
			for port, c := range r.conns {
				if time.Since(c.last) > innIdleConnLimit {
					expired = append(expired, c)
					delete(r.conns, port)
				}
			}
			r.mu.Unlock()
			for _, c := range expired {
				_ = c.conn.Close()
				<-c.done
			}
		}
		if got == 0 {
			time.Sleep(innPollSleep)
		}
	}
}

func (r *InnWorkerRoute) handleCtrl(peer uint64, data []byte) {
	if peer != r.hostPeer {
		r.stats.rejectedPeer.Add(1)
		return
	}
	if !r.hostAllowed() {
		r.stats.rejectedInactive.Add(1)
		r.clearLocal(false)
		return
	}
	var msg innCtrlMsg
	if len(data) > 1024 || json.Unmarshal(data, &msg) != nil {
		r.stats.rejectedLease.Add(1)
		return
	}
	if msg.SceneKind != innSceneKind {
		r.stats.rejectedLease.Add(1)
		return
	}
	wantCh := innSceneChannel(r.expectedSlot)
	if msg.Slot != r.expectedSlot || msg.Channel != wantCh {
		r.stats.rejectedChannel.Add(1)
		return
	}
	if msg.World != r.expectedWorld || msg.BattleID == 0 || msg.Generation == 0 ||
		(r.expectedBattle != 0 && (msg.BattleID != r.expectedBattle || msg.Generation != r.expectedGeneration)) {
		r.stats.rejectedLease.Add(1)
		return
	}

	switch msg.Type {
	case "ASSIGN":
		r.mu.Lock()
		if r.active != nil && msg.Generation == r.active.Generation {
			same := r.active.BattleID == msg.BattleID && r.active.World == msg.World
			lease := *r.active
			ready := r.ready
			r.mu.Unlock()
			if !same {
				r.stats.rejectedLease.Add(1)
				return
			}
			if ready && r.steam != nil {
				r.steam.Send(r.hostPeer, encodeInnCtrl("READY", lease), chInnCtrl, true)
			}
			return
		}
		if msg.Generation <= r.lastGen {
			r.mu.Unlock()
			r.stats.rejectedStaleGen.Add(1)
			return
		}
		r.mu.Unlock()

		// Cleanly tear down any older generation before activating the newer one.
		r.clearLocal(false)

		lease := innLease{
			World:      msg.World,
			Slot:       msg.Slot,
			Channel:    msg.Channel,
			BattleID:   msg.BattleID,
			Generation: msg.Generation,
			SceneKind:  msg.SceneKind,
		}
		r.mu.Lock()
		if msg.Generation <= r.lastGen {
			r.mu.Unlock()
			r.stats.rejectedStaleGen.Add(1)
			return
		}
		r.active = &lease
		r.lastGen = msg.Generation
		r.ready = true
		r.mu.Unlock()

		if r.steam != nil {
			r.steam.Send(r.hostPeer, encodeInnCtrl("READY", lease), chInnCtrl, true)
		}
	case "STOP":
		r.mu.Lock()
		if r.active == nil {
			r.mu.Unlock()
			return
		}
		if msg.Generation != r.active.Generation {
			r.mu.Unlock()
			r.stats.rejectedStaleGen.Add(1)
			return
		}
		if msg.BattleID != r.active.BattleID {
			r.mu.Unlock()
			r.stats.rejectedLease.Add(1)
			return
		}
		r.mu.Unlock()
		r.clearLocal(false)
	default:
		r.stats.rejectedLease.Add(1)
	}
}

func (r *InnWorkerRoute) connFor(srcPort uint16, lease innLease) localUDP {
	r.mu.Lock()
	if r.active == nil || !r.ready || r.active.Generation != lease.Generation {
		r.mu.Unlock()
		return nil
	}
	if c, ok := r.conns[srcPort]; ok {
		c.last = time.Now()
		r.mu.Unlock()
		return c.conn
	}
	if len(r.conns) >= innMaxClients {
		r.mu.Unlock()
		return nil
	}
	r.mu.Unlock()

	conn, err := dialLocal(r.targetPort)
	if err != nil {
		return nil
	}
	_ = conn.SetReadBuffer(1048576)
	_ = conn.SetWriteBuffer(1048576)

	r.mu.Lock()
	if r.active == nil || !r.ready || r.active.Generation != lease.Generation {
		r.mu.Unlock()
		_ = conn.Close()
		return nil
	}
	if existing, ok := r.conns[srcPort]; ok {
		existing.last = time.Now()
		r.mu.Unlock()
		_ = conn.Close()
		return existing.conn
	}
	if len(r.conns) >= innMaxClients {
		r.mu.Unlock()
		conn.Close()
		return nil
	}
	done := make(chan struct{})
	r.conns[srcPort] = &innBackendConn{conn: conn, done: done, last: time.Now()}
	r.mu.Unlock()

	go r.readBackend(conn, done, lease, srcPort)
	return conn
}

func (r *InnWorkerRoute) readBackend(conn localUDP, done chan struct{}, lease innLease, srcPort uint16) {
	defer close(done)
	worldTag := innWorldTag(lease.World, lease.SceneKind)
	framed := make([]byte, innDataHeader+maxDatagram)
	writeInnDataHeader(framed, lease, worldTag, srcPort)
	for {
		n, err := conn.Read(framed[innDataHeader:])
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if n <= 0 {
			continue
		}
		if !r.hostAllowed() {
			r.stats.rejectedInactive.Add(1)
			go r.clearLocal(false)
			return
		}
		r.mu.Lock()
		ok := r.active != nil && r.ready && r.active.Generation == lease.Generation
		if ok {
			if c := r.conns[srcPort]; c != nil {
				c.last = time.Now()
			}
		}
		r.mu.Unlock()
		if !ok {
			return
		}
		if r.steam == nil {
			continue
		}
		if r.steam.Send(r.hostPeer, framed[:innDataHeader+n], chInnData, false) == steamResultOK {
			r.stats.forwardedDown.Add(1)
		}
	}
}

func (r *InnWorkerRoute) handleData(peer uint64, data []byte) {
	if peer != r.hostPeer {
		r.stats.rejectedPeer.Add(1)
		return
	}
	slot, channel, worldTag, battleID, gen, srcPort, payload, ok := parseInnData(data)
	if !ok {
		r.stats.rejectedLease.Add(1)
		return
	}
	if !r.hostAllowed() {
		r.stats.rejectedInactive.Add(1)
		r.clearLocal(false)
		return
	}

	r.mu.Lock()
	if r.active == nil || !r.ready {
		r.mu.Unlock()
		r.stats.rejectedNotReady.Add(1)
		return
	}
	lease := *r.active
	r.mu.Unlock()

	if slot != lease.Slot || channel != lease.Channel || innSceneChannel(slot) != channel {
		r.stats.rejectedChannel.Add(1)
		return
	}
	if gen != lease.Generation {
		r.stats.rejectedStaleGen.Add(1)
		return
	}
	if worldTag != innWorldTag(lease.World, lease.SceneKind) || battleID != lease.BattleID {
		r.stats.rejectedLease.Add(1)
		return
	}
	conn := r.connFor(srcPort, lease)
	if conn == nil {
		return
	}
	if _, err := conn.Write(payload); err == nil {
		r.stats.forwardedUp.Add(1)
	}
}
