package main

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

type TemplateItem struct {
	ID               string   `json:"id"`
	Title            string   `json:"title"`
	Text             string   `json:"text"`
	Files            []string `json:"files"`
	CheckedByDefault bool     `json:"checkedByDefault"`
	Order            int      `json:"order"`
}

type TemplateFileInfo struct {
	Name string `json:"name"`
	Kind string `json:"kind"` // "image", "video", "file"
	Size int64  `json:"size"`
	URL  string `json:"url"`
}

type TemplateDTO struct {
	ID               string             `json:"id"`
	Title            string             `json:"title"`
	Text             string             `json:"text"`
	Files            []TemplateFileInfo `json:"files"`
	CheckedByDefault bool               `json:"checkedByDefault"`
	Order            int                `json:"order"`
	Badge            string             `json:"badge"`
	NeedsCode        bool               `json:"needsCode"`
	HasCode          bool               `json:"hasCode"`
}

type AppSettings struct {
	Hotkey             string `json:"hotkey"`
	Speed              string `json:"speed"`   // "fast", "standard", "safe"
	SendKey            string `json:"sendKey"` // "enter", "ctrl_enter"
	PasteOneByOne      bool   `json:"pasteOneByOne"`
	ClearCodeAfterSend bool   `json:"clearCodeAfterSend"`
	Autostart          bool   `json:"autostart"`
	Theme              string `json:"theme"` // "dark", "light"
	CodeLabel          string `json:"codeLabel"`
	AlwaysOnTop        bool   `json:"alwaysOnTop"`
	SnippetsEnabled    *bool  `json:"snippetsEnabled,omitempty"`
}

func boolPtr(b bool) *bool { return &b }

func (s AppSettings) isSnippetsEnabled() bool {
	if s.SnippetsEnabled == nil {
		return true
	}
	return *s.SnippetsEnabled
}

func defaultSettings() AppSettings {
	return AppSettings{
		Hotkey:             "Alt+Q",
		Speed:              "fast",
		SendKey:            "enter",
		PasteOneByOne:      false,
		ClearCodeAfterSend: true,
		Autostart:          false,
		Theme:              "dark",
		CodeLabel:          "Код",
		AlwaysOnTop:        true,
		SnippetsEnabled:    boolPtr(true),
	}
}

var (
	imageExts = map[string]bool{
		".png": true, ".jpg": true, ".jpeg": true, ".webp": true,
		".gif": true, ".bmp": true, ".tiff": true, ".heic": true,
	}
	videoExts = map[string]bool{
		".mp4": true, ".mov": true, ".m4v": true, ".webm": true, ".avi": true, ".mkv": true,
	}
	textExts = map[string]bool{
		".txt": true,
	}

	reCodePlaceholder     = regexp.MustCompile(`(?i)\{(?:КОД|CODE)\}`)
	reNamePlaceholder     = regexp.MustCompile(`(?i)\{(?:ИМЯ|NAME)\}`)
	reDatePlaceholder     = regexp.MustCompile(`(?i)\{(?:ДАТА|DATE)\}`)
	reEmptyNameComma      = regexp.MustCompile(`(?i)[,\s]+\{(?:ИМЯ|NAME)\}`)
	reOnlyNameLine        = regexp.MustCompile(`(?i)^\s*\{(?:ИМЯ|NAME)\}\s*[!.,:;?—–-]*\s*$`)
	reOnlyDateLine        = regexp.MustCompile(`(?i)^\s*\{(?:ДАТА|DATE)\}\s*[!.,:;?—–-]*\s*$`)
	reURLWithPlaceholder  = regexp.MustCompile(`(?i)(https?://\S*)\{(?:КОД|CODE)\}(\S*)`)
	reInlineNewPartnerURL = regexp.MustCompile(`(?i)(https?://\S*start=newpartner_)(?:\{(?:КОД|CODE)\})?(?:\s|$)`)
	reExtractCodeWord     = regexp.MustCompile(`(?i)(?:код|code)[^0-9A-Za-z]*([0-9A-Za-z_-]+(?:\s+[0-9]+)*)`)
	reStepNumber          = regexp.MustCompile(`^\s*(\d+(?:\.\d+)*)([а-яА-Яa-zA-Z]*)`)
)

func fileKind(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if imageExts[ext] {
		return "image"
	}
	if videoExts[ext] {
		return "video"
	}
	return "file"
}

