//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

func platformName() string {
	return runtime.GOOS
}

func platformDataDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "Application Support", "QuickSend")
}

func platformAcquireSingleInstance() bool {
	return true
}

func platformOpenURL(u string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", u).Start()
	}
	return exec.Command("xdg-open", u).Start()
}

func platformOpenFolder(dir string) error {
	return platformOpenURL(dir)
}

func platformApplySettings(s AppSettings) {}

func platformSyncSnippets(enabled bool, items []SnippetItem) {}

func platformVerifyUpdateBinary(hdr []byte) bool {
	return len(hdr) >= 2 && hdr[0] == 'M' && hdr[1] == 'Z'
}

func platformLaunchUpdaterScript(exePath, newPath string) error {
	return fmt.Errorf("автообновление доступно в Windows-версии")
}

func platformGracefulExit() {}

func platformGetTargetInfo() TargetWindowInfo {
	return TargetWindowInfo{
		PID:     99999,
		Title:   "Демо-чат (тестовый режим)",
		Process: "Telegram",
		Label:   "Telegram · Демо-чат",
		Valid:   true,
	}
}

func platformShowWindow() {}
func platformHideWindow() {}

func platformRunSend(
	target TargetWindowInfo,
	steps []SendStepPayload,
	settings AppSettings,
	onProgress func(idx int, title string),
	isCancelled func() bool,
) (int, error) {
	for i, s := range steps {
		if isCancelled() {
			return i, fmt.Errorf("остановлено (ушло %d из %d)", i, len(steps))
		}
		onProgress(i+1, s.Title)
		time.Sleep(250 * time.Millisecond)
	}
	return len(steps), nil
}

func platformRunUI(app *App, url string) {
	fmt.Printf("QuickSend dev server running at %s\n", url)
	select {}
}
