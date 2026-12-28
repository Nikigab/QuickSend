package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

type SnippetItem struct {
	ID          string `json:"id"`
	Trigger     string `json:"trigger"`
	Replacement string `json:"replacement"`
	Enabled     bool   `json:"enabled"`
}

func newSnippetID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "snp_" + hex.EncodeToString(b[:])
}

func (a *App) snippetsJSONPath() string {
	return filepath.Join(a.dataDir, "snippets.json")
}

func (a *App) loadSnippets() {
	data, err := os.ReadFile(a.snippetsJSONPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			a.seedExampleSnippetsLocked()
			return
		}
		a.snippets = []SnippetItem{}
		return
	}
	var items []SnippetItem
	if err := json.Unmarshal(data, &items); err != nil {
		a.snippets = []SnippetItem{}
		return
	}
	a.snippets = items
}

func (a *App) seedExampleSnippetsLocked() {
	a.snippets = []SnippetItem{
		{
			ID:          "snp_example_1",
			Trigger:     "дд",
			Replacement: "Добрый день! Подскажите, пожалуйста, удобно сейчас пообщаться?",
			Enabled:     true,
		},
	}
	_ = a.saveSnippetsLocked()
}

func (a *App) saveSnippetsLocked() error {
	_ = os.MkdirAll(a.dataDir, 0o755)
	data, err := json.MarshalIndent(a.snippets, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(a.snippetsJSONPath(), data, 0o644)
}

func normalizeTrigger(s string) string {
	// Collapse outer whitespace, keep internal spaces so multi-word triggers like "ндз своему" work
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", " "))
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

// matchSnippetTail checks whether the typed rune buffer ends with any enabled snippet trigger
// (case-insensitive) at a valid word boundary. Returns the longest matching snippet and its rune length.
func matchSnippetTail(buf []rune, snippets []SnippetItem) (SnippetItem, int, bool) {
	if len(buf) == 0 || len(snippets) == 0 {
		return SnippetItem{}, 0, false
	}

	// Build lowercase version of buffer with 1:1 rune mapping
	lowBuf := make([]rune, len(buf))
	for i, r := range buf {
		lowBuf[i] = unicode.ToLower(r)
	}

	var best SnippetItem
	bestLen := 0

	for _, s := range snippets {
		if !s.Enabled {
			continue
		}
		trig := normalizeTrigger(s.Trigger)
		if trig == "" || s.Replacement == "" {
			continue
		}
		trigRunes := []rune(strings.ToLower(trig))
		tLen := len(trigRunes)
		if tLen == 0 || tLen > len(lowBuf) || tLen <= bestLen {
			continue
		}

		start := len(lowBuf) - tLen
		// Word-boundary check: if trigger starts with a word char, preceding char must NOT be a word char
		if start > 0 && isWordRune(trigRunes[0]) && isWordRune(lowBuf[start-1]) {
			continue
		}

		matched := true
		for i := 0; i < tLen; i++ {
			if lowBuf[start+i] != trigRunes[i] {
				matched = false
				break
			}
		}
		if matched {
			best = s
			bestLen = tLen
		}
	}

	if bestLen == 0 {
		return SnippetItem{}, 0, false
	}
	return best, bestLen, true
}
