package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// playSession is one hosted or joined world. The last ones are kept on disk, so a report can
// still be taken after the launcher was closed and opened again.
type playSession struct {
	Role  string    `json:"role"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

const (
	sessionsKept = 10
	sessionGap   = 10 * time.Minute // a failed rejoin must not hide the session that broke before it
	logTail      = 600 << 10        // per log file in a report
	repeatLimit  = 30
)

func sessionFile() string { return filepath.Join(settingsDir(), "sessions.json") }

func (a *App) loadSessions() {
	b, err := os.ReadFile(sessionFile())
	if err != nil || json.Unmarshal(b, &a.sessions) != nil {
		a.sessions = nil
		return
	}
	if n := len(a.sessions); n > 0 && a.sessions[n-1].End.IsZero() { // the launcher was killed
		a.sessions[n-1].End = time.Now()
		if st, err := os.Stat(filepath.Join(settingsDir(), "launcher.log")); err == nil {
			a.sessions[n-1].End = st.ModTime()
		}
	}
}

func (a *App) saveSessionsLocked() {
	if len(a.sessions) > sessionsKept {
		a.sessions = a.sessions[len(a.sessions)-sessionsKept:]
	}
	if b, err := json.MarshalIndent(a.sessions, "", "  "); err == nil {
		os.MkdirAll(settingsDir(), 0o755)
		_ = os.WriteFile(sessionFile(), b, 0o644)
	}
}

func (a *App) beginSession(role string) {
	a.mu.Lock()
	a.metricStart = time.Now()
	a.metricAttempt = newDiagnosticID()
	a.metricRun = a.metricAttempt
	a.metricGame = 0
	a.sessions = append(a.sessions, playSession{Role: role, Start: a.metricStart})
	a.saveSessionsLocked()
	direct := a.settings.Direct
	a.mu.Unlock()
	a.logf("[OTURUM] Basladi (%s)", role)
	a.connectionMetric("session_start", 0, 0)
	code := 0
	if direct {
		code = 1
	}
	a.connectionMetric("route_preference", 0, code)
}

func (a *App) endSession(role string) {
	a.mu.Lock()
	n := len(a.sessions)
	open := n > 0 && a.sessions[n-1].Role == role && a.sessions[n-1].End.IsZero()
	if open {
		a.sessions[n-1].End = time.Now()
		a.saveSessionsLocked()
	}
	a.mu.Unlock()
	if open {
		a.logf("[OTURUM] Bitti (%s)", role)
	}
}

// reportWindow covers the last session, plus earlier ones that ended just before it began.
func reportWindow(sessions []playSession, now time.Time) (from, to time.Time, ok bool) {
	i := len(sessions) - 1
	if i < 0 {
		return
	}
	from, to = sessions[i].Start, sessions[i].End
	if to.IsZero() {
		to = now
	}
	for ; i > 0 && from.Sub(sessions[i-1].End) < sessionGap; i-- {
		from = sessions[i-1].Start
	}
	return from, to, true
}

var (
	logClock = regexp.MustCompile(`^(\d\d):(\d\d):(\d\d) - `)
	logKeep  = regexp.MustCompile(`(?i)\[COOP|SCRIPT ERROR|EXCEPTION|^\S+ - - |dumping|commit size|working set|available size|savegame failed|starting map|creating game|launching game|exiting game|closing log|connect|timed out|timeout|lua error|lua:`)
	logDrop  = regexp.MustCompile(`(?i)set_pass|password|token|secret|WARNING: Duplicate`)
	logNoisy = regexp.MustCompile(`SCRIPT ERROR|^\S+ - - `)
	digits   = regexp.MustCompile(`\d+`)

	maskIP    = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b`)
	maskSteam = regexp.MustCompile(`\b7656\d{13}\b`)
	maskUID   = regexp.MustCompile(`(?i)\buid[ =:_]*\d+`)
	maskHome  = regexp.MustCompile(`(?i)[A-Z]:\\Users\\[^\\"\r\n]+`)
	// Where the servers write who somebody is. Since v46 this is the name of his character, not that of his account.
	findNames = []*regexp.Regexp{
		regexp.MustCompile(`KATILDI: .*?\bad=(.+?), uid[ =]`),
		regexp.MustCompile(`\[COOP\]   -> #\d+ (.+?) \[ip=`),
		regexp.MustCompile(`oyuncu #\d+ \((.+?), uid=`),
		regexp.MustCompile(`player[_ ]no=\d+ \((.+?)\)`),
		regexp.MustCompile(`KARAKTER: .*?\) ad=(.+?) gecerli=`),
		regexp.MustCompile(`Oyuncu dogdu: #\d+ \((.+?)\) taraf=`),
		regexp.MustCompile(`ARENA DUELLO: (.+?) - (.+?) silah=`),
		regexp.MustCompile(`KICK[_ ]LISTE[_ ]ZAMAN[_ ]ASIMI: (.+?) \(uid=`),
	}
)

