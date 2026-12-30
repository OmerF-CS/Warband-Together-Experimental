//go:build windows

package main

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	cbGameLobbyJoinRequested = 333
	cbAPICallCompleted       = 703
	cbMsgSessionRequest      = 1251
	cbMsgSessionFailed       = 1252

	sendUnreliableNoDelay = 0 | 1 | 4 | 32
	sendReliable          = 8 | 32
)

type winSteam struct {
	mu      sync.Mutex
	dll     *syscall.DLL
	procs   map[string]*syscall.Proc
	pipe    uintptr
	user    uintptr
	friends uintptr
	mm      uintptr
	netMsg  uintptr
	netUtil uintptr
	live    bool        // guarded by mu: the DLL may be called
	ready   atomic.Bool // Init finished
	direct  bool        // SetDirect
	lan     bool        // SetLAN
	results map[uint64]callResult
	ids     map[uint64][]byte // cached SteamNetworkingIdentity per peer
	recv    [128]uintptr

	onSession func(uint64)
	onJoin    func(lobby, friend uint64)
	onFailed  func(peer uint64, reason int)
}

// Resolved once in Init, so a missing export is a start-up error and never a crash later.
var requiredSteamProcs = []string{
	"SteamAPI_GetHSteamPipe",
	"SteamAPI_ISteamFriends_GetFriendByIndex",
	"SteamAPI_ISteamFriends_GetFriendCount",
	"SteamAPI_ISteamFriends_GetFriendPersonaName",
	"SteamAPI_ISteamFriends_GetFriendPersonaState",
	"SteamAPI_ISteamFriends_GetPersonaName",
	"SteamAPI_ISteamMatchmaking_AddRequestLobbyListDistanceFilter",
	"SteamAPI_ISteamMatchmaking_AddRequestLobbyListResultCountFilter",
	"SteamAPI_ISteamMatchmaking_AddRequestLobbyListStringFilter",
	"SteamAPI_ISteamMatchmaking_CreateLobby",
	"SteamAPI_ISteamMatchmaking_GetLobbyByIndex",
	"SteamAPI_ISteamMatchmaking_GetLobbyData",
	"SteamAPI_ISteamMatchmaking_GetLobbyMemberByIndex",
	"SteamAPI_ISteamMatchmaking_GetLobbyMemberLimit",
	"SteamAPI_ISteamMatchmaking_GetLobbyOwner",
	"SteamAPI_ISteamMatchmaking_GetNumLobbyMembers",
	"SteamAPI_ISteamMatchmaking_InviteUserToLobby",
	"SteamAPI_ISteamMatchmaking_JoinLobby",
	"SteamAPI_ISteamMatchmaking_LeaveLobby",
	"SteamAPI_ISteamMatchmaking_RequestLobbyList",
	"SteamAPI_ISteamMatchmaking_SetLobbyData",
	"SteamAPI_ISteamNetworkingMessages_AcceptSessionWithUser",
	"SteamAPI_ISteamNetworkingMessages_CloseSessionWithUser",
	"SteamAPI_ISteamNetworkingMessages_ReceiveMessagesOnChannel",
	"SteamAPI_ISteamNetworkingMessages_SendMessageToUser",
	"SteamAPI_ISteamNetworkingUtils_GetRelayNetworkStatus",
	"SteamAPI_ISteamNetworkingUtils_InitRelayNetworkAccess",
	"SteamAPI_ISteamUser_GetSteamID",
	"SteamAPI_Init",
	"SteamAPI_ManualDispatch_FreeLastCallback",
	"SteamAPI_ManualDispatch_GetAPICallResult",
	"SteamAPI_ManualDispatch_GetNextCallback",
	"SteamAPI_ManualDispatch_Init",
	"SteamAPI_ManualDispatch_RunFrame",
	"SteamAPI_Shutdown",
	"SteamAPI_SteamFriends_v017",
	"SteamAPI_SteamMatchmaking_v009",
	"SteamAPI_SteamNetworkingIdentity_Clear",
	"SteamAPI_SteamNetworkingIdentity_GetSteamID64",
	"SteamAPI_SteamNetworkingIdentity_SetSteamID64",
	"SteamAPI_SteamNetworkingMessage_t_Release",
	"SteamAPI_SteamNetworkingMessages_SteamAPI_v002",
	"SteamAPI_SteamNetworkingUtils_SteamAPI_v004",
	"SteamAPI_SteamUser_v023",
}

