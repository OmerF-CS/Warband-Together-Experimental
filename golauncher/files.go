package main

// Dosya islemleri: Warband klasorunu bulma, Workshop'tan gelen modulu Modules'e kurma,
// Native kaynaklarini kopyalama, istemci yamasi, ayarlar/dunyalar ve kayit dosyalari.

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const modName = "CoopCampaignX"
const campaignSaveVersion = 6601

const (
	launcherExeName        = "CoopCampaignXLauncher.exe"
	settingsFolderName     = "WarbandCoopCampaignX"
	desktopShortcutName    = "Warband Together Experimental X1.lnk"
	protocolVersion        = 66
	manifestChannel        = "experimental"
	campaignLogFile        = "coopx_campaign_server.log"
	campaignLogPrefix      = "coopx_campaign_server"
	battleLogPrefix        = "coopx_battle_"
	battleServerNamePrefix = "CoopBattleX"
	clientLogFile          = "rgl_coopx_log.txt"
	clientLogGlob          = "rgl_coopx_log_*.txt"
)

type moduleManifest struct {
	Protocol      int               `json:"protocol"`
	Channel       string            `json:"channel"`
	Files         map[string]string `json:"files"`
	Compatibility string            `json:"compatibility_id"`
}

func parseModuleManifest(raw []byte) (moduleManifest, error) {
	var m moduleManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return moduleManifest{}, err
	}
	if m.Protocol != protocolVersion || m.Channel != manifestChannel {
		return moduleManifest{}, fmt.Errorf("unexpected module manifest")
	}
	return m, nil
}

func battleLogFile(slot int) string {
	return fmt.Sprintf("%s%d.log", battleLogPrefix, slot)
}

func battleServerName(slot int) string {
	return fmt.Sprintf("%s%d", battleServerNamePrefix, slot)
}

// Compiled data and scripts used by the campaign save layout and checkpoint logic.
// Common compiled gameplay data and server IPC. Local language and user config are excluded.
var campaignModuleFiles = []string{
	"actions.txt", "conversation.txt", "dialog_states.txt", "factions.txt", "game_variables.txt",
	"info_pages.txt", "item_kinds1.txt", "map_icons.txt", "map.txt", "menus.txt", "meshes.txt",
	"mission_templates.txt", "music.txt", "particle_systems.txt", "parties.txt", "party_templates.txt",
	"postfx.txt", "presentations.txt", "quests.txt", "quick_strings.txt", "scene_props.txt", "scenes.txt",
	"scripts.txt", "simple_triggers.txt", "skills.txt", "skins.txt", "sounds.txt", "strings.txt",
	"tableau_materials.txt", "triggers.txt", "troops.txt", "variables.txt", "module.ini", "module_config.ini",
	"lua/main.lua", "lua/coop/battle_ipc.lua", "lua/coop/text.lua",
}

func requireRegularFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("not a regular file")
	}
	return nil
}

func clientDependency(root string) (filename, failure string) {
	for _, name := range []string{origExe, "steam_api64.dll"} {
		if err := requireRegularFile(filepath.Join(root, name)); err != nil {
			if os.IsNotExist(err) {
				return name, "err_wse2_missing"
			}
			return name, "err_wse2_unreadable"
		}
	}
	return "", ""
}

func prepareLocalNativeMap(root string) error {
	target := filepath.Join(root, "Modules", modName, "map.txt")
	if _, err := os.Stat(target); err == nil {
		return nil // Existing installations keep their map. The manifest verifies it before launch.
	} else if !os.IsNotExist(err) {
		return err
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(target), "build-manifest.json"))
	if err != nil {
		return err
	}
	manifest, err := parseModuleManifest(data)
	if err != nil {
		return err
	}
	source := filepath.Join(root, "Modules", "Native", "map.txt")
	if expected := manifest.Files["map.txt"]; expected == "" || fileSHA256(source) != expected {
		return fmt.Errorf("unexpected Native map digest")
	}
	return copyFile(source, target)
}

func checkModuleDestination(path, boundary string) error {
	for path != boundary {
		if entry, err := os.Lstat(path); err == nil && entry.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("linked module destination is unsupported")
		}
		parent := filepath.Dir(path)
		if parent == path {
			return fmt.Errorf("module destination escaped its boundary")
		}
		path = parent
	}
	return nil
}

// ---------------------------------------------------------------- Warband klasoru

// warbandRootProblem returns the missing file/folder name, or "" when p is a valid Warband root.
func warbandRootProblem(p string) string {
	if st, err := os.Stat(filepath.Join(p, "Modules")); err != nil || !st.IsDir() {
		return "Modules"
	}
	if native, err := os.Stat(filepath.Join(p, "Modules", "Native")); err != nil || !native.IsDir() {
		return filepath.Join("Modules", "Native")
	}
	if requireRegularFile(filepath.Join(p, "mb_warband.exe")) != nil {
		return "mb_warband.exe"
	}
	return ""
}

// isWarbandRoot: Warband klasoru (WSE2 kurulu olmasa da tanınır)
func isWarbandRoot(p string) bool {
	return warbandRootProblem(p) == ""
}

