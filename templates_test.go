package main

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractRawCode(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"123456", "123456"},
		{"  123 456 ", "123456"},
		{"Код партнёра: 123 456", "123456"},
		{"Код: 98765", "98765"},
		{"code: AB-12", "AB-12"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := extractRawCode(tc.in); got != tc.want {
			t.Errorf("extractRawCode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestApplyCodeToText(t *testing.T) {
	// 1. Inline URL with {КОД}
	txt := "Переходите в бот:\nhttps://example.com/example_bot?start=newpartner_{КОД}"
	got := applyCodeToText(txt, "Код партнёра: 777 888")
	want := "Переходите в бот:\nhttps://example.com/example_bot?start=newpartner_777888"
	if got != want {
		t.Fatalf("inline URL mismatch:\ngot:  %q\nwant: %q", got, want)
	}

	// 2. Inline URL legacy newpartner_ without placeholder
	txt2 := "Ссылка: https://example.com/example_bot?start=newpartner_"
	got2 := applyCodeToText(txt2, "555111")
	want2 := "Ссылка: https://example.com/example_bot?start=newpartner_555111"
	if got2 != want2 {
		t.Fatalf("legacy URL mismatch:\ngot:  %q\nwant: %q", got2, want2)
	}

	// 3. Standalone code line skipped when empty
	txt3 := "Сайт: https://example.com\nКод партнёра: {КОД}\nУдачи!"
	got3 := applyCodeToText(txt3, "")
	want3 := "Сайт: https://example.com\nУдачи!"
	if got3 != want3 {
		t.Fatalf("empty standalone code mismatch:\ngot:  %q\nwant: %q", got3, want3)
	}

	// 4. Standalone code line deduplicates "Код партнёра:"
	got4 := applyCodeToText(txt3, "Код партнёра: 444555")
	want4 := "Сайт: https://example.com\nКод партнёра: 444555\nУдачи!"
	if got4 != want4 {
		t.Fatalf("dedup standalone code mismatch:\ngot:  %q\nwant: %q", got4, want4)
	}

	// 5. Combined {ИМЯ}, {КОД}, {ДАТА}
	txt5 := "{ИМЯ}!\nПерейдите: https://example.com\nКОД {КОД}\nСвяжусь с вами {ДАТА}."
	got5 := applyTemplateVars(txt5, TemplateVars{
		Name: "Ахмад",
		Code: "ZOF46368784",
		Date: "28.12 с 15:00 до 16:00",
	})
	want5 := "Ахмад!\nПерейдите: https://example.com\nКОД ZOF46368784\nСвяжусь с вами 28.12 с 15:00 до 16:00."
	if got5 != want5 {
		t.Fatalf("combined vars mismatch:\ngot:  %q\nwant: %q", got5, want5)
	}

	// 6. Empty {ИМЯ} cleanly drops standalone "{ИМЯ}!" line
	got6 := applyTemplateVars(txt5, TemplateVars{Code: "ZOF46368784", Date: "29.12"})
	want6 := "Перейдите: https://example.com\nКОД ZOF46368784\nСвяжусь с вами 29.12."
	if got6 != want6 {
		t.Fatalf("empty name mismatch:\ngot:  %q\nwant: %q", got6, want6)
	}
}

func TestZipExportAndFolderImport(t *testing.T) {
	tmp := t.TempDir()
	app := &App{dataDir: tmp}
	app.loadSettings()
	app.loadTemplates()

	if len(app.templates) != 2 {
		t.Fatalf("expected 2 seeded templates, got %d", len(app.templates))
	}

	// Export ZIP
	var buf bytes.Buffer
	if err := app.exportTemplatesZip(&buf); err != nil {
		t.Fatalf("export failed: %v", err)
	}

	// Import into fresh app
	tmp2 := t.TempDir()
	app2 := &App{dataDir: tmp2}
	app2.loadSettings()
	n, err := app2.importTemplatesZip(buf.Bytes(), "replace")
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if n != 2 {
		t.Fatalf("expected 2 imported, got %d", n)
	}
	if len(app2.templates) != 2 || len(app2.templates[1].Files) != 1 {
		t.Fatalf("expected file preserved on import: %+v", app2.templates)
	}
	if _, err := os.Stat(filepath.Join(app2.templateFilesDir(app2.templates[1].ID), app2.templates[1].Files[0])); err != nil {
		t.Fatalf("imported image missing on disk: %v", err)
	}

	// Folder-based ZIP import (like zipped "мах - сообщения")
	var fbuf bytes.Buffer
	zw := zip.NewWriter(&fbuf)
	w1, _ := zw.Create("пакет/1 — Привет/текст.txt")
	_, _ = w1.Write([]byte("Привет! Код: {КОД}"))
	w2, _ := zw.Create("пакет/2 — Фото/описание.txt")
	_, _ = w2.Write([]byte("Смотрите фото"))
	w3, _ := zw.Create("пакет/2 — Фото/pic.png")
	_, _ = w3.Write([]byte{0x89, 'P', 'N', 'G'})
	_ = zw.Close()

	n2, err := app2.importTemplatesZip(fbuf.Bytes(), "replace")
	if err != nil {
		t.Fatalf("folder zip import failed: %v", err)
	}
	if n2 != 2 {
		t.Fatalf("expected 2 folder templates, got %d", n2)
	}
	if !strings.HasPrefix(app2.templates[0].Title, "1") || !strings.HasPrefix(app2.templates[1].Title, "2") {
		t.Fatalf("unexpected sort order: %+v", app2.templates)
	}
}