type callResult struct {
	id     int32
	data   []byte
	failed bool
}

func newSteam() Steam {
	return &winSteam{procs: map[string]*syscall.Proc{}, results: map[uint64]callResult{}, ids: map[uint64][]byte{}}
}

// call: tum Steam cagrilari tek kilit altinda (ManualDispatch thread-safe degil)
// Pointer arguments must escape: a stack move between the uintptr conversion and
// the DLL call would otherwise leave Steam writing to a stale Go stack address.
//
//go:uintptrescapes
func (s *winSteam) call(name string, args ...uintptr) uintptr {
	pr := s.procs[name]
	if !s.live || pr == nil { // before Init or after Shutdown
		return 0
	}
	r, _, _ := pr.Call(args...)
	return r
}

func cstr(s string) []byte {
	return append([]byte(s), 0)
}

func gostr(p uintptr) string {
	if p == 0 {
		return ""
	}
	var b []byte
	for i := 0; i < 4096; i++ {
		c := *(*byte)(unsafe.Pointer(p + uintptr(i)))
		if c == 0 {
			break
		}
		b = append(b, c)
	}
	return string(b)
}

func (s *winSteam) Init(root string) error {
	os.Setenv("SteamAppId", fmt.Sprint(appIDWarband))
	os.Setenv("SteamGameId", fmt.Sprint(appIDWarband))
	path := filepath.Join(root, "steam_api64.dll")
	dll, err := syscall.LoadDLL(path)
	if err != nil {
		return fmt.Errorf("steam_api64.dll yuklenemedi: %v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dll = dll
	for _, name := range requiredSteamProcs {
		pr, err := dll.FindProc(name)
		if err != nil {
			return fmt.Errorf("steam_api64.dll uyumsuz: %s yok", name)
		}
		s.procs[name] = pr
	}
	clear(s.results)
	s.live = true
	defer func() { s.live = s.ready.Load() }()
	if s.call("SteamAPI_Init")&0xff == 0 {
		return fmt.Errorf("SteamAPI_Init basarisiz (Steam acik mi?)")
	}
	s.call("SteamAPI_ManualDispatch_Init")
	s.pipe = s.call("SteamAPI_GetHSteamPipe")
	s.user = s.call("SteamAPI_SteamUser_v023")
	s.friends = s.call("SteamAPI_SteamFriends_v017")
	s.mm = s.call("SteamAPI_SteamMatchmaking_v009")
	s.netMsg = s.call("SteamAPI_SteamNetworkingMessages_SteamAPI_v002")
	s.netUtil = s.call("SteamAPI_SteamNetworkingUtils_SteamAPI_v004")
	if s.pipe == 0 || s.user == 0 || s.friends == 0 || s.mm == 0 || s.netMsg == 0 || s.netUtil == 0 {
		s.call("SteamAPI_Shutdown")
		return fmt.Errorf("Steam arayuzleri alinamadi")
	}
	// Leave room for campaign sync bursts. Keep the lower bound modest: it is a floor
	// per player, and a higher one would flood a host with a weak upload line.
	// 9=SendBufferSize, 10=SendRateMin, 11=SendRateMax (ESteamNetworkingConfigValue).
	// 24=TimeoutInitial, 25=TimeoutConnected in ms: Steam gives up after 10 s by default, which
	// tears the session down during a short internet cut that the game itself would survive.
	if pr, err := dll.FindProc("SteamAPI_ISteamNetworkingUtils_SetGlobalConfigValueInt32"); err == nil {
		for _, kv := range [][2]uintptr{{9, 4 << 20}, {11, 2 << 20}, {10, 256 << 10}, {24, 20000}, {25, 20000}} {
			pr.Call(s.netUtil, kv[0], kv[1])
		}
	}
	s.call("SteamAPI_ISteamNetworkingUtils_InitRelayNetworkAccess", s.netUtil)
	s.ready.Store(true)
	return nil
}

func (s *winSteam) Shutdown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ready.Swap(false) {
		s.call("SteamAPI_Shutdown")
	}
	s.live = false
}

// SetDirect lets Steam try a direct path (ICE) next to its relays and pick the faster one.
// It works only when both players allow it, and it shows them each other's IP address.
func (s *winSteam) SetDirect(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.direct = on
	s.applyPaths()
}

// SetLAN allows only the addresses of the own network: two PCs of one house talk without the way through the internet.
func (s *winSteam) SetLAN(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lan = on
	s.applyPaths()
}

// 104=P2P_Transport_ICE_Enable: 1 = relay, 2 = private, 4 = public addresses; -1 = Steam's default.
func (s *winSteam) applyPaths() {
	if s.dll == nil {
		return
	}
	value := uintptr(0xFFFFFFFF)
	if s.lan {
		value = 3
	}
	if s.direct {
		value = 7
	}
	if pr, err := s.dll.FindProc("SteamAPI_ISteamNetworkingUtils_SetGlobalConfigValueInt32"); err == nil {
		pr.Call(s.netUtil, 104, value)
	}
}

func (s *winSteam) Ready() bool { return s.ready.Load() }

func (s *winSteam) SetHandlers(onSession func(uint64), onJoin func(lobby, friend uint64)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onSession = onSession
	s.onJoin = onJoin
}

func (s *winSteam) SetFailureHandler(onFailed func(peer uint64, reason int)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onFailed = onFailed
}

func (s *winSteam) SteamID() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return uint64(s.call("SteamAPI_ISteamUser_GetSteamID", s.user))
}