func hasInlineURLCode(text string) bool {
	return reURLWithPlaceholder.MatchString(text) || reInlineNewPartnerURL.MatchString(text)
}

func hasAnyCodePlaceholder(text string) bool {
	return hasInlineURLCode(text) || reCodePlaceholder.MatchString(text)
}

func extractRawCode(code string) string {
	c := strings.TrimSpace(code)
	if c == "" {
		return ""
	}
	if idx := strings.LastIndex(c, ":"); idx >= 0 {
		after := stripWhitespace(c[idx+1:])
		if after != "" {
			return after
		}
	}
	if m := reExtractCodeWord.FindStringSubmatch(c); len(m) > 1 {
		return stripWhitespace(m[1])
	}
	return stripWhitespace(c)
}

func stripWhitespace(s string) string {
	var b strings.Builder
	for _, r := range s {
		if !unicode.IsSpace(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

type TemplateVars struct {
	Code string `json:"code"`
	Name string `json:"name"`
	Date string `json:"date"`
}

func applyCodeToText(text, code string) string {
	return applyTemplateVars(text, TemplateVars{Code: code})
}

func applyTemplateVars(text string, vars TemplateVars) string {
	codeClean := strings.TrimSpace(vars.Code)
	nameClean := strings.TrimSpace(vars.Name)
	dateClean := strings.TrimSpace(vars.Date)
	rawCode := extractRawCode(codeClean)

	hasCode := hasAnyCodePlaceholder(text)
	hasName := reNamePlaceholder.MatchString(text)
	hasDate := reDatePlaceholder.MatchString(text)
	if !hasCode && !hasName && !hasDate {
		return strings.TrimSpace(text)
	}

	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), "\n")
	out := make([]string, 0, len(lines))
	codeLower := strings.ToLower(codeClean)
	codeHasWord := strings.Contains(codeLower, "код") || strings.Contains(codeLower, "code")

	for _, line := range lines {
		// 1. Name placeholder
		if reNamePlaceholder.MatchString(line) {
			if nameClean == "" {
				if reOnlyNameLine.MatchString(line) {
					continue
				}
				line = reEmptyNameComma.ReplaceAllString(line, "")
				line = reNamePlaceholder.ReplaceAllString(line, "")
			} else {
				line = reNamePlaceholder.ReplaceAllString(line, nameClean)
			}
		}

		// 2. Date placeholder
		if reDatePlaceholder.MatchString(line) {
			if dateClean == "" {
				if reOnlyDateLine.MatchString(line) {
					continue
				}
				line = reDatePlaceholder.ReplaceAllString(line, "")
			} else {
				line = reDatePlaceholder.ReplaceAllString(line, dateClean)
			}
		}

		// 3. Code placeholder
		if reURLWithPlaceholder.MatchString(line) {
			line = reURLWithPlaceholder.ReplaceAllString(line, "${1}"+rawCode+"${2}")
			out = append(out, line)
			continue
		}
		if reInlineNewPartnerURL.MatchString(line) {
			line = reInlineNewPartnerURL.ReplaceAllStringFunc(line, func(match string) string {
				trailing := ""
				if len(match) > 0 && unicode.IsSpace(rune(match[len(match)-1])) {
					trailing = match[len(match)-1:]
				}
				sub := reInlineNewPartnerURL.FindStringSubmatch(match)
				if len(sub) > 1 {
					return sub[1] + rawCode + trailing
				}
				return match
			})
			out = append(out, line)
			continue
		}
		if reCodePlaceholder.MatchString(line) {
			if codeClean == "" {
				continue
			}
			lineLower := strings.ToLower(line)
			if codeHasWord && (strings.Contains(lineLower, "код") || strings.Contains(lineLower, "code")) {
				out = append(out, codeClean)
			} else {
				out = append(out, reCodePlaceholder.ReplaceAllString(line, codeClean))
			}
			continue
		}
		out = append(out, line)
	}

	return strings.TrimSpace(strings.Join(out, "\n"))
}

func makeBadge(files []string, text string) string {
	if len(files) == 0 {
		if hasInlineURLCode(text) {
			return "ссылка + код"
		}
		if reCodePlaceholder.MatchString(text) {
			return "текст + код"
		}
		return "текст"
	}
	n := len(files)
	allImg := true
	allVid := true
	for _, f := range files {
		k := fileKind(f)
		if k != "image" {
			allImg = false
		}
		if k != "video" {
			allVid = false
		}
	}
	var base string
	switch {
	case allImg:
		if n == 1 {
			base = "фото"
		} else {
			base = fmt.Sprintf("%d фото", n)
		}
	case allVid:
		if n == 1 {
			base = "видео"
		} else {
			base = fmt.Sprintf("%d видео", n)
		}
	default:
		if n == 1 {
			base = "файл"
		} else {
			base = fmt.Sprintf("%d файла", n)
		}
	}
	if hasInlineURLCode(text) {
		return base + " + код"
	}
	if strings.TrimSpace(text) != "" {
		return base + " + текст"
	}
	return base
}

func newRandomID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "tpl_" + hex.EncodeToString(b[:])
}

