// Command claude-account-switcher is a tray tool for the Claude desktop app.
// It switches the app between signed-in accounts without signing in again,
// keeps Claude Code chats visible in every account and shows plan usage.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"

	"fyne.io/systray"
)

var version = "0.5.0"

func main() {
	// The dialog processes started by askInDialogProcess.
	if len(os.Args) == 2 && os.Args[1] == resumeFlag {
		os.Exit(runResumeDialog())
	}
	if len(os.Args) == 2 && os.Args[1] == thresholdFlag {
		os.Exit(runThresholdDialog())
	}
	status := flag.Bool("status", false, "print accounts and usage, then exit")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}

	// The home folder, because the Store app redirects AppData for everything
	// it starts but leaves the home folder alone.
	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatal(err)
	}
	dir := filepath.Join(home, ".claude-account-switcher")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Fatal(err)
	}
	closeLog := setupLog(filepath.Join(dir, "switcher.log"), *status)
	defer closeLog()
	s := newSwitcher(dir)
	language = chooseLanguage(s.st.Language, systemLanguages())

	if *status {
		printStatus(s)
		return
	}

	if relaunchOutsideDesktop(dir) {
		return
	}

	lock, ok := lockInstance(instancePort, dir)
	if !ok {
		return
	}
	defer lock.Close()
	secret := writeInstanceSecret(dir)
	defer removeInstanceSecret(dir)
	go removeReplaced()

	log.Printf("Claude Switch %s, app data in %s, language %s", version, claudeDesktop().dir, language)
	t := &tray{s: s, updates: make(chan struct{}, 1)}
	// When a newer version starts, a running switch finishes first and no new
	// one begins before this one quits.
	go serveInstance(lock, secret, func() {
		t.s.drain()
		systray.Quit()
	})
	systray.Run(t.onReady, func() {})
}

// setupLog writes to switcher.log and starts it over once it passes 1 MB.
// A tray app has no usable stderr on Windows, so only -status also prints there.
func setupLog(path string, console bool) func() {
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if info, err := os.Stat(path); err == nil && info.Size() > 1<<20 {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return func() {}
	}
	_ = debug.SetCrashOutput(f, debug.CrashOptions{})
	if console {
		log.SetOutput(io.MultiWriter(f, os.Stderr))
	} else {
		log.SetOutput(f)
	}
	return func() {
		_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
		_ = f.Close()
	}
}

// printStatus checks once and prints what the menu would show. It only reports:
// a switch that is due is left to the tray.
func printStatus(s *switcher) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s.check(ctx)
	snap := s.snapshot()
	if len(snap.Accounts) == 0 {
		fmt.Println(tr("no accounts yet, sign in to Claude", "还没有账号，请先在 Claude 中登录"))
	}
	for _, a := range snap.Accounts {
		mark := " "
		if a.UUID == snap.Active {
			mark = "*"
		}
		fmt.Printf("%s %s  %s\n", mark, a.label(), usageText(a, snap.Threshold, time.Now()))
	}
}