func (s *winSteam) PersonaName() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return gostr(s.call("SteamAPI_ISteamFriends_GetPersonaName", s.friends))
}

func (s *winSteam) NameOf(user uint64) string {
	if user == 0 {
		return s.PersonaName()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return gostr(s.call("SteamAPI_ISteamFriends_GetFriendPersonaName", s.friends, uintptr(user)))
}

const (
	steamVoiceStart  = "SteamAPI_ISteamUser_StartVoiceRecording"
	steamVoiceStop   = "SteamAPI_ISteamUser_StopVoiceRecording"
	steamVoiceGet    = "SteamAPI_ISteamUser_GetVoice"
	steamVoiceDecode = "SteamAPI_ISteamUser_DecompressVoice"
)

// The voice of Steam: its microphone (the one picked in Steam), its noise gate and its codec. A Steam without these
// functions only has no voice.
func (s *winSteam) voiceCall(name string) bool {
	if !s.live {
		return false
	}
	if s.procs[name] == nil {
		pr, err := s.dll.FindProc(name)
		if err != nil {
			return false
		}
		s.procs[name] = pr
	}
	return true
}

func (s *winSteam) VoiceStart() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, name := range []string{steamVoiceStart, steamVoiceStop,
		steamVoiceGet, steamVoiceDecode} {
		if !s.voiceCall(name) {
			return false
		}
	}
	s.call(steamVoiceStart, s.user)
	return true
}

func (s *winSteam) VoiceStop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.voiceCall(steamVoiceStop) {
		s.call(steamVoiceStop, s.user)
	}
}

