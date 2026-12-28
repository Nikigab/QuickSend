package main

import (
	"bytes"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed web/*
var embeddedWeb embed.FS

const (
	AppVersion = "1.2.1"
	AppTitle   = "БыстраяОтправка — QuickSend"
	GitHubRepo = "Nikigab/QuickSend"
)

type TargetWindowInfo struct {
	HWND    uintptr `json:"-"`
	PID     uint32  `json:"pid"`
	Title   string  `json:"title"`
	Process string  `json:"process"`
	Label   string  `json:"label"`
	Valid   bool    `json:"valid"`
}

type SendStepPayload struct {
	ID    string
	Title string
	Text  string
	Files []string // absolute file paths
}

type SendStatus struct {
	Running      bool   `json:"running"`
	Current      int    `json:"current"`
	Total        int    `json:"total"`
	CurrentTitle string `json:"currentTitle"`
	LastMessage  string `json:"lastMessage"`
	LastError    string `json:"lastError"`
	LastSuccess  bool   `json:"lastSuccess"`
	Seq          int64  `json:"seq"`
}

type UpdateCheckResult struct {
	CurrentVersion string `json:"currentVersion"`
	LatestVersion  string `json:"latestVersion"`
	Available      bool   `json:"available"`
	URL            string `json:"url"`
	DownloadURL    string `json:"downloadUrl"`
	Notes          string `json:"notes"`
	Error          string `json:"error,omitempty"`
}

type App struct {
	mu           sync.RWMutex
	dataDir      string
	templates    []TemplateItem
	snippets     []SnippetItem
	settings     AppSettings
	sessionToken string
	serverURL    string

	sendMu     sync.Mutex
	sendCancel atomic.Bool
	sendStatus SendStatus
}

func newSessionToken() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func newApp() *App {
	dir := platformDataDir()
	_ = os.MkdirAll(dir, 0o755)
	a := &App{
		dataDir:      dir,
		sessionToken: newSessionToken(),
	}
	a.loadSettings()
	a.loadTemplates()
	a.loadSnippets()
	platformSyncSnippets(a.settings.isSnippetsEnabled(), a.snippets)
	return a
}

func (a *App) checkToken(r *http.Request) bool {
	if r.Header.Get("X-QS-Token") == a.sessionToken {
		return true
	}
	if r.URL.Query().Get("token") == a.sessionToken {
		return true
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && r.URL.Path != "/index.html" {
			http.NotFound(w, r)
			return
		}
		raw, err := embeddedWeb.ReadFile("web/index.html")
		if err != nil {
			http.Error(w, "UI missing", http.StatusInternalServerError)
			return
		}
		html := strings.ReplaceAll(string(raw), "__QS_TOKEN__", a.sessionToken)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(html))
	})

	mux.HandleFunc("/assets/", func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Path)
		raw, err := embeddedWeb.ReadFile("web/" + name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if ct := mime.TypeByExtension(filepath.Ext(name)); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		_, _ = w.Write(raw)
	})

	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		a.mu.RLock()
		tpls := a.buildTemplateDTOsLocked()
		snips := make([]SnippetItem, len(a.snippets))
		copy(snips, a.snippets)
		settings := a.settings
		a.mu.RUnlock()

		a.sendMu.Lock()
		st := a.sendStatus
		a.sendMu.Unlock()

		writeJSON(w, http.StatusOK, map[string]any{
			"version":    AppVersion,
			"repo":       GitHubRepo,
			"platform":   platformName(),
			"dataDir":    a.dataDir,
			"templates":  tpls,
			"snippets":   snips,
			"settings":   settings,
			"target":     platformGetTargetInfo(),
			"sendStatus": st,
		})
	})

	mux.HandleFunc("/api/target", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		writeJSON(w, http.StatusOK, platformGetTargetInfo())
	})

	mux.HandleFunc("/api/file/", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/api/file/")
		parts := strings.SplitN(rest, "/", 2)
		if len(parts) != 2 || !safeID(parts[0]) {
			http.NotFound(w, r)
			return
		}
		fn, err := url.PathUnescape(parts[1])
		if err != nil {
			http.NotFound(w, r)
			return
		}
		clean := sanitizeFilename(fn)
		full := filepath.Join(a.templateFilesDir(parts[0]), clean)
		http.ServeFile(w, r, full)
	})

	mux.HandleFunc("/api/templates", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			ID               string `json:"id"`
			Title            string `json:"title"`
			Text             string `json:"text"`
			CheckedByDefault bool   `json:"checkedByDefault"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Некорректные данные"})
			return
		}
		title := strings.TrimSpace(req.Title)
		if title == "" {
			title = "Новый шаблон"
		}

		a.mu.Lock()
		defer a.mu.Unlock()

		var savedID string
		if req.ID != "" && safeID(req.ID) {
			found := false
			for i := range a.templates {
				if a.templates[i].ID == req.ID {
					a.templates[i].Title = title
					a.templates[i].Text = req.Text
					a.templates[i].CheckedByDefault = req.CheckedByDefault
					found = true
					savedID = req.ID
					break
				}
			}
			if !found {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "Шаблон не найден"})
				return
			}
		} else {
			savedID = newRandomID()
			_ = os.MkdirAll(a.templateFilesDir(savedID), 0o755)
			a.templates = append(a.templates, TemplateItem{
				ID:               savedID,
				Title:            title,
				Text:             req.Text,
				Files:            []string{},
				CheckedByDefault: req.CheckedByDefault,
				Order:            len(a.templates),
			})
		}

		if err := a.saveTemplatesLocked(); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"id":        savedID,
			"templates": a.buildTemplateDTOsLocked(),
		})
	})

	mux.HandleFunc("/api/templates/reorder", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Order []string `json:"order"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Некорректный порядок"})
			return
		}

		a.mu.Lock()
		defer a.mu.Unlock()

		byID := map[string]TemplateItem{}
		for _, t := range a.templates {
			byID[t.ID] = t
		}
		reordered := make([]TemplateItem, 0, len(a.templates))
		used := map[string]bool{}
		for _, id := range req.Order {
			if item, ok := byID[id]; ok && !used[id] {
				reordered = append(reordered, item)
				used[id] = true
			}
		}
		for _, t := range a.templates {
			if !used[t.ID] {
				reordered = append(reordered, t)
			}
		}
		a.templates = reordered
		_ = a.saveTemplatesLocked()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"templates": a.buildTemplateDTOsLocked(),
		})
	})

	mux.HandleFunc("/api/templates/", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/api/templates/")
		parts := strings.Split(rest, "/")
		if len(parts) == 0 || !safeID(parts[0]) {
			http.NotFound(w, r)
			return
		}
		id := parts[0]

		// DELETE /api/templates/{id}
		if len(parts) == 1 && r.Method == http.MethodDelete {
			a.mu.Lock()
			defer a.mu.Unlock()
			idx := -1
			for i, t := range a.templates {
				if t.ID == id {
					idx = i
					break
				}
			}
			if idx < 0 {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "Шаблон не найден"})
				return
			}
			a.templates = append(a.templates[:idx], a.templates[idx+1:]...)
			_ = os.RemoveAll(a.templateFilesDir(id))
			_ = a.saveTemplatesLocked()
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":        true,
				"templates": a.buildTemplateDTOsLocked(),
			})
			return
		}

		// POST /api/templates/{id}/duplicate
		if len(parts) == 2 && parts[1] == "duplicate" && r.Method == http.MethodPost {
			a.mu.Lock()
			defer a.mu.Unlock()
			idx := -1
			for i, t := range a.templates {
				if t.ID == id {
					idx = i
					break
				}
			}
			if idx < 0 {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "Шаблон не найден"})
				return
			}
			src := a.templates[idx]
			newID := newRandomID()
			srcDir := a.templateFilesDir(src.ID)
			dstDir := a.templateFilesDir(newID)
			_ = os.MkdirAll(dstDir, 0o755)
			copiedFiles := make([]string, 0, len(src.Files))
			for _, fn := range src.Files {
				if b, err := os.ReadFile(filepath.Join(srcDir, fn)); err == nil {
					if err := os.WriteFile(filepath.Join(dstDir, fn), b, 0o644); err == nil {
						copiedFiles = append(copiedFiles, fn)
					}
				}
			}
			dup := TemplateItem{
				ID:               newID,
				Title:            src.Title + " (копия)",
				Text:             src.Text,
				Files:            copiedFiles,
				CheckedByDefault: src.CheckedByDefault,
			}
			// Insert right after original
			a.templates = append(a.templates[:idx+1], append([]TemplateItem{dup}, a.templates[idx+1:]...)...)
			_ = a.saveTemplatesLocked()
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":        true,
				"id":        newID,
				"templates": a.buildTemplateDTOsLocked(),
			})
			return
		}

		// POST /api/templates/{id}/files
		if len(parts) == 2 && parts[1] == "files" && r.Method == http.MethodPost {
			if err := r.ParseMultipartForm(32 << 20); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Ошибка загрузки файлов"})
				return
			}
			fhs := r.MultipartForm.File["files"]
			if len(fhs) == 0 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Файлы не выбраны"})
				return
			}

			a.mu.Lock()
			defer a.mu.Unlock()
			idx := -1
			for i, t := range a.templates {
				if t.ID == id {
					idx = i
					break
				}
			}
			if idx < 0 {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "Шаблон не найден"})
				return
			}

			dir := a.templateFilesDir(id)
			_ = os.MkdirAll(dir, 0o755)
			existing := map[string]bool{}
			for _, fn := range a.templates[idx].Files {
				existing[strings.ToLower(fn)] = true
			}

			for _, fh := range fhs {
				src, err := fh.Open()
				if err != nil {
					continue
				}
				base := sanitizeFilename(fh.Filename)
				ext := filepath.Ext(base)
				stem := strings.TrimSuffix(base, ext)
				candidate := base
				for n := 2; existing[strings.ToLower(candidate)]; n++ {
					candidate = fmt.Sprintf("%s_%d%s", stem, n, ext)
				}
				dstPath := filepath.Join(dir, candidate)
				dst, err := os.Create(dstPath)
				if err != nil {
					src.Close()
					continue
				}
				_, copyErr := io.Copy(dst, io.LimitReader(src, 512<<20))
				dst.Close()
				src.Close()
				if copyErr == nil {
					a.templates[idx].Files = append(a.templates[idx].Files, candidate)
					existing[strings.ToLower(candidate)] = true
				}
			}
			_ = a.saveTemplatesLocked()
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":        true,
				"templates": a.buildTemplateDTOsLocked(),
			})
			return
		}

		// DELETE /api/templates/{id}/files/{name}
		if len(parts) == 3 && parts[1] == "files" && r.Method == http.MethodDelete {
			fn, err := url.PathUnescape(parts[2])
			if err != nil {
				http.NotFound(w, r)
				return
			}
			clean := sanitizeFilename(fn)

			a.mu.Lock()
			defer a.mu.Unlock()
			idx := -1
			for i, t := range a.templates {
				if t.ID == id {
					idx = i
					break
				}
			}
			if idx < 0 {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "Шаблон не найден"})
				return
			}
			kept := make([]string, 0, len(a.templates[idx].Files))
			for _, existing := range a.templates[idx].Files {
				if existing != clean {
					kept = append(kept, existing)
				}
			}
			a.templates[idx].Files = kept
			_ = os.Remove(filepath.Join(a.templateFilesDir(id), clean))
			_ = a.saveTemplatesLocked()
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":        true,
				"templates": a.buildTemplateDTOsLocked(),
			})
			return
		}

		http.NotFound(w, r)
	})

	mux.HandleFunc("/api/send", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			SelectedIDs []string `json:"selectedIds"`
			Code        string   `json:"code"`
			Name        string   `json:"name"`
			Date        string   `json:"date"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Некорректный запрос"})
			return
		}
		if err := a.startSending(req.SelectedIDs, TemplateVars{
			Code: req.Code,
			Name: req.Name,
			Date: req.Date,
		}); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/send/cancel", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		a.sendCancel.Store(true)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/send/status", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		a.sendMu.Lock()
		st := a.sendStatus
		a.sendMu.Unlock()
		writeJSON(w, http.StatusOK, st)
	})

	mux.HandleFunc("/api/snippets", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			ID          string `json:"id"`
			Trigger     string `json:"trigger"`
			Replacement string `json:"replacement"`
			Enabled     bool   `json:"enabled"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Некорректные данные"})
			return
		}
		trig := normalizeTrigger(req.Trigger)
		if trig == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Введите сокращение (триггер)"})
			return
		}
		if strings.TrimSpace(req.Replacement) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Введите полный текст замены"})
			return
		}

		a.mu.Lock()
		defer a.mu.Unlock()

		// Prevent duplicate trigger
		for _, existing := range a.snippets {
			if existing.ID != req.ID && strings.EqualFold(normalizeTrigger(existing.Trigger), trig) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Такое сокращение уже существует"})
				return
			}
		}

		var savedID string
		if req.ID != "" && safeID(req.ID) {
			found := false
			for i := range a.snippets {
				if a.snippets[i].ID == req.ID {
					a.snippets[i].Trigger = trig
					a.snippets[i].Replacement = req.Replacement
					a.snippets[i].Enabled = req.Enabled
					savedID = req.ID
					found = true
					break
				}
			}
			if !found {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "Сокращение не найдено"})
				return
			}
		} else {
			savedID = newSnippetID()
			a.snippets = append(a.snippets, SnippetItem{
				ID:          savedID,
				Trigger:     trig,
				Replacement: req.Replacement,
				Enabled:     req.Enabled,
			})
		}
		if err := a.saveSnippetsLocked(); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		snips := make([]SnippetItem, len(a.snippets))
		copy(snips, a.snippets)
		en := a.settings.isSnippetsEnabled()
		platformSyncSnippets(en, snips)

		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"id":       savedID,
			"snippets": snips,
		})
	})

	mux.HandleFunc("/api/snippets/", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/snippets/")
		if !safeID(id) || r.Method != http.MethodDelete {
			http.NotFound(w, r)
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		idx := -1
		for i, s := range a.snippets {
			if s.ID == id {
				idx = i
				break
			}
		}
		if idx < 0 {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "Сокращение не найдено"})
			return
		}
		a.snippets = append(a.snippets[:idx], a.snippets[idx+1:]...)
		_ = a.saveSnippetsLocked()
		snips := make([]SnippetItem, len(a.snippets))
		copy(snips, a.snippets)
		platformSyncSnippets(a.settings.isSnippetsEnabled(), snips)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"snippets": snips,
		})
	})

	mux.HandleFunc("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req AppSettings
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Некорректные настройки"})
			return
		}
		if req.Hotkey == "" {
			req.Hotkey = "Alt+Q"
		}
		if req.Speed != "fast" && req.Speed != "standard" && req.Speed != "safe" {
			req.Speed = "standard"
		}
		if req.SendKey != "enter" && req.SendKey != "ctrl_enter" {
			req.SendKey = "enter"
		}
		if req.Theme != "dark" && req.Theme != "light" {
			req.Theme = "dark"
		}
		if strings.TrimSpace(req.CodeLabel) == "" {
			req.CodeLabel = "Код"
		}
		if req.SnippetsEnabled == nil {
			req.SnippetsEnabled = boolPtr(true)
		}

		a.mu.Lock()
		a.settings = req
		err := a.saveSettingsLocked()
		snips := make([]SnippetItem, len(a.snippets))
		copy(snips, a.snippets)
		a.mu.Unlock()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		platformApplySettings(req)
		platformSyncSnippets(req.isSnippetsEnabled(), snips)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "settings": req})
	})

	mux.HandleFunc("/api/open-folder", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		_ = os.MkdirAll(a.templatesDir(), 0o755)
		_ = platformOpenFolder(a.templatesDir())
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/export-zip", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		var buf bytes.Buffer
		if err := a.exportTemplatesZip(&buf); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="QuickSend_templates.zip"`)
		w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
		_, _ = w.Write(buf.Bytes())
	})

	mux.HandleFunc("/api/import-zip", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err := r.ParseMultipartForm(128 << 20); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Не удалось прочитать файл"})
			return
		}
		mode := r.FormValue("mode")
		if mode != "replace" && mode != "merge" {
			mode = "merge"
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "ZIP-файл не выбран"})
			return
		}
		defer file.Close()
		raw, err := io.ReadAll(io.LimitReader(file, 128<<20))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Ошибка чтения архива"})
			return
		}
		count, err := a.importTemplatesZip(raw, mode)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		a.mu.RLock()
		tpls := a.buildTemplateDTOsLocked()
		snips := make([]SnippetItem, len(a.snippets))
		copy(snips, a.snippets)
		en := a.settings.isSnippetsEnabled()
		a.mu.RUnlock()
		platformSyncSnippets(en, snips)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"imported":  count,
			"templates": tpls,
			"snippets":  snips,
		})
	})

	mux.HandleFunc("/api/check-update", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		writeJSON(w, http.StatusOK, checkGitHubUpdate())
	})

	mux.HandleFunc("/api/apply-update", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		info := checkGitHubUpdate()
		if info.Error != "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": info.Error})
			return
		}
		if !info.Available || info.DownloadURL == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Новое обновление не найдено"})
			return
		}
		if err := downloadAndApplySelfUpdate(info.DownloadURL); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		go func() {
			time.Sleep(350 * time.Millisecond)
			platformGracefulExit()
		}()
	})

	mux.HandleFunc("/api/open-url", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		var req struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad url"})
			return
		}
		u := strings.TrimSpace(req.URL)
		if !strings.HasPrefix(u, "https://github.com/"+GitHubRepo) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "url not allowed"})
			return
		}
		_ = platformOpenURL(u)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/hide", func(w http.ResponseWriter, r *http.Request) {
		if !a.checkToken(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		platformHideWindow()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	return mux
}

func (a *App) startSending(selectedIDs []string, vars TemplateVars) error {
	a.sendMu.Lock()
	if a.sendStatus.Running {
		a.sendMu.Unlock()
		return fmt.Errorf("отправка уже выполняется")
	}
	a.sendMu.Unlock()

	if len(selectedIDs) == 0 {
		return fmt.Errorf("выберите хотя бы один шаблон")
	}

	target := platformGetTargetInfo()
	if !target.Valid {
		return fmt.Errorf("не выбрано окно мессенджера — сначала откройте нужный чат в Telegram или MAX и нажмите горячую клавишу")
	}

	selSet := map[string]bool{}
	for _, id := range selectedIDs {
		selSet[id] = true
	}

	a.mu.RLock()
	settings := a.settings
	chosen := make([]TemplateItem, 0, len(selectedIDs))
	for _, t := range a.templates {
		if selSet[t.ID] {
			chosen = append(chosen, t)
		}
	}
	a.mu.RUnlock()

	if len(chosen) == 0 {
		return fmt.Errorf("выбранные шаблоны не найдены")
	}

	// Validate required inline URL code
	var missingCode []string
	for _, t := range chosen {
		if hasInlineURLCode(t.Text) && extractRawCode(vars.Code) == "" {
			missingCode = append(missingCode, t.Title)
		}
	}
	if len(missingCode) > 0 {
		return fmt.Errorf("для «%s» нужен код — введите его в поле сверху (ничего не отправлено)", strings.Join(missingCode, ", "))
	}

	steps := make([]SendStepPayload, 0, len(chosen))
	for _, t := range chosen {
		dir := a.templateFilesDir(t.ID)
		absFiles := make([]string, 0, len(t.Files))
		for _, fn := range t.Files {
			full := filepath.Join(dir, fn)
			if abs, err := filepath.Abs(full); err == nil {
				if st, err := os.Stat(abs); err == nil && !st.IsDir() {
					absFiles = append(absFiles, abs)
				}
			}
		}
		finalText := applyTemplateVars(t.Text, vars)
		if finalText == "" && len(absFiles) == 0 {
			continue
		}
		steps = append(steps, SendStepPayload{
			ID:    t.ID,
			Title: t.Title,
			Text:  finalText,
			Files: absFiles,
		})
	}
	if len(steps) == 0 {
		return fmt.Errorf("в выбранных шаблонах нет текста и файлов")
	}

	a.sendCancel.Store(false)
	a.sendMu.Lock()
	a.sendStatus.Running = true
	a.sendStatus.Current = 0
	a.sendStatus.Total = len(steps)
	a.sendStatus.CurrentTitle = steps[0].Title
	a.sendStatus.LastError = ""
	a.sendStatus.LastMessage = ""
	a.sendStatus.LastSuccess = false
	a.sendStatus.Seq++
	a.sendMu.Unlock()

	go func() {
		sent, err := platformRunSend(target, steps, settings, func(idx int, title string) {
			a.sendMu.Lock()
			a.sendStatus.Current = idx
			a.sendStatus.CurrentTitle = title
			a.sendStatus.Seq++
			a.sendMu.Unlock()
		}, func() bool {
			return a.sendCancel.Load()
		})

		a.sendMu.Lock()
		a.sendStatus.Running = false
		a.sendStatus.Current = sent
		if err != nil {
			a.sendStatus.LastError = err.Error()
			a.sendStatus.LastSuccess = false
			a.sendStatus.LastMessage = ""
		} else {
			a.sendStatus.LastError = ""
			a.sendStatus.LastSuccess = true
			a.sendStatus.LastMessage = fmt.Sprintf("Отправлено %d сообщ. → %s", sent, target.Label)
		}
		a.sendStatus.Seq++
		a.sendMu.Unlock()

		if err != nil {
			platformShowWindow()
		}
	}()

	return nil
}

func parseSemverParts(v string) [3]int {
	v = strings.TrimSpace(strings.TrimPrefix(strings.ToLower(v), "v"))
	if idx := strings.IndexAny(v, "-+"); idx >= 0 {
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	var out [3]int
	for i := 0; i < 3 && i < len(parts); i++ {
		if n, err := strconv.Atoi(parts[i]); err == nil && n >= 0 {
			out[i] = n
		}
	}
	return out
}

func isNewerVersion(remoteVer, currentVer string) bool {
	r := parseSemverParts(remoteVer)
	c := parseSemverParts(currentVer)
	for i := 0; i < 3; i++ {
		if r[i] > c[i] {
			return true
		}
		if r[i] < c[i] {
			return false
		}
	}
	return false
}

func checkGitHubUpdate() UpdateCheckResult {
	res := UpdateCheckResult{
		CurrentVersion: AppVersion,
		LatestVersion:  AppVersion,
		URL:            "https://github.com/" + GitHubRepo + "/releases/latest",
	}
	client := &http.Client{Timeout: 8 * time.Second}
	req, err := http.NewRequest("GET", "https://api.github.com/repos/"+GitHubRepo+"/releases/latest", nil)
	if err != nil {
		res.Error = "Некорректный адрес обновлений"
		return res
	}
	req.Header.Set("User-Agent", "QuickSend/"+AppVersion)
	req.Header.Set("Accept", "application/vnd.github+json")

	resp, err := client.Do(req)
	if err != nil {
		res.Error = "Нет связи с GitHub (программа полностью работает и офлайн)"
		return res
	}
	defer resp.Body.Close()

	if resp.StatusCode == 404 {
		res.Notes = "Установлена актуальная версия"
		return res
	}
	if resp.StatusCode != 200 {
		res.Error = fmt.Sprintf("GitHub вернул код %d", resp.StatusCode)
		return res
	}
	var payload struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
		Body    string `json:"body"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		res.Error = "Не удалось разобрать ответ GitHub"
		return res
	}
	if payload.TagName != "" {
		res.LatestVersion = strings.TrimPrefix(payload.TagName, "v")
	}
	if payload.HTMLURL != "" {
		res.URL = payload.HTMLURL
	}
	for _, asset := range payload.Assets {
		if strings.EqualFold(asset.Name, "QuickSend.exe") &&
			strings.HasPrefix(asset.BrowserDownloadURL, "https://github.com/"+GitHubRepo+"/releases/download/") {
			res.DownloadURL = asset.BrowserDownloadURL
			break
		}
	}
	res.Notes = payload.Body
	res.Available = isNewerVersion(res.LatestVersion, AppVersion)
	return res
}

func downloadAndApplySelfUpdate(downloadURL string) error {
	if !strings.HasPrefix(downloadURL, "https://github.com/"+GitHubRepo+"/releases/download/") {
		return fmt.Errorf("недоверенная ссылка обновления")
	}
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("не удалось определить путь программы")
	}
	exePath, _ = filepath.Abs(exePath)

	newPath := filepath.Join(filepath.Dir(exePath), "QuickSend.exe.new")
	f, err := os.Create(newPath)
	if err != nil {
		newPath = filepath.Join(os.TempDir(), fmt.Sprintf("QuickSend_update_%d.exe", os.Getpid()))
		f, err = os.Create(newPath)
		if err != nil {
			return fmt.Errorf("нет прав для сохранения обновления: %w", err)
		}
	}

	client := &http.Client{Timeout: 2 * time.Minute}
	req, err := http.NewRequest("GET", downloadURL, nil)
	if err != nil {
		f.Close()
		_ = os.Remove(newPath)
		return err
	}
	req.Header.Set("User-Agent", "QuickSend/"+AppVersion)

	resp, err := client.Do(req)
	if err != nil {
		f.Close()
		_ = os.Remove(newPath)
		return fmt.Errorf("не удалось скачать обновление: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		f.Close()
		_ = os.Remove(newPath)
		return fmt.Errorf("GitHub вернул код %d при скачивании", resp.StatusCode)
	}

	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, 100<<20))
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil || n < 1<<20 {
		_ = os.Remove(newPath)
		return fmt.Errorf("файл обновления скачался не полностью")
	}

	// Verify PE header ("MZ") before applying
	hdr := make([]byte, 2)
	if rf, err := os.Open(newPath); err == nil {
		_, _ = rf.Read(hdr)
		rf.Close()
	}
	if !platformVerifyUpdateBinary(hdr) {
		_ = os.Remove(newPath)
		return fmt.Errorf("скачанный файл повреждён или не является программой Windows")
	}

	return platformLaunchUpdaterScript(exePath, newPath)
}

func (a *App) startHTTPServer() (string, error) {
	bindAddr := "127.0.0.1:0"
	if p := strings.TrimSpace(os.Getenv("QUICKSEND_PORT")); p != "" {
		bindAddr = "127.0.0.1:" + p
	}
	ln, err := net.Listen("tcp", bindAddr)
	if err != nil {
		return "", err
	}
	srv := &http.Server{
		Handler:           a.routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	addr := "http://" + ln.Addr().String()
	a.serverURL = addr
	return addr, nil
}

func main() {
	if !platformAcquireSingleInstance() {
		return
	}
	app := newApp()
	url, err := app.startHTTPServer()
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to start local server: %v\n", err)
		os.Exit(1)
	}
	platformRunUI(app, url)
}
