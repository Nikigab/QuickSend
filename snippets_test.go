package main

import "testing"

func TestMatchSnippetTail(t *testing.T) {
	snips := []SnippetItem{
		{ID: "1", Trigger: "дд", Replacement: "Добрый день!", Enabled: true},
		{ID: "2", Trigger: "ндз своему", Replacement: "Не удалось до вас дозвониться, перезвоните пожалуйста.", Enabled: true},
		{ID: "3", Trigger: "ндз", Replacement: "Недозвон", Enabled: true},
		{ID: "4", Trigger: "выкл", Replacement: "Не должно сработать", Enabled: false},
	}

	// 1. Multi-word Cyrillic trigger matches cleanly
	s, n, ok := matchSnippetTail([]rune("ндз своему"), snips)
	if !ok || s.ID != "2" || n != 10 {
		t.Fatalf("expected multi-word match id=2 len=10, got ok=%v id=%q len=%d", ok, s.ID, n)
	}

	// 2. Case-insensitive match after previous words
	s, n, ok = matchSnippetTail([]rune("Привет, НДЗ СВОЕМУ"), snips)
	if !ok || s.ID != "2" || n != 10 {
		t.Fatalf("expected case-insensitive match id=2, got ok=%v id=%q len=%d", ok, s.ID, n)
	}

	// 3. Word-boundary protection: "поддержка" ending in "дд" should NOT match
	if _, _, ok := matchSnippetTail([]rune("подд"), snips); ok {
		t.Fatalf("should NOT match mid-word 'подд'")
	}

	// 4. Standalone "дд" after punctuation matches
	s, n, ok = matchSnippetTail([]rune("Привет! дд"), snips)
	if !ok || s.ID != "1" || n != 2 {
		t.Fatalf("expected match id=1 len=2, got ok=%v id=%q len=%d", ok, s.ID, n)
	}

	// 5. Disabled snippet does not match
	if _, _, ok := matchSnippetTail([]rune("выкл"), snips); ok {
		t.Fatalf("disabled snippet should not match")
	}
}