// findWarbandRoot: once programin kendi konumundan yukari (Modules\CoopCampaignX\...), sonra
// Steam kutuphaneleri (Workshop klasorunden calisiyorsa).
func findWarbandRoot(exeDir string) string {
	p := exeDir
	for i := 0; i < 5; i++ {
		if isWarbandRoot(p) {
			return p
		}
		np := filepath.Dir(p)
		if np == p {
			break
		}
		p = np
	}
	libs := []string{}
	for _, sr := range steamRoots() {
		libs = append(libs, sr)
		vdf, err := os.ReadFile(filepath.Join(sr, "steamapps", "libraryfolders.vdf"))
		if err == nil {
			re := regexp.MustCompile(`"path"\s+"([^"]+)"`)
			for _, m := range re.FindAllStringSubmatch(string(vdf), -1) {
				libs = append(libs, strings.ReplaceAll(m[1], `\\`, `\`))
			}
		}
	}
	// Workshop klasoru: <kutuphane>\steamapps\workshop\content\48700\<id> -> <kutuphane>
	if i := strings.Index(strings.ToLower(exeDir), `\steamapps\workshop\`); i > 0 {
		libs = append([]string{exeDir[:i]}, libs...)
	}
	libs = append(libs, `C:\Program Files (x86)\Steam`, `C:\Program Files\Steam`)
	return findWarbandInLibraries(libs)
}

func findWarbandInLibraries(libs []string) string {
	manifestDir := regexp.MustCompile(`(?i)"installdir"\s+"([^"]+)"`)
	fallback := ""
	for _, l := range libs {
		dir := "MountBlade Warband"
		if data, err := os.ReadFile(filepath.Join(l, "steamapps", "appmanifest_48700.acf")); err == nil {
			if m := manifestDir.FindSubmatch(data); len(m) == 2 && !strings.ContainsAny(string(m[1]), `\/:`) && m[1][0] != '.' {
				dir = string(m[1])
			}
		}
		c := filepath.Join(l, "steamapps", "common", dir)
		if isWarbandRoot(c) {
			if _, failure := clientDependency(c); failure == "" {
				return c
			}
			if fallback == "" {
				fallback = c
			}
		}
	}
	return fallback
}

// ---------------------------------------------------------------- modul kurulumu

var installSkip = map[string]bool{"launcher_settings.json": true}

var serverTemplateFiles = map[string]bool{
	"server_config.ini": true, "campaign.txt": true,
	"battle_config_0.ini": true, "battle_0.txt": true,
}

func fileSHA256(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// syncModule: program Modules\CoopCampaignX disinda (Workshop klasorunde) calisiyorsa
// modulu oraya kopyalar. SHA-256 ile icerik degisikligini yakalar (Workshop eski timestamp biraksa da gunceller).
func syncModule(srcDir, dstDir string, log func(string)) (int, error) {
	return syncModuleFiles(srcDir, dstDir, nil, log)
}

// incompleteDownload: a file of the package is missing or damaged, so the installed mod is left as it is.
type incompleteDownload struct{ file string }

func (e *incompleteDownload) Error() string { return "Workshop file failed integrity check: " + e.file }

func syncWorkshopModule(srcDir, dstDir string, log func(string)) (int, error) {
	raw, err := os.ReadFile(filepath.Join(srcDir, "build-manifest.json"))
	if err != nil {
		return 0, err
	}
	manifest, err := parseModuleManifest(raw)
	if err != nil || len(manifest.Files) > 96 {
		return 0, fmt.Errorf("unexpected Workshop manifest")
	}
	for _, name := range campaignModuleFiles {
		if manifest.Files[name] == "" {
			return 0, fmt.Errorf("missing required module file")
		}
	}
	allowed := map[string]bool{"build-manifest.json": true}
	for name, hash := range manifest.Files {
		if !validWorkshopPath(name) || len(hash) != 64 {
			return 0, fmt.Errorf("unexpected Workshop file entry")
		}
		if name == "map.txt" {
			continue // Restored from the player's Native installation.
		}
		path := filepath.Join(srcDir, filepath.FromSlash(name))
		ok := false
		for attempt := 0; attempt < 3; attempt++ {
			info, err := os.Lstat(path)
			if err == nil && info.Mode().IsRegular() && fileSHA256(path) == hash {
				ok = true
				break
			}
			if attempt < 2 {
				time.Sleep(400 * time.Millisecond)
			}
		}
		if !ok {
			return 0, &incompleteDownload{name}
		}
		allowed[name] = true
	}
	return syncModuleFiles(srcDir, dstDir, allowed, log)
}

// gameLanguages: what the game itself can speak. Codes are the folder names of Native; Russian comes from WSE2 and from us.
var gameLanguages = []string{"tr", "en", "cns", "pl", "de", "fr", "es", "ru"}

// ownTexts is read after the files of Native: one file for each language but Turkish, which has three of its own.
const ownTexts = "z_coop.csv"

// The launcher also offers Portuguese. WSE2 uses English assets for that selection.
func gameLanguage(lang string) string {
	if slices.Contains(gameLanguages, lang) {
		return lang
	}
	return "en"
}

// setGameLanguage writes the file from which WSE2 (game and servers) takes the language at its start.
// Called when the player picks a language here and before the servers or the game start. False: nothing to change.
func setGameLanguage(lang string) (bool, error) {
	lang = gameLanguage(lang)
	dir := filepath.Join(filepath.Dir(settingsDir()), "Mount&Blade Warband WSE2")
	path := filepath.Join(dir, "language.txt")
	if old, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(old)) == lang {
		return false, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	return true, writeFileAtomic(path, []byte(lang))
}

func validWorkshopPath(name string) bool {
	if lang, ok := strings.CutSuffix(strings.TrimPrefix(name, "languages/"), "/"+ownTexts); ok && strings.HasPrefix(name, "languages/") {
		return slices.Contains(gameLanguages, lang)
	}
	switch name {
	case "module.ini", "module_config.ini", launcherExeName,
		"client/rgl_config.ini", "languages/tr/game_menus.csv", "languages/tr/quick_strings.csv", "languages/tr/strings.csv",
		"lua/main.lua", "lua/coop/battle_ipc.lua", "lua/coop/text.lua", "server/campaign.txt", "server/server_config.ini",
		"server/battle_0.txt", "server/battle_1.txt", "server/battle_config_0.ini", "server/battle_config_1.ini",
		"server/migrations/001_v17_fsm_txlog.sql",
		"Resource/coop_chess.brf", "Resource/coop_social.brf", "Resource/coop_ui.brf", // v44: sitting, eating, dancing; v57: the picture between map and scene
		"Sounds/coop_clap.ogg", // v46
		"actions.txt", "conversation.txt", "dialog_states.txt", "factions.txt", "game_variables.txt",
		"info_pages.txt", "item_kinds1.txt", "map_icons.txt", "map.txt", "menus.txt", "meshes.txt",
		"mission_templates.txt", "music.txt", "particle_systems.txt", "parties.txt", "party_templates.txt",
		"postfx.txt", "presentations.txt", "quests.txt", "quick_strings.txt", "scene_props.txt", "scenes.txt",
		"scripts.txt", "simple_triggers.txt", "skills.txt", "skins.txt", "sounds.txt", "strings.txt",
		"tableau_materials.txt", "triggers.txt", "troops.txt", "variables.txt":
		return true
	}
	return false
}

func syncModuleFiles(srcDir, dstDir string, allowed map[string]bool, log func(string)) (int, error) {
	if sameDir(srcDir, dstDir) {
		return 0, nil
	}
	n := 0
	err := filepath.Walk(srcDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(srcDir, path)
		if rel == "." {
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("linked module input is unsupported")
		}
		if info.IsDir() {
			return nil // Checked destinations are created only for files being copied.
		}
		if allowed != nil && !allowed[filepath.ToSlash(rel)] {
			return nil
		}
		low := strings.ToLower(info.Name())
		if installSkip[low] || strings.HasSuffix(low, ".exe") || strings.HasSuffix(low, ".log") {
			return nil
		}
		dst := filepath.Join(dstDir, rel)
		if err := checkModuleDestination(dst, filepath.Dir(dstDir)); err != nil {
			return err
		}
		if strings.HasPrefix(strings.ToLower(rel), "server"+string(filepath.Separator)) && !serverTemplateFiles[low] {
			if _, e := os.Stat(dst); e == nil {
				return nil // kullanicinin ozel sunucu dosyalarini ezme; 4 temel sablonu guncelle
			}
		}
		if filepath.ToSlash(strings.ToLower(rel)) == "server/server_config.ini" {
			fresh, e := os.ReadFile(path)
			if e != nil {
				return e
			}
			if old, e := os.ReadFile(dst); e == nil {
				kept := keepCoopSettings(string(fresh), string(old))
				if kept == string(old) {
					return nil
				}
				if kept != string(fresh) {
					if e := os.WriteFile(dst, []byte(kept), 0o644); e != nil {
						return e
					}
					n++
					return nil
				}
			}
		}
		if di, e := os.Stat(dst); e == nil && di.Size() == info.Size() && fileSHA256(path) == fileSHA256(dst) {
			return nil
		}
		if e := copyFile(path, dst); e != nil {
			return e
		}
		n++
		return nil
	})
	if n > 0 {
		log(fmt.Sprintf("[KURULUM] %d dosya Modules\\%s klasorune guncellendi.", n, modName))
	}
	return n, err
}

var coopSetting = regexp.MustCompile(`(?m)^[ \t]*([A-Za-z_]+)[ \t]*=[ \t]*(-?\d+)[ \t]*\r?$`)

// keepCoopSettings returns the new server_config.ini with the numbers the player wrote under [Coop].
func keepCoopSettings(fresh, old string) string {
	i, j := strings.Index(fresh, "[Coop]"), strings.Index(old, "[Coop]")
	if i < 0 || j < 0 {
		return fresh
	}
	own := map[string]string{}
	for _, m := range coopSetting.FindAllStringSubmatch(old[j:], -1) {
		own[m[1]] = m[2]
	}
	// The default was 150 before v34. Nobody chose that number, so the new default replaces it.
	if own["battle_size"] == "150" && !strings.Contains(old, "varsayilan 200") {
		delete(own, "battle_size")
	}
	return fresh[:i] + coopSetting.ReplaceAllStringFunc(fresh[i:], func(line string) string {
		m := coopSetting.FindStringSubmatch(line)
		if v, ok := own[m[1]]; ok && v != m[2] {
			end := ""
			if strings.HasSuffix(line, "\r") {
				end = "\r"
			}
			return m[1] + "=" + v + end
		}
		return line
	})
}

// Turkish suffixes such as {.e} or {'nin}. Some game builds print them as UNRECOGNIZED TOKEN.
var suffixToken = regexp.MustCompile(`['’]?\{[.'’]([^\s{}/?:]*)\}`)

func cleanSuffixTokens(s string) string {
	return suffixToken.ReplaceAllStringFunc(s, func(m string) string {
		if word := suffixToken.FindStringSubmatch(m)[1]; word != "" {
			return "'" + word
		}
		return ""
	})
}

// cleanTurkishTexts writes clean copies of such lines into the module's own Turkish files, which the game
// reads last. The files of the game and of Native are only read.
func cleanTurkishTexts(root string, log func(string)) {
	own := filepath.Join(root, "Modules", modName, "languages", "tr")
	lines, files := 0, map[string]bool{}
	sources := []string{filepath.Join(root, "Modules", "Native", "languages", "tr"), filepath.Join(root, "languages", "tr")}
	for _, dir := range append([]string{own}, sources...) {
		found, _ := filepath.Glob(filepath.Join(dir, "*.csv"))
		for _, path := range found {
			files[strings.ToLower(filepath.Base(path))] = true
		}
	}
	for name := range files {
		target := filepath.Join(own, name)
		raw, err := os.ReadFile(target)
		if err != nil && !os.IsNotExist(err) {
			continue
		}
		text := strings.TrimPrefix(string(raw), "\ufeff")
		if !utf8.ValidString(text) {
			continue
		}
		clean := cleanSuffixTokens(text)
		have := map[string]bool{}
		for _, line := range strings.Split(clean, "\n") {
			if key, _, ok := strings.Cut(line, "|"); ok {
				have[key] = true
			}
		}
		for _, dir := range sources {
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil || !utf8.Valid(data) {
				continue
			}
			for _, line := range strings.Split(strings.TrimPrefix(string(data), "\ufeff"), "\n") {
				line = strings.TrimRight(line, "\r")
				key, _, ok := strings.Cut(line, "|")
				if !ok || have[key] {
					continue
				}
				fixed := cleanSuffixTokens(line)
				if fixed == line {
					continue
				}
				have[key] = true
				if clean != "" && !strings.HasSuffix(clean, "\n") {
					clean += "\r\n"
				}
				clean += fixed + "\r\n"
				lines++
			}
		}
		if clean == text {
			continue
		}
		if err := os.MkdirAll(own, 0o755); err != nil {
			return
		}
		if err := writeFileAtomic(target, []byte(clean)); err != nil {
			log(fmt.Sprintf("[KURULUM] %s temizlenemedi: %v", name, err))
		}
	}
	if lines > 0 {
		log(fmt.Sprintf("[KURULUM] Turkce metinlerde %d satirin ekleri duzeltildi.", lines))
	}
}

func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// copyNativeResources: Data, languages, Textures... altindaki eksik dosyalari dosya bazli Native'den tamamlar
func copyNativeResources(root string, log func(string)) {
	modDir := filepath.Join(root, "Modules", modName)
	for _, d := range []string{"Data", "languages", "Music", "Resource", "SceneObj", "Sounds", "Textures"} {
		dst := filepath.Join(modDir, d)
		src := filepath.Join(root, "Modules", "Native", d)
		if _, e := os.Stat(src); e != nil {
			continue
		}
		added := copyMissingTree(src, dst)
		if added > 0 {
			log(fmt.Sprintf("[KURULUM] Native %s icinden %d eksik dosya tamamlandi.", d, added))
		}
	}
}

func copyMissingTree(src, dst string) int {
	added := 0
	filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if _, e := os.Stat(target); e == nil {
			return nil // mevcut CoopCampaignX dosyasini ezme
		}
		if copyFile(path, target) == nil {
			added++
		}
		return nil
	})
	return added
}

// ensureClientConfig: client/rgl_config.ini yoksa olusturur; varsa grafik ayarlarini bozmadan [Network] satirlarini garantiler
func ensureClientConfig(root string, log func(string)) {
	cfgPath := filepath.Join(root, "Modules", modName, "client", "rgl_config.ini")
	os.MkdirAll(filepath.Dir(cfgPath), 0o755)
	required := [][2]string{
		{"bBreakWarbandCompatibility", "true"},
		{"bHasMultiplayerCampaign", "true"},
		{"iNumPlayersLimit", "250"},
	}
	b, err := os.ReadFile(cfgPath)
	if err != nil {
		var sb strings.Builder
		sb.WriteString("[Log]\r\n")
		sb.WriteString("sLogPath=" + clientLogFile + "\r\n\r\n")
		sb.WriteString("[Network]\r\n")
		for _, kv := range required {
			sb.WriteString(kv[0] + "=" + kv[1] + "\r\n")
		}
		if os.WriteFile(cfgPath, []byte(sb.String()), 0o644) == nil {
			log("[KURULUM] client\\rgl_config.ini varsayilan ag ayarlariyla olusturuldu.")
		}
		return
	}
	t := string(b)
	orig := t
	for _, kv := range required {
		re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(kv[0]) + `=.*$`)
		if re.MatchString(t) {
			t = re.ReplaceAllString(t, kv[0]+"="+kv[1])
		} else if idx := strings.Index(t, "[Network]"); idx >= 0 {
			eol := strings.Index(t[idx:], "\n")
			if eol < 0 {
				t += "\r\n" + kv[0] + "=" + kv[1] + "\r\n"
			} else {
				pos := idx + eol + 1
				t = t[:pos] + kv[0] + "=" + kv[1] + "\r\n" + t[pos:]
			}
		} else {
			t = strings.TrimRight(t, "\r\n") + "\r\n[Network]\r\n" + kv[0] + "=" + kv[1] + "\r\n"
		}
	}
	logRe := regexp.MustCompile(`(?m)^sLogPath=[^\r\n]*`)
	if logRe.MatchString(t) {
		t = logRe.ReplaceAllString(t, "sLogPath="+clientLogFile)
	} else if idx := strings.Index(t, "[Log]"); idx >= 0 {
		eol := strings.Index(t[idx:], "\n")
		if eol < 0 {
			t += "\r\nsLogPath=" + clientLogFile + "\r\n"
		} else {
			pos := idx + eol + 1
			t = t[:pos] + "sLogPath=" + clientLogFile + "\r\n" + t[pos:]
		}
	} else {
		t = strings.TrimRight(t, "\r\n") + "\r\n[Log]\r\nsLogPath=" + clientLogFile + "\r\n"
	}
	if t != orig {
		_ = os.WriteFile(cfgPath, []byte(t), 0o644)
		log("[KURULUM] client\\rgl_config.ini zorunlu [Network] ve [Log] satirlari dogrulandi.")
	}
}

