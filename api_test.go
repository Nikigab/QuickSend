package main

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPAPIEndToEnd(t *testing.T) {
	app := &App{
		dataDir:      t.TempDir(),
		sessionToken: "test-token-123",
	}
	app.loadSettings()
	app.loadTemplates()

	srv := httptest.NewServer(app.routes())
	defer srv.Close()

	// 1. Index HTML injects session token
	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "test-token-123") {
		t.Fatalf("index.html failed: status=%d", resp.StatusCode)
	}

	// 2. Unauthorized API request is rejected
	resp, _ = http.Get(srv.URL + "/api/state")
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 without token, got %d", resp.StatusCode)
	}

	// 3. Create template
	req, _ := http.NewRequest("POST", srv.URL+"/api/templates", strings.NewReader(`{"title":"Тест","text":"Ссылка https://site.ru/?id={КОД}","checkedByDefault":true}`))
	req.Header.Set("X-QS-Token", app.sessionToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var createRes struct {
		OK bool   `json:"ok"`
		ID string `json:"id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&createRes)
	resp.Body.Close()
	if !createRes.OK || createRes.ID == "" {
		t.Fatalf("create template failed: %+v", createRes)
	}

	// 4. Upload file to template
	var mb bytes.Buffer
	mw := multipart.NewWriter(&mb)
	fw, _ := mw.CreateFormFile("files", "photo.png")
	_, _ = fw.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a})
	mw.Close()
	req, _ = http.NewRequest("POST", srv.URL+"/api/templates/"+createRes.ID+"/files", &mb)
	req.Header.Set("X-QS-Token", app.sessionToken)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("upload file failed: err=%v status=%v", err, resp)
	}
	resp.Body.Close()

	// 5. Validation blocks sending inline-URL template without code
	req, _ = http.NewRequest("POST", srv.URL+"/api/send", strings.NewReader(`{"selectedIds":["`+createRes.ID+`"],"code":""}`))
	req.Header.Set("X-QS-Token", app.sessionToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when code missing, got %d", resp.StatusCode)
	}

	// 6. Export ZIP works
	req, _ = http.NewRequest("GET", srv.URL+"/api/export-zip?token="+app.sessionToken, nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("export zip failed: err=%v", err)
	}
	zipBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if len(zipBytes) < 100 {
		t.Fatalf("zip unexpectedly small: %d bytes", len(zipBytes))
	}

	// 7. Create & delete snippet (Автозамена)
	req, _ = http.NewRequest("POST", srv.URL+"/api/snippets", strings.NewReader(`{"trigger":"ндз своему","replacement":"Добрый день! Не удалось дозвониться.","enabled":true}`))
	req.Header.Set("X-QS-Token", app.sessionToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("create snippet failed: err=%v status=%v", err, resp)
	}
	var snRes struct {
		OK       bool          `json:"ok"`
		ID       string        `json:"id"`
		Snippets []SnippetItem `json:"snippets"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&snRes)
	resp.Body.Close()
	if !snRes.OK || snRes.ID == "" {
		t.Fatalf("unexpected snippet response: %+v", snRes)
	}

	req, _ = http.NewRequest("DELETE", srv.URL+"/api/snippets/"+snRes.ID, nil)
	req.Header.Set("X-QS-Token", app.sessionToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("delete snippet failed: err=%v status=%v", err, resp)
	}
	resp.Body.Close()
}