// masker replaces everything that identifies a person. The same player keeps the same label.
type masker struct {
	root  string
	names []string
	steam map[string]string
}

func (m *masker) addName(name string) {
	name = strings.TrimSpace(name)
	for _, known := range m.names {
		if known == name {
			return
		}
	}
	if len([]rune(name)) >= 2 {
		m.names = append(m.names, name)
	}
}

func (m *masker) learn(data []byte) {
	for _, form := range findNames {
		for _, found := range form.FindAllSubmatch(data, -1) {
			for _, name := range found[1:] {
				m.addName(string(name))
			}
		}
	}
}

func replaceWord(s, word, with string) string {
	var out strings.Builder
	letter := func(b byte) bool {
		return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= 0x80
	}
	for {
		i := strings.Index(s, word)
		if i < 0 {
			out.WriteString(s)
			return out.String()
		}
		end := i + len(word)
		out.WriteString(s[:i])
		if i > 0 && letter(s[i-1]) && letter(word[0]) || end < len(s) && letter(s[end]) && letter(word[len(word)-1]) {
			out.WriteString(word)
		} else {
			out.WriteString(with)
		}
		s = s[end:]
	}
}

func (m *masker) clean(line string) string {
	order := make([]int, len(m.names))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool { return len(m.names[order[a]]) > len(m.names[order[b]]) })
	for _, i := range order {
		line = replaceWord(line, m.names[i], fmt.Sprintf("Oyuncu%d", i+1))
	}
	line = maskSteam.ReplaceAllStringFunc(line, func(id string) string {
		if m.steam == nil {
			m.steam = map[string]string{}
		}
		if m.steam[id] == "" {
			m.steam[id] = fmt.Sprintf("Steam%d", len(m.steam)+1)
		}
		return m.steam[id]
	})
	line = maskIP.ReplaceAllStringFunc(line, func(ip string) string {
		if ip == "127.0.0.1" || ip == "1.1.5.8" {
			return ip
		}
		return "IP"
	})
	line = maskUID.ReplaceAllString(line, "uid=gizli")
	if m.root != "" {
		line = strings.ReplaceAll(line, m.root, "<Warband>")
	}
	return maskHome.ReplaceAllString(line, "<kullanici>")
}

// sessionLines keeps the useful lines of a WSE2 log that fall into the window. The log has no
// dates: its last line was written at the file's modification time.
func sessionLines(in io.Reader, modified, from, to time.Time) []string {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	var out []string
	repeats := map[string]int{}
	inside := false
	y, mo, d := modified.Date()
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r ")
		if c := logClock.FindStringSubmatch(line); c != nil {
			var h, mi, s int
			fmt.Sscan(c[1], &h)
			fmt.Sscan(c[2], &mi)
			fmt.Sscan(c[3], &s)
			at := time.Date(y, mo, d, h, mi, s, 0, modified.Location())
			if at.After(modified.Add(time.Hour)) {
				at = at.AddDate(0, 0, -1)
			}
			inside = !at.Before(from) && !at.After(to)
		}
		if !inside || !logKeep.MatchString(line) || logDrop.MatchString(line) {
			continue
		}
		if logNoisy.MatchString(line) {
			key := digits.ReplaceAllString(line, "#")
			if repeats[key]++; repeats[key] > repeatLimit {
				continue
			}
		}
		out = append(out, line)
	}
	skipped := 0
	for _, n := range repeats {
		skipped += max(0, n-repeatLimit)
	}
	if skipped > 0 {
		out = append(out, fmt.Sprintf("(%d tekrarlanan hata satiri atlandi)", skipped))
	}
	return out
}