func sameDir(a, b string) bool {
	aa, _ := filepath.Abs(a)
	bb, _ := filepath.Abs(b)
	return strings.EqualFold(filepath.Clean(aa), filepath.Clean(bb))
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	os.MkdirAll(filepath.Dir(dst), 0o755)
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err = io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	out.Close()
	os.Remove(dst)
	return os.Rename(tmp, dst)
}

func copyTree(src, dst string) {
	filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(src, path)
		if info.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		copyFile(path, filepath.Join(dst, rel))
		return nil
	})
}

// ---------------------------------------------------------------- istemci yamasi

const (
	origSHA    = "deee000a11e534acbc8d768896b3dbb8df14041759568c51b14f8317748bfeda"
	patchedSHA = "78b59e1eb584a36886b02a182f426e62d9dc34437d226d6307de84f792c12d70"
	clientExe  = "mb_warband_wse2_x64_coopx.exe"
	origExe    = "mb_warband_wse2_x64.exe"
	serverExe  = "mb_warband_wse2_dedicated_campaign_x64.exe"
	battleExe  = "mb_warband_wse2_dedicated_x64.exe"

	patchedServerExe = "mb_warband_wse2_dedicated_campaign_x64_coopx.exe"
	serverOrigSHA    = "fb06a2a39de838f699f30236194d62d313f3803dfc23439b319d470cec505000"
	serverPatchedSHA = "113f671aaeddb03691ea09bdd8797c9c02c6144434e6b69da407eb39636acf4d"
	serverLeaveSHA   = "6501e03567a6f83a6c88aa8edff4ceb2af4b11f31eed1f3da8ae5f28b60951b3" // serverLeavePatches, v56
	serverSaveSHA    = "dc8fc99b3e229ed277f8b4c1d1eef828c521eaf9d238cfe823a23f84a3f14628" // serverSavePatches, v31
	serverPaceSHA    = "64b766bd0b7ada7789384c7a8b24190f7cdd515bd20b62ccb858ac9c4a22504f" // serverPacePatches, v31
	patchedBattleExe = "mb_warband_wse2_dedicated_x64_coopx.exe"
	battleOrigSHA    = "ae9bcf66b39e1f22c322f16ab365608da0def5fb1bca29cb8fc0ba116fb2faa3"
	battlePatchedSHA = "7b12ff2519bdca06da5b71235dec4b84d690f3312cae9aa027ad1bad77027fbc"
	serverCrashSHA   = "57bf6c11305444fe0c2fa688fbd41ee844b4c360e08925ec770523be12b57b20" // serverCrashPatches alone
)