// VoiceRead returns what was said since the last call, compressed; nothing while it is quiet.
func (s *winSteam) VoiceRead() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.voiceCall(steamVoiceGet) {
		return nil
	}
	buf, n := make([]byte, 8<<10), uint32(0)
	r := s.call(steamVoiceGet, s.user, 1, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)),
		uintptr(unsafe.Pointer(&n)), 0, 0, 0, 0, 0)
	runtime.KeepAlive(buf)
	if int32(r) != 0 || n == 0 || int(n) > len(buf) { // k_EVoiceResultOK
		return nil
	}
	return buf[:n]
}

func (s *winSteam) VoiceDecode(data []byte) []int16 {
	if len(data) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.voiceCall(steamVoiceDecode) {
		return nil
	}
	for size := 22 << 10; size <= 176<<10; size *= 2 {
		pcm, n := make([]int16, size/2), uint32(0)
		r := s.call(steamVoiceDecode, s.user, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)),
			uintptr(unsafe.Pointer(&pcm[0])), uintptr(size), uintptr(unsafe.Pointer(&n)), voiceRate)
		runtime.KeepAlive(data)
		if int32(r) == 4 { // k_EVoiceResultBufferTooSmall
			continue
		}
		if int32(r) != 0 || int(n) > size {
			return nil
		}
		return pcm[:n/2]
	}
	return nil
}

func (s *winSteam) Friends() []Friend {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := int(int32(s.call("SteamAPI_ISteamFriends_GetFriendCount", s.friends, 0x04)))
	out := []Friend{}
	for i := 0; i < n; i++ {
		id := uint64(s.call("SteamAPI_ISteamFriends_GetFriendByIndex", s.friends, uintptr(i), 0x04))
		st := int(int32(s.call("SteamAPI_ISteamFriends_GetFriendPersonaState", s.friends, uintptr(id))))
		name := gostr(s.call("SteamAPI_ISteamFriends_GetFriendPersonaName", s.friends, uintptr(id)))
		if name == "" {
			name = fmt.Sprint(id)
		}
		out = append(out, Friend{SteamID: id, Name: name, State: st})
	}
	return out
}

func (s *winSteam) RelayAvailable() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var buf [16 + 256]byte
	r := int(int32(s.call("SteamAPI_ISteamNetworkingUtils_GetRelayNetworkStatus", s.netUtil, uintptr(unsafe.Pointer(&buf[0])))))
	runtime.KeepAlive(&buf)
	return r
}

// Pump: callback kuyrugunu bosaltir (asenkron cagri sonuclari, oturum istekleri, davetler)
func (s *winSteam) Pump() {
	s.mu.Lock()
	var sessions []uint64
	var joins, failures [][2]uint64
	if s.live {
		s.call("SteamAPI_ManualDispatch_RunFrame", s.pipe)
		var cb [24]byte
		for s.call("SteamAPI_ManualDispatch_GetNextCallback", s.pipe, uintptr(unsafe.Pointer(&cb[0])))&0xff != 0 {
			id := int32(binary.LittleEndian.Uint32(cb[4:8]))
			param := uintptr(binary.LittleEndian.Uint64(cb[8:16]))
			size := int32(binary.LittleEndian.Uint32(cb[16:20]))
			switch {
			case id == cbAPICallCompleted && param != 0:
				h := *(*uint64)(unsafe.Pointer(param))
				expected := *(*int32)(unsafe.Pointer(param + 8))
				cub := *(*uint32)(unsafe.Pointer(param + 12))
				if cub == 0 {
					cub = 1
				}
				buf := make([]byte, cub)
				var failed byte
				got := s.call("SteamAPI_ManualDispatch_GetAPICallResult", s.pipe, uintptr(h),
					uintptr(unsafe.Pointer(&buf[0])), uintptr(cub), uintptr(expected), uintptr(unsafe.Pointer(&failed)))
				if got&0xff != 0 {
					if len(s.results) > 32 { // answers nobody waits for any more
						clear(s.results)
					}
					s.results[h] = callResult{id: expected, data: buf, failed: failed != 0}
				}
			case id == cbMsgSessionRequest && param != 0:
				peer := uint64(s.call("SteamAPI_SteamNetworkingIdentity_GetSteamID64", param))
				sessions = append(sessions, peer)
			case id == cbMsgSessionFailed && param != 0 && size >= 184:
				// SteamNetConnectionInfo_t: identity at 0, m_eEndReason at 180.
				peer := uint64(s.call("SteamAPI_SteamNetworkingIdentity_GetSteamID64", param))
				reason := *(*int32)(unsafe.Pointer(param + 180))
				failures = append(failures, [2]uint64{peer, uint64(reason)})
			case id == cbGameLobbyJoinRequested && param != 0 && size >= 16:
				lobby := *(*uint64)(unsafe.Pointer(param))
				friend := *(*uint64)(unsafe.Pointer(param + 8))
				joins = append(joins, [2]uint64{lobby, friend})
			}
			s.call("SteamAPI_ManualDispatch_FreeLastCallback", s.pipe)
		}
	}
	onSession, onJoin, onFailed := s.onSession, s.onJoin, s.onFailed
	s.mu.Unlock()
	for _, p := range sessions {
		if onSession != nil {
			onSession(p)
		}
	}
	for _, f := range failures {
		if onFailed != nil {
			onFailed(f[0], int(f[1]))
		}
	}
	for _, j := range joins {
		if onJoin != nil {
			onJoin(j[0], j[1])
		}
	}
}