func sanitizeFilename(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return "file"
	}
	var b strings.Builder
	for _, r := range name {
		switch r {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			b.WriteRune('_')
		default:
			if r >= 32 {
				b.WriteRune(r)
			}
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return "file"
	}
	return out
}

func safeID(id string) bool {
	if id == "" || len(id) > 80 {
		return false
	}
	for _, r := range id {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func (a *App) templatesDir() string {
	return filepath.Join(a.dataDir, "templates")
}

func (a *App) templateFilesDir(id string) string {
	return filepath.Join(a.templatesDir(), id)
}

func (a *App) templatesJSONPath() string {
	return filepath.Join(a.dataDir, "templates.json")
}

func (a *App) settingsJSONPath() string {
	return filepath.Join(a.dataDir, "settings.json")
}

func (a *App) loadSettings() {
	s := defaultSettings()
	data, err := os.ReadFile(a.settingsJSONPath())
	if err == nil {
		_ = json.Unmarshal(data, &s)
	}
	if s.Hotkey == "" {
		s.Hotkey = "Alt+Q"
	}
	if s.Speed != "fast" && s.Speed != "standard" && s.Speed != "safe" {
		s.Speed = "fast"
	}
	if s.SendKey != "enter" && s.SendKey != "ctrl_enter" {
		s.SendKey = "enter"
	}
	if s.Theme != "dark" && s.Theme != "light" {
		s.Theme = "dark"
	}
	if strings.TrimSpace(s.CodeLabel) == "" {
		s.CodeLabel = "Код"
	}
	if s.SnippetsEnabled == nil {
		s.SnippetsEnabled = boolPtr(true)
	}
	a.settings = s
}

func (a *App) saveSettingsLocked() error {
	_ = os.MkdirAll(a.dataDir, 0o755)
	data, err := json.MarshalIndent(a.settings, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(a.settingsJSONPath(), data, 0o644)
}

func (a *App) loadTemplates() {
	_ = os.MkdirAll(a.templatesDir(), 0o755)
	data, err := os.ReadFile(a.templatesJSONPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if a.tryLoadSeedZipLocked() {
				return
			}
			a.seedExampleTemplatesLocked()
			return
		}
		a.templates = []TemplateItem{}
		return
	}
	var items []TemplateItem
	if err := json.Unmarshal(data, &items); err != nil {
		a.templates = []TemplateItem{}
		return
	}
	// Clean missing files & normalize order
	for i := range items {
		dir := a.templateFilesDir(items[i].ID)
		valid := make([]string, 0, len(items[i].Files))
		for _, fn := range items[i].Files {
			clean := sanitizeFilename(fn)
			if st, err := os.Stat(filepath.Join(dir, clean)); err == nil && !st.IsDir() {
				valid = append(valid, clean)
			}
		}
		items[i].Files = valid
		items[i].Order = i
	}
	a.templates = items
}

func (a *App) tryLoadSeedZipLocked() bool {
	exePath, err := os.Executable()
	if err != nil {
		return false
	}
	exeDir := filepath.Dir(exePath)
	candidates := []string{
		filepath.Join(exeDir, "templates_seed.zip"),
		filepath.Join(exeDir, "Шаблоны.zip"),
	}
	for _, p := range candidates {
		raw, err := os.ReadFile(p)
		if err != nil || len(raw) == 0 {
			continue
		}
		// importTemplatesZip acquires a.mu.Lock; loadTemplates is called before HTTP server starts without lock held.
		n, err := a.importTemplatesZip(raw, "replace")
		if err == nil && n > 0 {
			return true
		}
	}
	return false
}

func (a *App) seedExampleTemplatesLocked() {
	id1 := "tpl_example_1"
	id2 := "tpl_example_2"

	_ = os.MkdirAll(a.templateFilesDir(id1), 0o755)
	_ = os.MkdirAll(a.templateFilesDir(id2), 0o755)

	demoFiles := []string{}
	if demoBytes, err := embeddedWeb.ReadFile("web/demo_example.png"); err == nil && len(demoBytes) > 0 {
		if err := os.WriteFile(filepath.Join(a.templateFilesDir(id2), "пример.png"), demoBytes, 0o644); err == nil {
			demoFiles = append(demoFiles, "пример.png")
		}
	}

	a.templates = []TemplateItem{
		{
			ID:    id1,
			Title: "1 — Приветствие и код (пример)",
			Text: "Здравствуйте! Отправляю вам данные для входа.\n" +
				"Ваш код: {КОД}\n" +
				"Ссылка: https://example.com/?code={КОД}",
			Files:            []string{},
			CheckedByDefault: true,
			Order:            0,
		},
		{
			ID:    id2,
			Title: "2 — Картинка с подписью (пример)",
			Text: "Эта картинка и текст отправятся вместе одним сообщением.\n" +
				"Вы можете изменить или удалить примеры во вкладке «Шаблоны».",
			Files:            demoFiles,
			CheckedByDefault: true,
			Order:            1,
		},
	}
	_ = a.saveTemplatesLocked()
}

func (a *App) saveTemplatesLocked() error {
	_ = os.MkdirAll(a.dataDir, 0o755)
	for i := range a.templates {
		a.templates[i].Order = i
	}
	data, err := json.MarshalIndent(a.templates, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(a.templatesJSONPath(), data, 0o644)
}

func (a *App) buildTemplateDTOsLocked() []TemplateDTO {
	out := make([]TemplateDTO, 0, len(a.templates))
	for _, t := range a.templates {
		dir := a.templateFilesDir(t.ID)
		files := make([]TemplateFileInfo, 0, len(t.Files))
		for _, fn := range t.Files {
			var sz int64
			if st, err := os.Stat(filepath.Join(dir, fn)); err == nil {
				sz = st.Size()
			}
			files = append(files, TemplateFileInfo{
				Name: fn,
				Kind: fileKind(fn),
				Size: sz,
				URL:  fmt.Sprintf("/api/file/%s/%s", t.ID, fn),
			})
		}
		out = append(out, TemplateDTO{
			ID:               t.ID,
			Title:            t.Title,
			Text:             t.Text,
			Files:            files,
			CheckedByDefault: t.CheckedByDefault,
			Order:            t.Order,
			Badge:            makeBadge(t.Files, t.Text),
			NeedsCode:        hasInlineURLCode(t.Text),
			HasCode:          hasAnyCodePlaceholder(t.Text),
		})
	}
	return out
}

func (a *App) exportTemplatesZip(w io.Writer) error {
	a.mu.RLock()
	items := make([]TemplateItem, len(a.templates))
	copy(items, a.templates)
	snips := make([]SnippetItem, len(a.snippets))
	copy(snips, a.snippets)
	a.mu.RUnlock()

	zw := zip.NewWriter(w)
	defer zw.Close()

	metaBytes, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return err
	}
	mw, err := zw.Create("templates.json")
	if err != nil {
		return err
	}
	if _, err := mw.Write(metaBytes); err != nil {
		return err
	}

	if len(snips) > 0 {
		if sb, err := json.MarshalIndent(snips, "", "  "); err == nil {
			if sw, err := zw.Create("snippets.json"); err == nil {
				_, _ = sw.Write(sb)
			}
		}
	}

	for _, t := range items {
		dir := a.templateFilesDir(t.ID)
		for _, fn := range t.Files {
			data, err := os.ReadFile(filepath.Join(dir, fn))
			if err != nil {
				continue
			}
			fw, err := zw.Create("templates/" + t.ID + "/" + fn)
			if err != nil {
				return err
			}
			if _, err := fw.Write(data); err != nil {
				return err
			}
		}
	}
	return zw.Close()
}

type stepSortTuple struct {
	hasNum bool
	nums   []int
	suffix string
	raw    string
}

func parseStepSortKey(name string) stepSortTuple {
	m := reStepNumber.FindStringSubmatch(name)
	if len(m) == 0 {
		return stepSortTuple{hasNum: false, raw: strings.ToLower(name)}
	}
	parts := strings.Split(m[1], ".")
	nums := make([]int, 0, len(parts))
	for _, p := range parts {
		n, _ := strconv.Atoi(p)
		nums = append(nums, n)
	}
	return stepSortTuple{
		hasNum: true,
		nums:   nums,
		suffix: strings.ToLower(m[2]),
		raw:    strings.ToLower(name),
	}
}

func compareStepNames(a, b string) bool {
	ka := parseStepSortKey(a)
	kb := parseStepSortKey(b)
	if ka.hasNum != kb.hasNum {
		return ka.hasNum
	}
	if ka.hasNum {
		minLen := len(ka.nums)
		if len(kb.nums) < minLen {
			minLen = len(kb.nums)
		}
		for i := 0; i < minLen; i++ {
			if ka.nums[i] != kb.nums[i] {
				return ka.nums[i] < kb.nums[i]
			}
		}
		if len(ka.nums) != len(kb.nums) {
			return len(ka.nums) < len(kb.nums)
		}
		if ka.suffix != kb.suffix {
			return ka.suffix < kb.suffix
		}
	}
	return ka.raw < kb.raw
}

func (a *App) importTemplatesZip(zipBytes []byte, mode string) (int, error) {
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return 0, fmt.Errorf("не удалось открыть ZIP-архив: %w", err)
	}

	// Check if native templates.json or snippets.json exists
	var metaFile *zip.File
	var snipsFile *zip.File
	for _, f := range zr.File {
		clean := strings.TrimPrefix(strings.ReplaceAll(f.Name, "\\", "/"), "./")
		if clean == "templates.json" {
			metaFile = f
		} else if clean == "snippets.json" {
			snipsFile = f
		}
	}

	var imported []TemplateItem
	fileDataMap := map[string]map[string][]byte{} // templateID -> filename -> bytes

	if metaFile != nil {
		rc, err := metaFile.Open()
		if err != nil {
			return 0, err
		}
		rawMeta, err := io.ReadAll(io.LimitReader(rc, 10<<20))
		rc.Close()
		if err != nil {
			return 0, err
		}
		if err := json.Unmarshal(rawMeta, &imported); err != nil {
			return 0, fmt.Errorf("неверный формат templates.json: %w", err)
		}
		// Map old IDs to fresh IDs if merging
		idMap := map[string]string{}
		for i := range imported {
			oldID := imported[i].ID
			newID := oldID
			if mode == "merge" || !safeID(newID) {
				newID = newRandomID()
			}
			idMap[oldID] = newID
			imported[i].ID = newID
			fileDataMap[newID] = map[string][]byte{}
		}
		for _, f := range zr.File {
			if f.FileInfo().IsDir() {
				continue
			}
			norm := strings.TrimPrefix(strings.ReplaceAll(f.Name, "\\", "/"), "./")
			if !strings.HasPrefix(norm, "templates/") {
				continue
			}
			parts := strings.Split(norm, "/")
			if len(parts) < 3 {
				continue
			}
			oldID := parts[1]
			newID, ok := idMap[oldID]
			if !ok {
				continue
			}
			fn := sanitizeFilename(parts[len(parts)-1])
			if fn == "" || strings.HasPrefix(fn, ".") {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				continue
			}
			b, err := io.ReadAll(io.LimitReader(rc, 64<<20))
			rc.Close()
			if err == nil {
				fileDataMap[newID][fn] = b
			}
		}
	} else {
		// Folder-based import (e.g. zipped "мах - сообщения" folder!)
		type folderAcc struct {
			texts []string
			files map[string][]byte
			order []string
		}
		folders := map[string]*folderAcc{}

		// Detect common single top-level wrapper folder (e.g. "мах - сообщения/1 — Приветствие/...")
		topDirs := map[string]bool{}
		hasDeep := false
		for _, f := range zr.File {
			norm := strings.Trim(strings.ReplaceAll(f.Name, "\\", "/"), "/")
			if norm == "" || strings.HasPrefix(norm, "__MACOSX") {
				continue
			}
			parts := strings.Split(norm, "/")
			if strings.HasPrefix(parts[len(parts)-1], ".") {
				continue
			}
			topDirs[parts[0]] = true
			if len(parts) >= 3 && !f.FileInfo().IsDir() {
				hasDeep = true
			}
		}
		stripRoot := len(topDirs) == 1 && hasDeep

		for _, f := range zr.File {
			if f.FileInfo().IsDir() {
				continue
			}
			norm := strings.Trim(strings.ReplaceAll(f.Name, "\\", "/"), "/")
			if norm == "" || strings.HasPrefix(norm, "__MACOSX") {
				continue
			}
			parts := strings.Split(norm, "/")
			if stripRoot && len(parts) >= 2 {
				parts = parts[1:]
			}
			if len(parts) < 2 {
				continue
			}
			fn := sanitizeFilename(parts[len(parts)-1])
			if fn == "" || strings.HasPrefix(fn, ".") {
				continue
			}
			folderName := strings.TrimSpace(parts[0])
			if folderName == "" || strings.HasPrefix(folderName, ".") {
				continue
			}
			acc, ok := folders[folderName]
			if !ok {
				acc = &folderAcc{files: map[string][]byte{}}
				folders[folderName] = acc
			}
			rc, err := f.Open()
			if err != nil {
				continue
			}
			b, err := io.ReadAll(io.LimitReader(rc, 64<<20))
			rc.Close()
			if err != nil {
				continue
			}
			ext := strings.ToLower(filepath.Ext(fn))
			if textExts[ext] {
				txt := strings.TrimSpace(strings.TrimPrefix(string(b), "\xef\xbb\xbf"))
				if txt != "" {
					acc.texts = append(acc.texts, txt)
				}
			} else {
				acc.files[fn] = b
				acc.order = append(acc.order, fn)
			}
		}

		names := make([]string, 0, len(folders))
		for k := range folders {
			names = append(names, k)
		}
		sort.Slice(names, func(i, j int) bool {
			return compareStepNames(names[i], names[j])
		})

		for _, name := range names {
			acc := folders[name]
			txt := strings.TrimSpace(strings.Join(acc.texts, "\n\n"))
			if txt == "" && len(acc.order) == 0 {
				continue
			}
			sort.Strings(acc.order)
			id := newRandomID()
			imported = append(imported, TemplateItem{
				ID:               id,
				Title:            name,
				Text:             txt,
				Files:            acc.order,
				CheckedByDefault: !hasInlineURLCode(txt),
			})
			fileDataMap[id] = acc.files
		}
	}

	if len(imported) == 0 {
		return 0, errors.New("в архиве не найдено шаблонов")
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if mode == "replace" {
		// Remove old template folders
		for _, old := range a.templates {
			_ = os.RemoveAll(a.templateFilesDir(old.ID))
		}
		a.templates = nil
	}

	for _, item := range imported {
		dir := a.templateFilesDir(item.ID)
		_ = os.MkdirAll(dir, 0o755)
		validFiles := make([]string, 0, len(item.Files))
		fmap := fileDataMap[item.ID]
		for _, fn := range item.Files {
			clean := sanitizeFilename(fn)
			if data, ok := fmap[clean]; ok {
				if err := os.WriteFile(filepath.Join(dir, clean), data, 0o644); err == nil {
					validFiles = append(validFiles, clean)
				}
			}
		}
		item.Files = validFiles
		a.templates = append(a.templates, item)
	}

	if err := a.saveTemplatesLocked(); err != nil {
		return 0, err
	}

	// Optionally import snippets.json if present in the ZIP
	if snipsFile != nil {
		if rc, err := snipsFile.Open(); err == nil {
			rawSnips, err := io.ReadAll(io.LimitReader(rc, 5<<20))
			rc.Close()
			if err == nil {
				var impSnips []SnippetItem
				if json.Unmarshal(rawSnips, &impSnips) == nil && len(impSnips) > 0 {
					if mode == "replace" {
						a.snippets = nil
					}
					existingTrig := map[string]bool{}
					for _, s := range a.snippets {
						existingTrig[strings.ToLower(normalizeTrigger(s.Trigger))] = true
					}
					for _, s := range impSnips {
						trig := normalizeTrigger(s.Trigger)
						if trig == "" || strings.TrimSpace(s.Replacement) == "" {
							continue
						}
						if mode == "merge" && existingTrig[strings.ToLower(trig)] {
							continue
						}
						if s.ID == "" || !safeID(s.ID) || mode == "merge" {
							s.ID = newSnippetID()
						}
						s.Trigger = trig
						a.snippets = append(a.snippets, s)
						existingTrig[strings.ToLower(trig)] = true
					}
					_ = a.saveSnippetsLocked()
				}
			}
		}
	}

	return len(imported), nil
}