type patch struct {
	off      int
	old, new string
}

var serverCrashPatches = []patch{
	{0x220, "29a32c00", "00a42c00"},       // .text now covers the added code
	{0x85a55, "e8c6f4ffff", "e8d64c2400"}, // relation check of a party joining a battle
	// If the other side is gone, answer -1 (hostile: do not join). Otherwise the original check.
	{0x2ca730, "00000000000000000000000000000000000000000000000000000000000000000000000000000000000000", "515241504883ec20e83371dbff4883c42041585a5984c07405e9d2a7dbfff30f100501000000c3000080bf"},
}

// When reliable data piled up, the server sent one packet every 0.1 s whatever the ping was: it divided
// where it had to multiply. Skipping that branch keeps the normal pace.
var serverPacePatches = append(append([]patch{}, serverCrashPatches...), patch{0xC599C, "74", "eb"})

// The scene servers have the same mistake. In a battle the list of men, blows and arrows piles up for whoever plays
// over the internet, and everything, the movements as well, reached him ten times a second instead of thirty.
var battlePatches = []patch{{0xF87EC, "74", "eb"}}

// battleServerExe returns the scene server to start. The original file is never changed.
func battleServerExe(root string) (name, problem string) {
	b := wseOf(root)
	if problem = buildPatched(filepath.Join(root, battleExe), filepath.Join(root, patchedBattleExe), b.battle, b.battleSum, b.battleList); problem != "" {
		return battleExe, problem
	}
	return patchedBattleExe, ""
}

// The server never removes the footprints parties leave on the map: about 1000 per campaign hour, all
// of them in every save. It adds none any more and writes an empty list. Old saves shrink with the next save.
var serverSavePatches = append(append([]patch{}, serverPacePatches...),
	patch{0x80D70, "4c", "c3"}, // add a footprint
	patch{0x80ED0, "40", "c3"}, // the same, second place
	patch{0x7BAE0, "88", "80"}, // save: number of footprints = 0
	patch{0x7BB27, "88", "80"}, // save: skip the footprints
)

// A party can keep the number of a map battle that is over: the end of a battle skips parties that are switched
// off at that moment (22.12.2026: two players after a duel). The number is soon given to a battle of others. Then
// the party stands still for good, and party_leave_cur_battle ended the battle of the others instead of freeing it.
// Now mbParty::leaveBattle ends a battle only for one of its two sides. Everybody else just leaves.
var serverLeavePatches = append(append([]patch{}, serverSavePatches...),
	patch{0xDD543, "e8284ff9ff", "e818d21e00"},
	patch{0x2CA760, "0000000000000000000000000000000000000000000000000000000000000000", "83791001750d8b570c395148740d39514c74088b570ce9558adaffe9f07cdaff"},
)

