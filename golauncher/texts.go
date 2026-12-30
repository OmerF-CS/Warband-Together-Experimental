package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// The servers write their lines in the language of the host. The game of a guest who plays in another language
// recognises such a line and says it in his own (module_files/lua/coop/text.lua). For that it needs the texts of
// both languages in a folder that the Lua of WSE2 may read: WSE\CoopCampaignX\coop_text_<code>.txt.

// textKeys: the texts a server can send. Talks of Native (dlga_) are lines of our own there (str_coop_dt_).
var textKeys = []string{"str_", "qstr_", "menu_", "mno_", "trp_", "p_", "fac_", "itm_", "pt_", "qst_", "skl_"}

func isTextKey(key string) bool {
	for _, start := range textKeys {
		if strings.HasPrefix(key, start) {
			return true
		}
	}
	return false
}

type textList struct {
	order []string
	text  map[string]string
}

func (l *textList) put(key, text string) {
	if !isTextKey(key) || strings.TrimSpace(text) == "" {
		return
	}
	if l.text == nil {
		l.text = map[string]string{}
	}
	if _, have := l.text[key]; !have {
		l.order = append(l.order, key)
	}
	l.text[key] = text
}

func (l *textList) bytes(stamp string) []byte {
	var out bytes.Buffer
	out.WriteString(stamp + "\n")
	for _, key := range l.order {
		out.WriteString(key + "|" + l.text[key] + "\n")
	}
	return out.Bytes()
}

var englishFiles = []string{"strings.txt", "quick_strings.txt", "menus.txt", "troops.txt", "parties.txt",
	"factions.txt", "item_kinds1.txt", "party_templates.txt", "quests.txt", "skills.txt"}

// englishTexts reads the texts of the module itself: spaces are underscores there.
func englishTexts(modDir string) (*textList, error) {
	list := &textList{}
	plain := func(text string) string { return strings.ReplaceAll(text, "_", " ") }
	for _, name := range englishFiles {
		data, err := os.ReadFile(filepath.Join(modDir, name))
		if err != nil {
			return nil, err
		}
		lines := bufio.NewScanner(bytes.NewReader(data))
		lines.Buffer(nil, 16<<20)
		for lines.Scan() {
			line := strings.TrimRight(lines.Text(), "\r")
			switch name {
			case "strings.txt", "quick_strings.txt":
				if key, text, ok := strings.Cut(line, " "); ok {
					list.put(key, plain(text))
				}
			case "menus.txt":
				menuTexts(strings.Fields(line), func(key, text string) { list.put(key, plain(text)) })
			case "troops.txt", "item_kinds1.txt":
				words := strings.Fields(line)
				if len(words) > 2 && isTextKey(words[0]) {
					list.put(words[0], plain(words[1]))
					list.put(words[0]+"_pl", plain(words[2]))
				}
			default: // the name comes right after the ID
				words := strings.Fields(line)
				for i := 0; i < len(words)-1 && i < 4; i++ {
					if isTextKey(words[i]) {
						list.put(words[i], plain(words[i+1]))
						break
					}
				}
			}
		}
		if err := lines.Err(); err != nil {
			return nil, err
		}
	}
	return list, nil
}

func menuTexts(words []string, put func(key, text string)) {
	if len(words) > 2 && strings.HasPrefix(words[0], "menu_") {
		put(words[0], words[2])
		return
	}
	if len(words) == 0 || !strings.HasPrefix(words[0], "mno_") {
		return
	}
	at := 0
	skip := func() bool { // a block of operations: count, then for each its number, how many parameters, and these
		if at >= len(words) {
			return false
		}
		count, err := strconv.Atoi(words[at])
		at++
		for ; err == nil && count > 0; count-- {
			if at+1 >= len(words) {
				return false
			}
			var params int
			params, err = strconv.Atoi(words[at+1])
			at += 2 + params
		}
		return err == nil && at <= len(words)
	}
	for at < len(words) {
		key := words[at]
		at++
		if !strings.HasPrefix(key, "mno_") || !skip() || at >= len(words) {
			return
		}
		put(key, words[at])
		at++
		if !skip() {
			return
		}
		at++ // text of the door
	}
}

// languageFiles: what the game reads for a language, in its order. A later line counts.
func languageFiles(root, lang string) (files []string) {
	for _, dir := range []string{filepath.Join(root, "languages", lang), filepath.Join(root, "Modules", modName, "languages", lang)} {
		found, _ := filepath.Glob(filepath.Join(dir, "*.csv"))
		sort.Slice(found, func(i, j int) bool { return strings.ToLower(found[i]) < strings.ToLower(found[j]) })
		files = append(files, found...)
	}
	return files
}

func filesStamp(files []string) string {
	sum := sha256.New()
	for _, path := range files {
		if info, err := os.Stat(path); err == nil {
			fmt.Fprintf(sum, "%s %d %d\n", path, info.Size(), info.ModTime().UnixNano())
		}
	}
	return fmt.Sprintf("#v1 %x", sum.Sum(nil))
}

func hasStamp(path, stamp string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	line, _ := bufio.NewReader(file).ReadString('\n')
	return strings.TrimSpace(line) == stamp
}

// writeTextLists brings the lists up to date. Without them the lines stay in the language of the host.
func writeTextLists(root string, log func(string)) {
	dir := filepath.Join(root, "WSE", modName)
	modDir := filepath.Join(root, "Modules", modName)
	written := 0
	for _, lang := range gameLanguages {
		target := filepath.Join(dir, "coop_text_"+lang+".txt")
		var files []string
		if lang == "en" {
			for _, name := range englishFiles {
				files = append(files, filepath.Join(modDir, name))
			}
		} else {
			files = languageFiles(root, lang)
		}
		stamp := filesStamp(files)
		if hasStamp(target, stamp) {
			continue
		}
		list := &textList{}
		if lang == "en" {
			var err error
			if list, err = englishTexts(modDir); err != nil {
				log(fmt.Sprintf("[DIL] Ingilizce metinler okunamadi: %v", err))
				return
			}
		} else {
			for _, path := range files {
				data, err := os.ReadFile(path)
				if err != nil {
					continue
				}
				for _, line := range strings.Split(strings.TrimPrefix(string(data), "\ufeff"), "\n") {
					if key, text, ok := strings.Cut(strings.TrimRight(line, "\r"), "|"); ok {
						list.put(key, text)
					}
				}
			}
		}
		err := os.MkdirAll(dir, 0o755)
		if err == nil {
			err = writeFileAtomic(target, list.bytes(stamp))
		}
		if err != nil {
			log(fmt.Sprintf("[DIL] %s metinleri yazilamadi: %v", lang, err))
			return
		}
		written++
	}
	if written > 0 {
		log(fmt.Sprintf("[DIL] Sunucudan gelen yazilari cevirmek icin %d dilin metinleri hazirlandi.", written))
	}
}

// useLauncherLanguage: the game and the servers always start in the language of the launcher, whoever made the world.
func (a *App) useLauncherLanguage() {
	a.mu.Lock()
	lang := a.settings.Lang
	a.mu.Unlock()
	if written, err := setGameLanguage(lang); err != nil {
		a.logf("[DIL] Oyunun dili yazilamadi: %v", err)
	} else if written {
		a.logf("[DIL] Oyunun dili: %s", lang)
	}
	writeFont(a.root, gameLanguage(lang), a.log)
}