// launcherLines reads launcher.log, whose lines carry the full date.
func launcherLines(in io.Reader, from, to time.Time) []string {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	var out []string
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r ")
		if len(line) < 21 || line[0] != '[' {
			continue
		}
		at, err := time.ParseInLocation(time.DateTime, line[1:20], from.Location())
		if err == nil && !at.Before(from) && !at.After(to) && !logDrop.MatchString(line) {
			out = append(out, line)
		}
	}
	return out
}

func writeLines(out io.Writer, m *masker, lines []string) {
	if len(lines) == 0 {
		fmt.Fprintln(out, "bu zaman araliginda kayit yok")
		return
	}
	size := 0
	first := len(lines)
	for first > 0 && size < logTail {
		first--
		size += len(lines[first]) + 1
	}
	if first > 0 {
		fmt.Fprintf(out, "(ilk %d satir sigmadi, son kisim asagida)\n", first)
	}
	for _, line := range lines[first:] {
		if clean, ok := connectionLine(line); ok {
			fmt.Fprintln(out, clean)
		} else if !strings.Contains(line, "[COOP-LINK]") && !strings.Contains(line, "[COOP-CONN]") && !strings.Contains(line, "[COOP-ROUTE]") && !strings.Contains(line, "[COOP-OBS]") {
			fmt.Fprintln(out, m.clean(line))
		}
	}
}

const (
	oldLogDir      = "eski_coopx"
	oldLogSessions = 10
)

// WSE2 opens the configured log directly. A fresh install has no earlier log to archive.
func prepareServerLogs(root string) error {
	dir := filepath.Join(root, "Logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	probe, err := os.CreateTemp(dir, ".coopx-write-*")
	if err != nil {
		return err
	}
	if err := probe.Close(); err != nil {
		os.Remove(probe.Name())
		return err
	}
	return os.Remove(probe.Name())
}

// archiveLogs moves the logs of the last room out of the way: a starting server overwrites its own log.
// The time of the last line names the copy. The files of the last oldLogSessions rooms are kept.
func archiveLogs(root string, now time.Time, log func(string), names ...string) {
	dir := filepath.Join(root, "Logs", oldLogDir)
	for _, name := range names {
		path := filepath.Join(root, "Logs", name)
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
			continue
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			log("[GUNLUK] eski klasoru acilamadi: " + err.Error())
			return
		}
		stamp := st.ModTime()
		if stamp.After(now) {
			stamp = now
		}
		target := filepath.Join(dir, stamp.Format("2006-01-02_15.04.05")+"_"+name)
		if err := os.Rename(path, target); err != nil {
			log("[GUNLUK] " + name + " tasinamadi: " + err.Error())
		}
	}
	kinds := []string{campaignLogFile}
	for slot := 0; slot < battleSlots; slot++ {
		kinds = append(kinds, battleLogFile(slot))
	}
	for _, kind := range kinds {
		old, _ := filepath.Glob(filepath.Join(dir, "????-??-??_??.??.??_"+kind))
		sort.Strings(old)
		for len(old) > oldLogSessions {
			os.Remove(old[0])
			old = old[1:]
		}
	}
}

// WSE2 writes one numeric measurement file per campaign/worker process.
func writeRuntimeMeasurements(out io.Writer, root string, host bool, from, to time.Time) {
	if root == "" {
		return
	}
	directory := filepath.Join(root, "WSE", modName)
	patterns := []string{"coop_metrics_client.log"}
	if host {
		patterns = append(patterns, "coop_metrics_campaign_*.log", "coop_metrics_worker_*.log")
	}
	for _, pattern := range patterns {
		paths, _ := filepath.Glob(filepath.Join(directory, pattern))
		for i, path := range paths {
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() || info.ModTime().Before(from) {
				continue
			}
			file, err := os.Open(path)
			if err != nil {
				continue
			}
			lines := launcherLines(file, from, to)
			file.Close()
			if len(lines) == 0 {
				continue
			}
			kind := "client"
			if strings.Contains(pattern, "campaign") {
				kind = "campaign"
			} else if strings.Contains(pattern, "worker") {
				kind = "worker"
			}
			fmt.Fprintf(out, "\n== %s metrics %d ==\n", kind, i+1)
			writeMeasurementLines(out, lines)
		}
	}
}