// v60: sixteen places, more players than that. A place changes hands while its character waits in the savegame, and
// scripts can give experience but never take any. One amount that nothing else uses (coop_xp_wipe in the module)
// now means "back to level 1 without experience". Every other negative amount still counts as 0.
var serverPatches = append(append([]patch{}, serverLeavePatches...),
	patch{0x8504E, "4533c0eb10", "e92d572400"},
	patch{0x2CA780, "000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000", "4181f8dcdf19ff75224969fc280a00004803b9003e0100c7878401000000000000c78798010000010000004533c0e9b0a8dbff"},
	// v61: the time of the map (time_multiplier in module.ini) times register 127, if that is 1, 2 or 3. Everything on
	// the map keeps step: parties, days, wages. Scripts set the register on both sides (module_coop_v61.py).
	patch{0x7f72f, "f30f100509e92d00", "e88cb024000f1f00"},
	patch{0x2ca7c0, "0000000000000000000000000000000000000000000000000000000000000000", "f30f1005783809008b055a0b0a00ffc883f802770affc0f30f2ad0f30f59c2c3"},
)

var patches = []patch{
	{0x250, "05", "80"}, // .text covers the added code
	{0x106e3b, "44883db5925700", "90909090909090"},
	{0x106e8d, "04", "06"},
	{0x18a0c2, "0f86c9030000", "909090909090"},
	{0x18a0cf, "0f84bc030000", "909090909090"},
	{0x18a0dc, "74", "eb"},
	{0x18a150, "833d", "eb18"},
	{0x18a26e, "0f8553010000", "909090909090"},
	{0x18b304, "8bc8c1f904", "e9079a3800"},
	{0x514d10, "000000000000000000000000000000000000", "85c00f882067c7ff8bc8c1f904e9e765c7ff"},
	// An arrow in the shield of a man who has just been taken off the field: his model is gone and the game
	// crashed (22.12.2026, mbAgent::attachMissileToShield). The engine checks this for arrows in the body only.
	{0x62ef6, "83b97c0a0000000f8c86010000", "e9271e4b009090909090909090"},
	{0x514d22, "0000000000000000000000000000000000000000000000000000000000000000", "4883b9b00a0000000f8459e3b4ff83b97c0a0000000f8c4ce3b4ffe9c1e1b4ff"},
	// A client introduces itself to a server with a "random" number, but every game starts the same row of numbers.
	// The server tells new clients apart by number and IP alone, and in the tunnel everybody is 127.0.0.1. Two players
	// with the same count of connections who went into a scene together were one client to it: nobody got in
	// (22.12.2026, three times). The row now starts from the clock of the processor.
	{0x180d78, "ba71150000", "0f31929090"},
	// v61: the map runs two or three times as fast, see serverPatches. The client moves the parties between two
	// messages of the server by itself and has to use the same pace.
	{0xdbd5c, "f30f1005bc3f5500", "e8ef8f43000f1f00"},
	{0x514d50, "0000000000000000000000000000000000000000000000000000000000000000", "f30f1005c8af11008b05aa691600ffc883f802770affc0f30f2ad0f30f59c2c3"},
}

