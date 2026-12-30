package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const diagnosticsTail = 256 << 10
const diagnosticLimit = 120

type diagnosticEvent struct {
	at   time.Time
	key  string
	code int
}

func newDiagnosticID() string {
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "unavailable"
	}
	return hex.EncodeToString(id[:])
}

var diagnosticKey = regexp.MustCompile(`^(?:st_|err_|setup_|steam_|client_|campaign_|tunnel_|game_)[a-z_0-9]{1,45}$`)
var diagnosticClock = regexp.MustCompile(`^(?:\[)?(?:[0-9]{4}-[0-9]{2}-[0-9]{2} )?([0-9]{2}:[0-9]{2}:[0-9]{2})(?:\]| -)`)

func (a *App) addDiagnosticLocked(key string, code int) {
	if !diagnosticKey.MatchString(key) {
		return
	}
	if len(a.diagnosticLog) == diagnosticLimit {
		copy(a.diagnosticLog, a.diagnosticLog[1:])
		a.diagnosticLog = a.diagnosticLog[:diagnosticLimit-1]
	}
	a.diagnosticLog = append(a.diagnosticLog, diagnosticEvent{time.Now().UTC(), key, code})
}

func (a *App) recordDiagnostic(key string, code int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.addDiagnosticLocked(key, code)
}

// Export only parsed events. Never include raw lines, URLs, paths, player names,
// addresses, settings, Steam identifiers or arbitrary key/value pairs.
var diagnosticPatterns = []*regexp.Regexp{
	regexp.MustCompile(`\[COOP-PERF\] stage=([0-9]{1,3}) slot=([0-9]{1,2}) bid=([0-9]{1,10}) gen=([0-9]{1,10}) t[ _]ms=([0-9]{1,13})(?:[ \r\n]|$)`),
	regexp.MustCompile(`\[COOP-TRADE\] offer=[0-9]{1,10} source=[0-9]{1,6} target=[0-9]{1,6} result=([0-9]{1,2})(?:[ \r\n]|$)`),
	regexp.MustCompile(`\[YAMA\] (err_wse2_missing|err_wse2_version|err_patch)(?:[ \r\n]|$)`),
	regexp.MustCompile(`\[COOP-PERF\] stage=11 auth_ms=([0-9]{1,10}) tunnel_ms=([0-9]{1,10}) bound_ports=([0-9]{1,2}) required_ports=([0-9]{1,2})(?:[ \r\n]|$)`),
	regexp.MustCompile(`\[COOP-ENTRY\] (welcome[ _]sent|welcome[ _]received|hello[ _]ok|hello[ _]timeout|join[ _]recovered|join[ _]assigning|join[ _]retry|client[ _]entry[ _]timeout)(?:[ \r\n]|$)`),
	regexp.MustCompile(`\[TUNEL-PERF\] (state=[0-9]{1,2} ping=-?[0-9]{1,6} quality=-?[0-9]{1,3} pending=[0-9]{1,10} sent=[0-9]{1,20} rejected=[0-9]{1,20} last_error=-?[0-9]{1,6} large=[0-9]{1,20}(?: kb=[0-9]{1,20} peak_kbs=[0-9]{1,10})?)(?:[ \r\n]|$)`),
	regexp.MustCompile(`\[TUNEL-OYUN\] (down=[0-9]{1,10} down_gap_ms=[0-9]{1,10} up=[0-9]{1,10} up_gap_ms=[0-9]{1,10} jammed=[0-9]{1,10} jam_ms=[0-9]{1,10} events=[0-9]{1,10} most=[0-9]{1,4} first=[0-9a-fx.,-]{1,120})(?:[ \r\n]|$)`),
}

type diagnosticSource struct {
	label string
	path  string
}

func collectDiagnosticEvents(out io.Writer, in io.Reader) {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 1024), diagnosticsTail)
	for scanner.Scan() {
		line := scanner.Text()
		prefix := ""
		if match := diagnosticClock.FindStringSubmatch(line); match != nil {
			prefix = "local=" + match[1] + " "
		}
		if clean, ok := connectionLine(line); ok {
			fmt.Fprintln(out, prefix+clean)
		} else if fields := diagnosticPatterns[0].FindStringSubmatch(line); fields != nil {
			fmt.Fprintf(out, "%sscene stage=%s worker=%s battle=%s generation=%s ms=%s\n",
				prefix, fields[1], fields[2], fields[3], fields[4], fields[5])
		} else if fields := diagnosticPatterns[1].FindStringSubmatch(line); fields != nil {
			fmt.Fprintf(out, "%strade result=%s\n", prefix, fields[1])
		} else if fields := diagnosticPatterns[2].FindStringSubmatch(line); fields != nil {
			fmt.Fprintf(out, "%sclient_setup result=%s\n", prefix, fields[1])
		} else if fields := diagnosticPatterns[3].FindStringSubmatch(line); fields != nil {
			fmt.Fprintf(out, "%stunnel stage=11 auth_ms=%s tunnel_ms=%s bound_ports=%s required_ports=%s\n",
				prefix, fields[1], fields[2], fields[3], fields[4])
		} else if fields := diagnosticPatterns[4].FindStringSubmatch(line); fields != nil {
			fmt.Fprintf(out, "%scampaign_entry event=%s\n", prefix, strings.ReplaceAll(fields[1], " ", "_"))
		} else if fields := diagnosticPatterns[5].FindStringSubmatch(line); fields != nil {
			fmt.Fprintf(out, "%stunnel_link %s\n", prefix, fields[1])
		} else if fields := diagnosticPatterns[6].FindStringSubmatch(line); fields != nil {
			fmt.Fprintf(out, "%sgame_flow %s\n", prefix, fields[1])
		}
	}
}

