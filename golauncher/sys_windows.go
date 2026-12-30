//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

const (
	createNewConsole             = 0x00000010
	createNoWindow               = 0x08000000
	jobObjectExtendedLimitInfo   = 9
	jobObjectLimitKillOnJobClose = 0x00002000
	processSetQuotaAndTerminate  = 0x0100 | 0x0001
)

type jobObjectBasicLimitInfo struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type ioCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobObjectExtendedLimitInformation struct {
	BasicLimitInformation jobObjectBasicLimitInfo
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

var (
	serverJobOnce   sync.Once
	serverJobHandle syscall.Handle
	k32Job          = syscall.NewLazyDLL("kernel32.dll")
	procCreateJob   = k32Job.NewProc("CreateJobObjectW")
	procSetJobInfo  = k32Job.NewProc("SetInformationJobObject")
	procAssignJob   = k32Job.NewProc("AssignProcessToJobObject")
)

func initServerJob() syscall.Handle {
	serverJobOnce.Do(func() {
		h, _, _ := procCreateJob.Call(0, 0)
		if h == 0 {
			return
		}
		var info jobObjectExtendedLimitInformation
		info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
		r, _, _ := procSetJobInfo.Call(h, jobObjectExtendedLimitInfo, uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))
		if r == 0 {
			syscall.CloseHandle(syscall.Handle(h))
			return
		}
		serverJobHandle = syscall.Handle(h)
	})
	return serverJobHandle
}

func assignToServerJob(pid int) {
	jh := initServerJob()
	if jh == 0 || pid <= 0 {
		return
	}
	ph, err := syscall.OpenProcess(processSetQuotaAndTerminate, false, uint32(pid))
	if err != nil {
		return
	}
	defer syscall.CloseHandle(ph)
	procAssignJob.Call(uintptr(jh), uintptr(ph))
}

// startServerProcess: sunucu konsolu gizli, ayri konsolda; Job Object'e bagli (baslatici kapaninca yetim kalmaz)
func startServerProcess(exe string, args []string, dir string) (*exec.Cmd, error) {
	cmd := exec.Command(exe, args...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNewConsole, HideWindow: true}
	if err := cmd.Start(); err != nil {
		return cmd, err
	}
	if cmd.Process != nil {
		assignToServerJob(cmd.Process.Pid)
	}
	return cmd, nil
}

func systemLanguageID() uint16 {
	proc := syscall.NewLazyDLL("kernel32.dll").NewProc("GetUserDefaultUILanguage")
	if proc.Find() != nil {
		return 0
	}
	id, _, _ := proc.Call()
	return uint16(id)
}

func startGameProcess(exe string, args []string, dir string) (*exec.Cmd, error) {
	cmd := exec.Command(exe, args...)
	cmd.Dir = dir
	return cmd, cmd.Start()
}

func hiddenCmd(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow, HideWindow: true}
	return cmd
}

func processRunning(exeName string) bool {
	out, err := hiddenCmd("tasklist", "/FI", "IMAGENAME eq "+exeName, "/FO", "CSV", "/NH").Output()
	if err != nil {
		return false
	}
	return strings.Contains(strings.ToLower(string(out)), strings.ToLower(`"`+exeName+`"`))
}

// openAppWindow: arayuzu Edge'in uygulama penceresinde acar (adres cubugu yok).
// Kendi profil klasoru sayesinde pencere kendi surecidir: kapaninca baslatici da kapanir.
func openAppWindow(url, profileDir string) *exec.Cmd {
	cands := []string{
		filepath.Join(os.Getenv("ProgramFiles(x86)"), `Microsoft\Edge\Application\msedge.exe`),
		filepath.Join(os.Getenv("ProgramFiles"), `Microsoft\Edge\Application\msedge.exe`),
		filepath.Join(os.Getenv("LOCALAPPDATA"), `Microsoft\Edge\Application\msedge.exe`),
		filepath.Join(os.Getenv("ProgramFiles"), `Google\Chrome\Application\chrome.exe`),
		filepath.Join(os.Getenv("ProgramFiles(x86)"), `Google\Chrome\Application\chrome.exe`),
		filepath.Join(os.Getenv("LOCALAPPDATA"), `Google\Chrome\Application\chrome.exe`),
	}
	for _, c := range cands {
		if _, err := os.Stat(c); err == nil {
			cmd := exec.Command(c, "--app="+url, "--user-data-dir="+profileDir, "--window-size=1120,800",
				"--no-first-run", "--no-default-browser-check",
				// The page keeps reporting that it is alive while the game covers it.
				"--disable-background-timer-throttling", "--disable-backgrounding-occluded-windows", "--disable-renderer-backgrounding",
				"--disable-features=Translate,CalculateNativeWinOcclusion,IntensiveWakeUpThrottling")
			if cmd.Start() == nil {
				return cmd
			}
		}
	}
	// Son care: varsayilan tarayici
	hiddenCmd("rundll32", "url.dll,FileProtocolHandler", url).Start()
	return nil
}