func sha(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// ensurePatchedClient: oyuncunun kendi WSE2 exe'sinden (bkz. wse2.go) yamali istemciyi uretir.
// Donus: "" basari, aksi halde hata anahtari (err_wse2_missing / err_wse2_version / err_patch)
func ensurePatchedClient(root string) string {
	b := wseOf(root)
	return buildPatched(filepath.Join(root, origExe), filepath.Join(root, clientExe), b.client, b.clientSum, b.clientList)
}

// campaignServerExe returns the campaign server to start. Every crash seen so far was an AI party
// joining a battle whose other side had just left the map: the engine then reads party -1. The
// patched copy makes the party skip that battle. The original file is never changed, and another
// WSE2 build keeps using it.
func campaignServerExe(root string) (name, problem string) {
	b := wseOf(root)
	for _, set := range b.serverSets {
		problem = buildPatched(filepath.Join(root, serverExe), filepath.Join(root, patchedServerExe), b.server, set.sum, set.list)
		if problem != "err_patch" { // the crash must stay away even if a later change does not fit
			break
		}
	}
	if problem != "" {
		return serverExe, problem
	}
	return patchedServerExe, ""
}

func campaignRunning() bool { return processRunning(serverExe) || processRunning(patchedServerExe) }

func buildPatched(src, dst, wantSrc, wantDst string, list []patch) string {
	if b, err := os.ReadFile(dst); err == nil && sha(b) == wantDst {
		return ""
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return "err_wse2_missing"
	}
	if sha(data) != wantSrc {
		return "err_wse2_version"
	}
	for _, p := range list {
		o, _ := hex.DecodeString(p.old)
		n, _ := hex.DecodeString(p.new)
		if p.off+len(o) > len(data) || !bytes.Equal(data[p.off:p.off+len(o)], o) {
			return "err_patch"
		}
		copy(data[p.off:], n)
	}
	if sha(data) != wantDst {
		return "err_patch"
	}
	if os.WriteFile(dst, data, 0o755) != nil {
		return "err_patch"
	}
	return ""
}

// ---------------------------------------------------------------- ayarlar ve dunyalar

type World struct {
	TestMode bool   `json:"test_mode,omitempty"`
	Name     string `json:"name"`
	Slot     int    `json:"slot"`
	Last     int64  `json:"last"`
	Rules    *Rules `json:"rules,omitempty"` // nil = a world from before v38, server_config.ini decides
}

// Rules are what the host chooses for a world. They are read when the world opens, so a change
// counts from the next opening on.
type Rules struct {
	BattleSize   int `json:"battle_size"`   // men on the field at the same time, both sides together
	CombatSpeed  int `json:"combat_speed"`  // engine value, 0 slowest ... 4 fastest
	PlayerDamage int `json:"player_damage"` // percent of the damage players take: 25, 50, 100
	FriendlyFire int `json:"friendly_fire"` // percent of the damage between friends: 0, 50, 100
	LordHelp     int `json:"lord_help"`     // who joins a running battle: 0 nobody, 1 friends, 2 everybody, 3 who follows the player
	Loot         int `json:"loot"`          // percent of the Native spoils after a battle: 100, 200, 300
	Soldier      int `json:"soldier"`       // who falls goes on as one of his own soldiers: 1 any, 2 not at all, 3 a weak one, 4 a middling one, 5 the best
	BanditScale  int `json:"bandit_scale"`  // bandit progression & density percent: 50, 100, 150, 200
	CampaignAI   int `json:"campaign_ai"`   // map/NPC AI: 1 poor, 2 average, 3 good
	CombatAI     int `json:"combat_ai"`     // battle AI: 1 poor, 2 average, 3 good
	TimeSpeed    int `json:"time_speed"`    // campaign map time speed percent: 50, 100, 150, 200
	WorldKind    int `json:"world_kind"`    // only read when a world is made: 0 Calradia, 1 chaos, 2 six kingdoms start at war
	Cheats       int `json:"cheats"`        // cheat menu: 0 off, 1 host only, 2 everyone
	StartRoles   int `json:"start_roles"`   // a new character may begin as a king or a lord: 1 yes, 2 no
	MorePlayers  int `json:"more_players"`  // more than 16 characters, those without land wait in the savegame: 1 yes, 2 no
	MapSpeed     int `json:"map_speed"`     // how fast the map runs when the world is opened: 1, 2, 3 times
	MapSpeedWho  int `json:"map_speed_who"` // who may change it in the game: 1 the host, 2 everybody
}

const (
	battleSizeMin = 100
	battleSizeMax = 1000
)

func defaultRules() Rules {
	return Rules{BattleSize: 200, CombatSpeed: 2, PlayerDamage: 100, FriendlyFire: 0, LordHelp: 3, Loot: 100, Soldier: 1,
		BanditScale: 100, CampaignAI: 2, CombatAI: 2, TimeSpeed: 100, Cheats: 0, StartRoles: 1, MorePlayers: 1, MapSpeed: 1, MapSpeedWho: 1}
}

// clean replaces whatever the interface cannot have sent with the default.
func (r Rules) clean() Rules {
	d := defaultRules()
	if r.BattleSize < battleSizeMin || r.BattleSize > battleSizeMax {
		r.BattleSize = d.BattleSize
	}
	if r.CombatSpeed < 0 || r.CombatSpeed > 4 {
		r.CombatSpeed = d.CombatSpeed
	}
	if r.PlayerDamage != 25 && r.PlayerDamage != 50 && r.PlayerDamage != 100 {
		r.PlayerDamage = d.PlayerDamage
	}
	if r.FriendlyFire != 0 && r.FriendlyFire != 50 && r.FriendlyFire != 100 {
		r.FriendlyFire = d.FriendlyFire
	}
	if r.LordHelp < 0 || r.LordHelp > 3 {
		r.LordHelp = d.LordHelp
	}
	if r.Loot != 100 && r.Loot != 200 && r.Loot != 300 { // a world from before v43 has none
		r.Loot = d.Loot
	}
	if r.Soldier < 1 || r.Soldier > 5 { // a world from before v49 has none
		r.Soldier = d.Soldier
	}
	if r.BanditScale != 50 && r.BanditScale != 100 && r.BanditScale != 150 && r.BanditScale != 200 {
		r.BanditScale = d.BanditScale
	}
	if r.CampaignAI < 1 || r.CampaignAI > 3 {
		r.CampaignAI = d.CampaignAI
	}
	if r.CombatAI < 1 || r.CombatAI > 3 {
		r.CombatAI = d.CombatAI
	}
	if r.TimeSpeed != 50 && r.TimeSpeed != 100 && r.TimeSpeed != 150 && r.TimeSpeed != 200 {
		r.TimeSpeed = d.TimeSpeed
	}
	if r.WorldKind < 0 || r.WorldKind > 2 {
		r.WorldKind = d.WorldKind
	}
	if r.Cheats < 0 || r.Cheats > 2 {
		r.Cheats = d.Cheats
	}
	if r.StartRoles != 1 && r.StartRoles != 2 { // a world from before v58 has none
		r.StartRoles = d.StartRoles
	}
	if r.MorePlayers != 1 && r.MorePlayers != 2 { // a world from before v60 has none
		r.MorePlayers = d.MorePlayers
	}
	if r.MapSpeed < 1 || r.MapSpeed > 3 { // a world from before v61 has none
		r.MapSpeed = d.MapSpeed
	}
	if r.MapSpeedWho != 1 && r.MapSpeedWho != 2 {
		r.MapSpeedWho = d.MapSpeedWho
	}
	if testBuild != "1" { // v54d: the public release has no cheats, also not in a world that was made with them
		r.Cheats = 0
	}
	return r
}

// rulesConfig writes the rules of a world into the [Coop] section of a server INI.
func rulesConfig(data []byte, rules *Rules) ([]byte, error) {
	if rules == nil {
		return data, nil
	}
	r := rules.clean()
	text := regexp.MustCompile(`(?mi)^[ \t]*(battle_size|player_damage|friendly_fire|lord_help|loot|soldier|bandit_scale|campaign_ai|combat_ai|time_speed|world_kind|cheats|start_roles|more_players|map_speed|map_speed_who)[ \t]*=.*\r?\n?`).ReplaceAllString(string(data), "")
	at := regexp.MustCompile(`(?mi)^\[Coop\][ \t]*\r?$`).FindStringIndex(text)
	if at == nil {
		return nil, fmt.Errorf("missing Coop section")
	}
	lines := fmt.Sprintf("\nbattle_size=%d\nplayer_damage=%d\nfriendly_fire=%d\nlord_help=%d\nloot=%d\nsoldier=%d\nbandit_scale=%d\ncampaign_ai=%d\ncombat_ai=%d\ntime_speed=%d\nworld_kind=%d\ncheats=%d\nstart_roles=%d\nmore_players=%d\nmap_speed=%d\nmap_speed_who=%d",
		r.BattleSize, r.PlayerDamage, r.FriendlyFire, r.LordHelp, r.Loot, r.Soldier, r.BanditScale, r.CampaignAI, r.CombatAI, r.TimeSpeed, r.WorldKind, r.Cheats, r.StartRoles, r.MorePlayers, r.MapSpeed, r.MapSpeedWho)
	return []byte(text[:at[1]] + lines + text[at[1]:]), nil
}

// battleRules sets the console commands of a scene server. How much a friend is hurt is decided by the
// module (friendly_fire in [Coop]), the engine only has to let the blow through.
func battleRules(text string, rules *Rules) string {
	r := defaultRules()
	if rules != nil {
		r = rules.clean()
	}
	hit := 0
	if r.FriendlyFire > 0 {
		hit = 1
	}
	for _, kv := range []struct {
		key   string
		value int
	}{{"set_combat_speed", r.CombatSpeed}, {"set_friendly_fire", hit}, {"set_melee_friendly_fire", hit},
		{"set_friendly_fire_damage_friend_ratio", hit * 100}, {"set_friendly_fire_damage_self_ratio", 0}} {
		line := fmt.Sprintf("%s %d", kv.key, kv.value)
		re := regexp.MustCompile(`(?m)^` + kv.key + `[ \t]+\d+`)
		if re.MatchString(text) {
			text = re.ReplaceAllString(text, line)
		} else {
			text = regexp.MustCompile(`(?m)^start\b`).ReplaceAllString(text, line+"\r\nstart")
		}
	}
	return text
}

func applyBattleRules(path string, rules *Rules) {
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if t := battleRules(string(b), rules); t != string(b) {
		_ = os.WriteFile(path, []byte(t), 0o644)
	}
}

type Settings struct {
	Lang        string  `json:"lang"`
	Worlds      []World `json:"worlds"`
	WarbandRoot string  `json:"warband_root,omitempty"`
	Direct      bool    `json:"direct,omitempty"` // allow Steam to connect players without a relay
	LAN         bool    `json:"lan,omitempty"`    // show the own world to players of the same network
	Voice       bool    `json:"voice,omitempty"`  // voice.go, off until the player wants it
	VoiceKey    string  `json:"voice_key,omitempty"`
	VoiceVolume int     `json:"voice_volume,omitempty"`
	VoiceHold   bool    `json:"voice_hold,omitempty"`
}

const maxWorlds = 10

func settingsDir() string {
	d := os.Getenv("APPDATA")
	if d == "" {
		d, _ = os.UserConfigDir()
	}
	return filepath.Join(d, settingsFolderName)
}

// launcherLanguage: the language of Windows for somebody who has not picked one yet.
func launcherLanguage(id uint16) string {
	languages := map[uint16]string{0x1f: "tr", 0x04: "cns", 0x15: "pl", 0x07: "de", 0x0c: "fr", 0x0a: "es", 0x19: "ru", 0x16: "pt"}
	if lang := languages[id&0x3ff]; lang != "" {
		return lang
	}
	return "en"
}

// loadSettings: yeni yer %APPDATA%; yoksa eski Python baslaticisinin ayari (dunyalar kaybolmasin)
func loadSettings(root string) Settings {
	s := Settings{Lang: launcherLanguage(systemLanguageID())}
	paths := []string{
		filepath.Join(settingsDir(), "settings.json"),
		filepath.Join(root, "Modules", modName, "launcher", "launcher_settings.json"),
	}
	for _, p := range paths {
		if b, err := os.ReadFile(p); err == nil && json.Unmarshal(b, &s) == nil {
			break
		}
	}
	if s.Lang == "" {
		s.Lang = "tr"
	}
	if s.Worlds == nil {
		s.Worlds = []World{{Name: modName, Slot: 0}}
	}
	if len(s.Worlds) > maxWorlds {
		s.Worlds = s.Worlds[:maxWorlds]
	}
	return s
}

func saveSettings(s Settings) {
	os.MkdirAll(settingsDir(), 0o755)
	b, _ := json.MarshalIndent(s, "", "  ")
	os.WriteFile(filepath.Join(settingsDir(), "settings.json"), b, 0o644)
}

func sortedWorlds(ws []World) []World {
	out := append([]World(nil), ws...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Last > out[j].Last })
	return out
}