func writeDiagnosticSource(out io.Writer, source diagnosticSource) {
	fmt.Fprintln(out, "\n"+source.label)
	info, err := os.Lstat(source.path)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(out, "missing")
		return
	}
	if err != nil || !info.Mode().IsRegular() {
		fmt.Fprintln(out, "inaccessible")
		return
	}
	if info.Size() == 0 {
		fmt.Fprintln(out, "empty")
		return
	}
	file, err := os.Open(source.path)
	if err != nil {
		fmt.Fprintln(out, "inaccessible")
		return
	}
	defer file.Close()
	if info.Size() > diagnosticsTail {
		if _, err := file.Seek(info.Size()-diagnosticsTail, io.SeekStart); err != nil {
			fmt.Fprintln(out, "inaccessible")
			return
		}
	}
	var events bytes.Buffer
	collectDiagnosticEvents(&events, io.LimitReader(file, diagnosticsTail))
	if events.Len() == 0 {
		fmt.Fprintln(out, "no recognized events in the recent log")
		return
	}
	fmt.Fprintln(out, "events available")
	_, _ = events.WriteTo(out)
}

func (a *App) serveDiagnostics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	a.mu.Lock()
	from, to, hasSession := reportWindow(a.sessions, time.Now())
	if hasSession && a.diagnosticRole == "" { // the launcher was opened again after the session
		a.diagnosticRole = a.sessions[len(a.sessions)-1].Role
	}
	metricsOnly := r.URL.Query().Get("metrics") == "1"
	name := "warband-coopx-incident.txt"
	if hasSession {
		name = "warband-coopx-rapor-" + a.diagnosticRole + "-" + from.Format("20060102-1504") + ".txt"
	}
	if metricsOnly {
		name = strings.Replace(name, "warband-coopx-", "warband-coopx-metrics-", 1)
	}
	w.Header().Set("Content-Disposition", "attachment; filename="+name)
	role, id, root := a.diagnosticRole, a.diagnosticID, a.root
	recent := append([]diagnosticEvent(nil), a.diagnosticLog...)
	campaign := a.serverCmd != nil && a.serverCmd.alive()
	client := a.gameCmd != nil && a.gameCmd.alive()
	a.mu.Unlock()
	if role == "" {
		role = "not selected"
	}
	fmt.Fprintf(w, "Warband Together Experimental X1 %s\nProtocol: %s\nReport ID: %s\nSession: %s\nReport UTC: %s\nRole: %s\nCampaign running: %t\nGame running: %t\n",
		appVersion, versionTag, newDiagnosticID(), id, time.Now().UTC().Format(time.RFC3339), role, campaign, client)
	fmt.Fprintln(w, "\nCurrent launcher session")
	if len(recent) == 0 {
		fmt.Fprintln(w, "no startup stages recorded")
	}
	for _, event := range recent {
		fmt.Fprintf(w, "%s %s", event.at.Format(time.RFC3339), event.key)
		switch event.key {
		case "steam_lobby_result", "campaign_process_exit", "game_process_exit":
			fmt.Fprintf(w, " code=%d", event.code)
		}
		fmt.Fprintln(w)
	}
	if hasSession {
		persona := ""
		if !metricsOnly && a.steam != nil && a.steam.Ready() {
			persona = a.steam.PersonaName()
		}
		fmt.Fprintf(w, "\nOturum: %s - %s\nOyuncu adlari, IP adresleri, Steam kimlikleri ve kullanici klasoru gizlendi.\n",
			from.Format(time.DateTime), to.Format(time.DateTime))
		writeSessionLogs(w, root, persona, role == "host", metricsOnly, from, to)
		return
	}
	writeDiagnosticSource(w, diagnosticSource{"launcher", filepath.Join(settingsDir(), "launcher.log")})
	if root == "" {
		fmt.Fprintln(w, "\ncampaign, client, scenes: game directory not selected")
		return
	}
	writeDiagnosticSource(w, diagnosticSource{"client", filepath.Join(root, clientLogFile)})
	if role != "host" {
		fmt.Fprintln(w, "\ncampaign and scenes: not applicable to the local role")
		return
	}
	writeDiagnosticSource(w, diagnosticSource{"campaign", filepath.Join(root, "Logs", campaignLogFile)})
	for slot := 0; slot < battleSlots; slot++ {
		name := battleLogFile(slot)
		writeDiagnosticSource(w, diagnosticSource{fmt.Sprintf("scene %d", slot), filepath.Join(root, "Logs", name)})
	}
}