// writeSessionLogs exports the logs of one play session: the launcher, the player's game and,
// for the host, the campaign and scene servers including the copies that crashes leave behind.
func writeMeasurementLines(out io.Writer, lines []string) {
	for _, line := range lines {
		if clean, ok := connectionLine(line); ok {
			fmt.Fprintln(out, clean)
		} else if f := diagnosticPatterns[0].FindStringSubmatch(line); f != nil {
			fmt.Fprintf(out, "[COOP-PERF] stage=%s slot=%s bid=%s gen=%s t_ms=%s\n", f[1], f[2], f[3], f[4], f[5])
		}
	}
}

func writeSessionLogs(out io.Writer, root, persona string, host, metricsOnly bool, from, to time.Time) {
	from = from.Truncate(time.Second).Add(-5 * time.Second)
	to = to.Add(90 * time.Second) // a closing server still writes its last lines
	type source struct {
		name     string
		modified time.Time
		data     []byte
	}
	m := &masker{root: root}
	var logs []source
	seen := map[[32]byte]bool{}
	patterns := []string{filepath.Join(root, clientLogFile), filepath.Join(root, "Logs", clientLogGlob)}
	if host {
		patterns = append(patterns, filepath.Join(root, "Logs", campaignLogPrefix+"*"), filepath.Join(root, "Logs", battleLogPrefix+"*"),
			filepath.Join(root, "Logs", oldLogDir, "*.log"))
	}
	for _, pattern := range patterns {
		if root == "" {
			break
		}
		paths, _ := filepath.Glob(pattern)
		// WSE2 copies a log when it closes or crashes: keep the copy that names the crash.
		sort.SliceStable(paths, func(i, j int) bool {
			return strings.Contains(paths[i], "_crash") && !strings.Contains(paths[j], "_crash")
		})
		for _, path := range paths {
			st, err := os.Lstat(path)
			if err != nil || !st.Mode().IsRegular() || st.ModTime().Before(from) {
				continue
			}
			data, err := os.ReadFile(path)
			if err != nil {
				if !metricsOnly {
					fmt.Fprintf(out, "\n== %s ==\nokunamadi\n", filepath.Base(path))
				}
				continue
			}
			if sum := sha256.Sum256(data); seen[sum] {
				continue
			} else {
				seen[sum] = true
			}
			if !metricsOnly {
				m.learn(data)
			}
			logs = append(logs, source{filepath.Base(path), st.ModTime(), data})
		}
	}
	m.addName(persona)
	fmt.Fprintln(out, "\n== launcher ==")
	if data, err := os.ReadFile(filepath.Join(settingsDir(), "launcher.log")); err == nil {
		lines := launcherLines(bytes.NewReader(data), from, to)
		if metricsOnly {
			writeMeasurementLines(out, lines)
		} else {
			writeLines(out, m, lines)
		}
	} else {
		fmt.Fprintln(out, "okunamadi")
	}
	writeRuntimeMeasurements(out, root, host, from, to)
	sort.SliceStable(logs, func(i, j int) bool { return logs[i].modified.Before(logs[j].modified) })
	for i, log := range logs {
		lines := sessionLines(bytes.NewReader(log.data), log.modified, from, to)
		if len(lines) == 0 {
			continue // nothing from this session, for example an unused scene server
		}
		if metricsOnly {
			kind := "client"
			if strings.Contains(log.name, campaignLogPrefix) {
				kind = "campaign"
			} else if strings.Contains(log.name, battleLogPrefix) {
				kind = "worker"
			}
			fmt.Fprintf(out, "\n== %s %d ==\n", kind, i+1)
			writeMeasurementLines(out, lines)
		} else {
			fmt.Fprintf(out, "\n== %s (son yazim %s) ==\n", log.name, log.modified.Format(time.DateTime))
			writeLines(out, m, lines)
		}
	}
}

// trimLauncherLog keeps the file from growing forever.
func trimLauncherLog() {
	path := filepath.Join(settingsDir(), "launcher.log")
	if st, err := os.Stat(path); err != nil || st.Size() < 4<<20 {
		return
	}
	if data, err := os.ReadFile(path); err == nil {
		data = data[len(data)-1<<20:]
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			data = data[i+1:]
		}
		_ = os.WriteFile(path, data, 0o644)
	}
}