func commonDocumentsDirs() []string {
	home, _ := os.UserHomeDir()
	out := []string{}
	for _, env := range []string{"OneDrive", "OneDriveConsumer", "OneDriveCommercial"} {
		if v := os.Getenv(env); v != "" {
			out = append(out, filepath.Join(v, "Documents"), filepath.Join(v, "Belgeler"))
		}
	}
	return append(out, filepath.Join(home, "Documents"), filepath.Join(home, "Belgeler"),
		filepath.Join(home, "OneDrive", "Documents"), filepath.Join(home, "OneDrive", "Belgeler"))
}

// worldSaveFiles: <Belgeler>\Mount&Blade Warband*\CoopCampaignX\Savegames\sgNN.sav
func worldSaveFiles(root string, slot int) ([]string, error) {
	dirs := []string{}
	for _, base := range append(documentsDirs(), root) {
		if base == "" {
			continue
		}
		dirs = append(dirs, filepath.Join(base, "Mount&Blade Warband WSE2", modName, "Savegames"))
		for _, pattern := range []string{"Mount&Blade Warband*", "*Savegames*"} {
			matches, err := filepath.Glob(filepath.Join(base, pattern))
			if err != nil {
				return nil, err
			}
			for _, match := range matches {
				dir := filepath.Join(match, modName)
				if pattern == "Mount&Blade Warband*" {
					dir = filepath.Join(dir, "Savegames")
				}
				dirs = append(dirs, dir)
			}
		}
	}
	return findWorldSaves(dirs, slot)
}

func findWorldSaves(dirs []string, slot int) ([]string, error) {
	if slot < 0 || slot >= maxWorlds {
		return nil, fmt.Errorf("invalid save slot: %d", slot)
	}
	pat := regexp.MustCompile(fmt.Sprintf(`(?i)^sg0*%d\.sav$`, slot))
	seen := map[string]bool{}
	found := []string{}
	for _, dir := range dirs {
		resolved, err := filepath.EvalSymlinks(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		key := strings.ToLower(filepath.Clean(resolved))
		if seen[key] {
			continue
		}
		seen[key] = true
		entries, err := os.ReadDir(resolved)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if pat.MatchString(entry.Name()) {
				if !entry.Type().IsRegular() {
					return nil, fmt.Errorf("invalid file type in save slot %d", slot)
				}
				found = append(found, filepath.Join(resolved, entry.Name()))
			}
		}
	}
	return found, nil
}

func campaignStartError(saves []string, isNew bool) string {
	if len(saves) > 1 {
		return "err_save_ambiguous"
	}
	if isNew {
		if len(saves) != 0 {
			return "err_save_exists"
		}
		return ""
	}
	if len(saves) == 0 {
		return "err_save_missing"
	}
	file, err := os.Open(saves[0])
	if err != nil {
		return "err_save_inspect"
	}
	defer file.Close()
	var header [12]byte
	if _, err := io.ReadFull(file, header[:]); err != nil {
		return "err_save_incompatible"
	}
	if string(header[:4]) != "WRDR" || binary.LittleEndian.Uint32(header[4:8]) != 1174 ||
		binary.LittleEndian.Uint32(header[8:12]) != campaignSaveVersion {
		return "err_save_incompatible"
	}
	return ""
}

func campaignModuleVersionMatches(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, key := range []string{"module_version", "compatible_savegame_module_version"} {
		field := regexp.MustCompile(`(?m)^[ \t]*` + key + `[ \t]*=[ \t]*(\d+)[ \t]*(?:#[^\r\n]*)?\r?$`)
		values := field.FindAllSubmatch(data, -1)
		if len(values) != 1 || string(values[0][1]) != fmt.Sprint(campaignSaveVersion) {
			return false
		}
	}
	return true
}

func campaignCompatibility(dir string) string {
	if !campaignModuleVersionMatches(filepath.Join(dir, "module.ini")) {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(dir, "build-manifest.json"))
	if err != nil {
		return ""
	}
	manifest, err := parseModuleManifest(data)
	if err != nil {
		return ""
	}
	for _, name := range campaignModuleFiles {
		if want := manifest.Files[name]; want == "" || fileSHA256(filepath.Join(dir, filepath.FromSlash(name))) != want {
			return ""
		}
	}
	names := append([]string(nil), campaignModuleFiles...)
	sort.Strings(names)
	var canonical strings.Builder
	for _, name := range names {
		fmt.Fprintf(&canonical, "%s\n%s\n", name, manifest.Files[name])
	}
	identity := sha([]byte(canonical.String()))
	if manifest.Compatibility != "" && manifest.Compatibility != identity {
		return ""
	}
	return identity
}

func verifyCampaignModule(dir string) bool { return campaignCompatibility(dir) != "" }

// Move only an unambiguous save to a new directory on the same volume.
func backupWorldSave(path string) error {
	dir := filepath.Join(filepath.Dir(path), "_silinen")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	backup, err := os.MkdirTemp(dir, "world-")
	if err != nil {
		return err
	}
	return os.Rename(path, filepath.Join(backup, filepath.Base(path)))
}

// newHostKey: a number of 24 bits, never 0. The server and the game of the host get the same one, so the server
// knows the host whichever place his character has in the world.
func newHostKey() int {
	b := make([]byte, 3)
	if _, err := rand.Read(b); err != nil {
		return int(time.Now().UnixNano()&0xfffffe) + 1
	}
	return max(int(b[0])<<16|int(b[1])<<8|int(b[2]), 1)
}