func (s *winSteam) wait(h uint64, timeout time.Duration) (callResult, bool) {
	t0 := time.Now()
	for time.Since(t0) < timeout {
		s.Pump()
		s.mu.Lock()
		r, ok := s.results[h]
		if ok {
			delete(s.results, h)
		}
		s.mu.Unlock()
		if ok {
			return r, true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return callResult{}, false
}

func (s *winSteam) CreateLobby(maxMembers int) (uint64, int) {
	s.mu.Lock()
	h := uint64(s.call("SteamAPI_ISteamMatchmaking_CreateLobby", s.mm, lobbyTypePublic, uintptr(maxMembers)))
	s.mu.Unlock()
	if h == 0 {
		return 0, -2
	}
	r, ok := s.wait(h, 15*time.Second)
	if !ok {
		return 0, steamNoAnswer
	}
	if r.failed || r.id != 513 || len(r.data) < 16 {
		return 0, -3
	}
	result := int(binary.LittleEndian.Uint32(r.data[0:4]))
	if result != 1 {
		return 0, result
	}
	return binary.LittleEndian.Uint64(r.data[8:16]), result
}

func (s *winSteam) SetLobbyData(lobby uint64, key, val string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	kb := cstr(key)
	vb := cstr(val)
	r := s.call("SteamAPI_ISteamMatchmaking_SetLobbyData", s.mm, uintptr(lobby),
		uintptr(unsafe.Pointer(&kb[0])), uintptr(unsafe.Pointer(&vb[0])))
	runtime.KeepAlive(kb)
	runtime.KeepAlive(vb)
	return r&0xff != 0
}

func (s *winSteam) LobbyData(lobby uint64, key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	kb := cstr(key)
	r := s.call("SteamAPI_ISteamMatchmaking_GetLobbyData", s.mm, uintptr(lobby),
		uintptr(unsafe.Pointer(&kb[0])))
	runtime.KeepAlive(kb)
	return gostr(r)
}

func (s *winSteam) LobbyOwner(lobby uint64) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return uint64(s.call("SteamAPI_ISteamMatchmaking_GetLobbyOwner", s.mm, uintptr(lobby)))
}

func (s *winSteam) ListLobbies() []Lobby {
	s.mu.Lock()
	s.call("SteamAPI_ISteamMatchmaking_AddRequestLobbyListDistanceFilter", s.mm, 3)
	kb := cstr(lobbyTagKey)
	vb := cstr(lobbyTagVal)
	s.call("SteamAPI_ISteamMatchmaking_AddRequestLobbyListStringFilter", s.mm,
		uintptr(unsafe.Pointer(&kb[0])), uintptr(unsafe.Pointer(&vb[0])), 0)
	runtime.KeepAlive(kb)
	runtime.KeepAlive(vb)
	s.call("SteamAPI_ISteamMatchmaking_AddRequestLobbyListResultCountFilter", s.mm, 50)
	h := uint64(s.call("SteamAPI_ISteamMatchmaking_RequestLobbyList", s.mm))
	s.mu.Unlock()
	r, ok := s.wait(h, 8*time.Second)
	if !ok || r.failed || len(r.data) < 4 {
		return nil
	}
	n := int(binary.LittleEndian.Uint32(r.data[0:4]))
	out := []Lobby{}
	for i := 0; i < n; i++ {
		s.mu.Lock()
		id := uint64(s.call("SteamAPI_ISteamMatchmaking_GetLobbyByIndex", s.mm, uintptr(i)))
		owner := uint64(s.call("SteamAPI_ISteamMatchmaking_GetLobbyOwner", s.mm, uintptr(id)))
		mem := int(int32(s.call("SteamAPI_ISteamMatchmaking_GetNumLobbyMembers", s.mm, uintptr(id))))
		max := int(int32(s.call("SteamAPI_ISteamMatchmaking_GetLobbyMemberLimit", s.mm, uintptr(id))))
		s.mu.Unlock()
		if s.LobbyData(id, lobbyTagKey) != lobbyTagVal {
			continue
		}
		out = append(out, Lobby{
			LobbyID: id, OwnerID: owner, Members: mem, MaxMembers: max,
			Name: s.LobbyData(id, "name"), HostName: s.LobbyData(id, "host_name"),
			HasPassword: s.LobbyData(id, "has_password") == "1", Cheats: s.LobbyData(id, "cheats") == "1",
			Version: s.LobbyData(id, "version"),
		})
	}
	return out
}

func (s *winSteam) JoinLobby(lobby uint64) (bool, int) {
	s.mu.Lock()
	h := uint64(s.call("SteamAPI_ISteamMatchmaking_JoinLobby", s.mm, uintptr(lobby)))
	s.mu.Unlock()
	r, ok := s.wait(h, 8*time.Second)
	if !ok {
		return false, -1
	}
	if r.failed || len(r.data) < 20 {
		return false, -2
	}
	result := int(binary.LittleEndian.Uint32(r.data[16:20]))
	return result == steamResultOK, result
}

func (s *winSteam) LeaveLobby(lobby uint64) {
	if lobby == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.call("SteamAPI_ISteamMatchmaking_LeaveLobby", s.mm, uintptr(lobby))
}

func (s *winSteam) Invite(lobby, friend uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.call("SteamAPI_ISteamMatchmaking_InviteUserToLobby", s.mm, uintptr(lobby), uintptr(friend))&0xff != 0
}

func (s *winSteam) LobbyHasMember(lobby, user uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := int(int32(s.call("SteamAPI_ISteamMatchmaking_GetNumLobbyMembers", s.mm, uintptr(lobby))))
	for i := 0; i < n; i++ {
		if uint64(s.call("SteamAPI_ISteamMatchmaking_GetLobbyMemberByIndex", s.mm, uintptr(lobby), uintptr(i))) == user {
			return true
		}
	}
	return false
}

// SessionInfo reads SteamNetConnectionRealTimeStatus_t. The export is optional.
func (s *winSteam) SessionInfo(peer uint64) (SessionStats, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	const name = "SteamAPI_ISteamNetworkingMessages_GetSessionConnectionInfo"
	if s.procs[name] == nil && s.live {
		if pr, err := s.dll.FindProc(name); err == nil {
			s.procs[name] = pr
		}
	}
	id := s.identity(peer)
	buf := make([]byte, 256)
	state := int(int32(s.call(name, s.netMsg, uintptr(unsafe.Pointer(&id[0])), 0, uintptr(unsafe.Pointer(&buf[0])))))
	runtime.KeepAlive(id)
	if state == 0 {
		return SessionStats{}, false
	}
	i32 := func(at int) int { return int(int32(binary.LittleEndian.Uint32(buf[at:]))) }
	f32 := func(at int) float32 { return math.Float32frombits(binary.LittleEndian.Uint32(buf[at:])) }
	quality := -1
	if q := min(f32(8), f32(12)); q >= 0 {
		quality = int(q * 100)
	}
	return SessionStats{State: state, PingMS: i32(4), Quality: quality, PendingUnreliable: i32(36), PendingReliable: i32(40)}, true
}

// identity must be called with the lock held. Steam only reads the buffer.
func (s *winSteam) identity(peer uint64) []byte {
	if id, ok := s.ids[peer]; ok {
		return id
	}
	if len(s.ids) > 64 {
		clear(s.ids)
	}
	buf := make([]byte, 256)
	s.call("SteamAPI_SteamNetworkingIdentity_Clear", uintptr(unsafe.Pointer(&buf[0])))
	s.call("SteamAPI_SteamNetworkingIdentity_SetSteamID64", uintptr(unsafe.Pointer(&buf[0])), uintptr(peer))
	if s.live {
		s.ids[peer] = buf
	}
	return buf
}

func (s *winSteam) AcceptSession(peer uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.identity(peer)
	r := s.call("SteamAPI_ISteamNetworkingMessages_AcceptSessionWithUser", s.netMsg, uintptr(unsafe.Pointer(&id[0])))
	runtime.KeepAlive(id)
	return r&0xff != 0
}

func (s *winSteam) CloseSession(peer uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.identity(peer)
	r := s.call("SteamAPI_ISteamNetworkingMessages_CloseSessionWithUser", s.netMsg, uintptr(unsafe.Pointer(&id[0])))
	runtime.KeepAlive(id)
	return r&0xff != 0
}

func (s *winSteam) Send(peer uint64, data []byte, ch int, reliable bool) int {
	if len(data) == 0 {
		return 0
	}
	flags := sendUnreliableNoDelay
	if reliable {
		flags = sendReliable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.identity(peer)
	r := int(int32(s.call("SteamAPI_ISteamNetworkingMessages_SendMessageToUser", s.netMsg,
		uintptr(unsafe.Pointer(&id[0])), uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), uintptr(flags), uintptr(ch))))
	runtime.KeepAlive(id)
	runtime.KeepAlive(data)
	return r
}

func (s *winSteam) Receive(ch, max int) []NetMsg {
	if max <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	arr := &s.recv
	max = min(max, len(arr))
	n := int(int32(s.call("SteamAPI_ISteamNetworkingMessages_ReceiveMessagesOnChannel", s.netMsg, uintptr(ch),
		uintptr(unsafe.Pointer(&arr[0])), uintptr(max))))
	if n <= 0 {
		return nil
	}
	out := make([]NetMsg, 0, n)
	for i := 0; i < n; i++ {
		p := arr[i]
		data := *(*uintptr)(unsafe.Pointer(p))
		size := *(*int32)(unsafe.Pointer(p + 8))
		peer := uint64(s.call("SteamAPI_SteamNetworkingIdentity_GetSteamID64", p+16))
		var payload []byte
		if data != 0 && size > 0 {
			payload = make([]byte, size)
			copy(payload, unsafe.Slice((*byte)(unsafe.Pointer(data)), size))
		}
		out = append(out, NetMsg{Peer: peer, Data: payload})
		s.call("SteamAPI_SteamNetworkingMessage_t_Release", p)
	}
	return out
}