func messageBox(title, text string) {
	u32 := syscall.NewLazyDLL("user32.dll")
	t, _ := syscall.UTF16PtrFromString(title)
	m, _ := syscall.UTF16PtrFromString(text)
	u32.NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), 0x10)
}

// documentsDirs: Belgeler klasoru (OneDrive'a tasinmis olabilir)
func documentsDirs() []string {
	out := []string{}
	shell := syscall.NewLazyDLL("shell32.dll")
	ole := syscall.NewLazyDLL("ole32.dll")
	guid := [16]byte{0xD0, 0x9A, 0xD3, 0xFD, 0x8F, 0x23, 0xAF, 0x46, 0xAD, 0xB4, 0x6C, 0x85, 0x48, 0x03, 0x69, 0xC7}
	var p uintptr
	r, _, _ := shell.NewProc("SHGetKnownFolderPath").Call(uintptr(unsafe.Pointer(&guid[0])), 0, 0, uintptr(unsafe.Pointer(&p)))
	if r == 0 && p != 0 {
		out = append(out, syscall.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(p)), 1024)))
		ole.NewProc("CoTaskMemFree").Call(p)
	}
	return append(out, commonDocumentsDirs()...)
}

// steamRoots: Steam kayit defteri + kutuphane klasorleri
func steamRoots() []string {
	out := []string{}
	for _, key := range []string{`HKCU\Software\Valve\Steam`, `HKLM\SOFTWARE\WOW6432Node\Valve\Steam`} {
		b, err := hiddenCmd("reg", "query", key).Output()
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) >= 3 && (strings.EqualFold(f[0], "SteamPath") || strings.EqualFold(f[0], "InstallPath")) {
				out = append(out, filepath.FromSlash(strings.Join(f[2:], " ")))
			}
		}
	}
	return out
}

// ensureDesktopShortcut: masaustunde desktopShortcutName yoksa mevcut calisan baslatici .exe'sine kisayol olusturur
func ensureDesktopShortcut(targetExe string) bool {
	if targetExe == "" {
		return false
	}
	ps := fmt.Sprintf(
		`$d=[Environment]::GetFolderPath('Desktop'); $lnk=Join-Path $d '%s'; `+
			`if(-not (Test-Path $lnk)){ $w=New-Object -ComObject WScript.Shell; $s=$w.CreateShortcut($lnk); `+
			`$s.TargetPath='%s'; $s.WorkingDirectory='%s'; $s.Save(); Write-Output 'CREATED' }`,
		strings.ReplaceAll(desktopShortcutName, "'", "''"),
		strings.ReplaceAll(targetExe, "'", "''"),
		strings.ReplaceAll(filepath.Dir(targetExe), "'", "''"),
	)
	out, err := hiddenCmd("powershell", "-NoProfile", "-Command", ps).Output()
	return err == nil && strings.Contains(string(out), "CREATED")
}

// keepAwake restarts the Windows idle timer. A sleeping host drops every guest.
func keepAwake() {
	k32Job.NewProc("SetThreadExecutionState").Call(1) // ES_SYSTEM_REQUIRED
}

// raisePriority keeps the tunnel responsive while the game and the servers load the CPU.
// Child processes still start with normal priority.
func raisePriority() {
	self, _ := syscall.GetCurrentProcess()
	k32Job.NewProc("SetPriorityClass").Call(uintptr(self), 0x8000) // ABOVE_NORMAL_PRIORITY_CLASS
}

// freeMemoryMB: free physical memory, -1 when Windows does not say.
func freeMemoryMB() int {
	var status struct {
		length, load                                                                    uint32
		totalPhys, availPhys, totalPage, availPage, totalVirtual, availVirtual, availEx uint64
	}
	status.length = uint32(unsafe.Sizeof(status))
	if ok, _, _ := k32Job.NewProc("GlobalMemoryStatusEx").Call(uintptr(unsafe.Pointer(&status))); ok == 0 {
		return -1
	}
	return int(status.availPhys >> 20)
}