// setClientHostKey writes the number into the settings of the game, 0 takes it out (a guest).
func setClientHostKey(root string, key int) error { return setClientNumber(root, "host_key", key) }

func setClientNumber(root, name string, key int) error {
	path := filepath.Join(root, "Modules", modName, "client", "rgl_config.ini")
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	text := regexp.MustCompile(`(?mi)^[ \t]*`+name+`[ \t]*=.*(?:\n|$)`).ReplaceAllString(string(b), "")
	if key > 0 {
		line := name + "=" + strconv.Itoa(key)
		if at := regexp.MustCompile(`(?mi)^\[Coop\][ \t]*\r?$`).FindStringIndex(text); at != nil {
			text = text[:at[1]] + "\n" + line + "\r" + text[at[1]:]
			if !strings.Contains(string(b), "\r\n") {
				text = strings.Replace(text, line+"\r", line, 1)
			}
		} else {
			text = strings.TrimRight(text, "\r\n") + "\r\n\r\n[Coop]\r\n" + line + "\r\n"
		}
	}
	if text == string(b) {
		return nil
	}
	return os.WriteFile(path, []byte(text), 0o644)
}

// campaignSessionConfig produces a per-process server INI without modifying the source.
func campaignSessionConfig(data []byte, slot int, testMode bool, testers string, hostKey int) ([]byte, error) {
	text := regexp.MustCompile(`(?mi)^[ \t]*(test_world|test_uids|save_slot|host_key)[ \t]*=.*\r?\n`).ReplaceAllString(string(data), "")
	section := regexp.MustCompile(`(?mi)^\[Coop\][ \t]*\r?$`)
	at := section.FindStringIndex(text)
	if at == nil {
		return nil, fmt.Errorf("missing Coop section")
	}
	flag := "0"
	allowed := []string{}
	if testMode {
		flag = "1"
		for _, field := range strings.Split(testers, ",") {
			if uid, err := strconv.ParseUint(strings.TrimSpace(field), 10, 31); err == nil && uid > 0 {
				allowed = append(allowed, strconv.FormatUint(uid, 10))
			}
		}
		if len(allowed) == 0 {
			allowed = append(allowed, "all") // the game does not show a player his number
		}
	}
	if slot < 0 || slot >= maxWorlds {
		return nil, fmt.Errorf("invalid save slot")
	}
	return []byte(text[:at[1]] + "\n" + "save_slot=" + strconv.Itoa(slot) + "\n" + "host_key=" + strconv.Itoa(hostKey) + "\n" + "test_world=" + flag + "\n" + "test_uids=" + strings.Join(allowed, ",") + text[at[1]:]), nil
}

// genAdminPassword: her oturum icin kriptografik rastgele 12 karakterli admin sifresi uretir
func genAdminPassword() string {
	const chars = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("Cp%010d", time.Now().UnixNano()%10000000000)
	}
	for i := range b {
		b[i] = chars[int(b[i])%len(chars)]
	}
	return string(b)
}

// applyAdminPass: campaign.txt veya battle_N.txt icindeki set_pass_admin satirini gunceller
func applyAdminPass(path, pass string) {
	if pass == "" {
		return
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	re := regexp.MustCompile(`(?m)^set_pass_admin\s+\S+`)
	t := string(b)
	if re.MatchString(t) {
		t = re.ReplaceAllString(t, "set_pass_admin "+pass)
	} else {
		startRe := regexp.MustCompile(`(?m)^start\b`)
		if startRe.MatchString(t) {
			t = startRe.ReplaceAllString(t, "set_pass_admin "+pass+"\r\nstart")
		} else {
			t = strings.TrimRight(t, "\r\n") + "\r\nset_pass_admin " + pass + "\r\n"
		}
	}
	_ = os.WriteFile(path, []byte(t), 0o644)
}

func ensureCampaignLogConfig(data []byte) []byte {
	re := regexp.MustCompile(`(?m)^sLogPath=[^\r\n]*`)
	want := "sLogPath=Logs/" + campaignLogFile
	if re.Match(data) {
		return re.ReplaceAll(data, []byte(want))
	}
	return data
}

// ensureBattleFiles: battle_N.txt / battle_config_N.ini yoksa slot 0'inkilerden uretir; varsa iMaxFrameRate=60, sLogPath ve sunucu adini uygular
func ensureBattleFiles(root string, slot int, log func(string)) {
	sdir := filepath.Join(root, "Modules", modName, "server")
	port := 7241 + 2*slot
	fpsRe := regexp.MustCompile(`(?m)^iMaxFrameRate=\d+`)
	nameRe := regexp.MustCompile(`(?m)^set_server_name[ \t]+\S+`)
	logRe := regexp.MustCompile(`(?m)^sLogPath=[^\r\n]*`)
	wantName := "set_server_name " + battleServerName(slot)
	wantLog := "sLogPath=Logs/" + battleLogFile(slot)
	for _, pr := range [][2]string{{fmt.Sprintf("battle_%d.txt", slot), "battle_0.txt"},
		{fmt.Sprintf("battle_config_%d.ini", slot), "battle_config_0.ini"}} {
		dst := filepath.Join(sdir, pr[0])
		if _, e := os.Stat(dst); e == nil {
			if strings.HasSuffix(pr[0], ".ini") {
				if eb, rerr := os.ReadFile(dst); rerr == nil {
					et := string(eb)
					nt := fpsRe.ReplaceAllString(et, "iMaxFrameRate=60")
					nt = logRe.ReplaceAllString(nt, wantLog)
					if nt != et {
						_ = os.WriteFile(dst, []byte(nt), 0o644)
					}
				}
			} else if strings.HasSuffix(pr[0], ".txt") {
				if eb, rerr := os.ReadFile(dst); rerr == nil {
					et := string(eb)
					nt := nameRe.ReplaceAllString(et, wantName)
					if !strings.Contains(nt, "set_melee_friendly_fire") {
						nt = regexp.MustCompile(`(?m)^start\b`).ReplaceAllString(nt, "set_melee_friendly_fire 0\r\nset_friendly_fire_damage_friend_ratio 0\r\nset_friendly_fire_damage_self_ratio 0\r\nstart")
					}
					if nt != et {
						_ = os.WriteFile(dst, []byte(nt), 0o644)
					}
				}
			}
			continue
		}
		b, err := os.ReadFile(filepath.Join(sdir, pr[1]))
		if err != nil {
			continue
		}
		t := string(b)
		t = regexp.MustCompile(`(?m)^set_port\s+\d+`).ReplaceAllString(t, fmt.Sprintf("set_port %d", port))
		t = nameRe.ReplaceAllString(t, wantName)
		t = regexp.MustCompile(`(?m)^iServerPort=\d+`).ReplaceAllString(t, fmt.Sprintf("iServerPort=%d", port))
		t = fpsRe.ReplaceAllString(t, "iMaxFrameRate=60")
		t = logRe.ReplaceAllString(t, wantLog)
		if os.WriteFile(dst, []byte(t), 0o644) == nil {
			log(fmt.Sprintf("[SAVAS] %s olusturuldu (port %d).", pr[0], port))
		}
	}
}
