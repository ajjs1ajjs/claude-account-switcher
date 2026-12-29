// Command claude-account-switcher is a tray tool for the Claude desktop app.
// It switches the app between signed-in accounts without signing in again,
// keeps Claude Code chats visible in every account and shows plan usage.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	"fyne.io/systray"
)

var version = "0.8.0"

func main() {
	// The dialog processes started by askInDialogProcess.
	if len(os.Args) == 2 && os.Args[1] == resumeFlag {
		os.Exit(runResumeDialog())
	}
	if len(os.Args) == 2 && os.Args[1] == settingsFlag {
		os.Exit(runSettingsDialog())
	}
	status := flag.Bool("status", false, "print accounts and usage, then exit")
	asJSON := flag.Bool("json", false, "with -status, print JSON output")
	switchTarget := flag.String("switch", "", "switch to an account matching UUID, email, alias, or name, then exit")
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
	cliMode := *status || *switchTarget != ""
	closeLog := setupLog(filepath.Join(dir, "switcher.log"), cliMode)
	defer closeLog()
	s := newSwitcher(dir)
	language = chooseLanguage(s.st.Language, systemLanguages())

	if *status {
		printStatus(s, *asJSON)
		return
	}
	if *switchTarget != "" {
		if err := runSwitchCLI(s, *switchTarget); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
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
	// Handle SIGINT / SIGTERM cleanly so a running switch or update completes.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		t.s.drain()
		systray.Quit()
	}()
	// When a newer version starts, a running switch finishes first and no new
	// one begins before this one quits.
	go serveInstance(lock, secret, func() {
		t.s.drain()
		systray.Quit()
	})
	systray.Run(t.onReady, func() {})
}

// setupLog writes to switcher.log and starts it over once it passes 1 MB.
// A tray app has no usable stderr on Windows, so only CLI flags also print there.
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

type statusJSON struct {
	Version    string              `json:"version"`
	Active     string              `json:"active"`
	AutoSwitch bool                `json:"autoSwitch"`
	Threshold  float64             `json:"threshold"`
	Accounts   []statusAccountJSON `json:"accounts"`
}

type statusAccountJSON struct {
	UUID         string `json:"uuid"`
	Name         string `json:"name"`
	Alias        string `json:"alias,omitempty"`
	Label        string `json:"label"`
	Email        string `json:"email"`
	Plan         string `json:"plan,omitempty"`
	Active       bool   `json:"active"`
	Usage        *Usage `json:"usage,omitempty"`
	Problem      string `json:"problem,omitempty"`
	TokenExpired bool   `json:"tokenExpired,omitempty"`
	Summary      string `json:"summary"`
}

// printStatus checks once and prints what the menu would show. It only reports:
// a switch that is due is left to the tray.
func printStatus(s *switcher, asJSON bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s.check(ctx)
	snap := s.snapshot()
	now := time.Now()
	if asJSON {
		out := statusJSON{
			Version:    version,
			Active:     snap.Active,
			AutoSwitch: snap.AutoSwitch,
			Threshold:  snap.Threshold,
			Accounts:   make([]statusAccountJSON, 0, len(snap.Accounts)),
		}
		for _, a := range snap.Accounts {
			out.Accounts = append(out.Accounts, statusAccountJSON{
				UUID:         a.UUID,
				Name:         a.Name,
				Alias:        a.Alias,
				Label:        a.label(),
				Email:        a.Email,
				Plan:         a.Plan,
				Active:       a.UUID == snap.Active,
				Usage:        a.Usage,
				Problem:      a.Problem,
				TokenExpired: a.TokenExpired,
				Summary:      usageText(a, snap.Threshold, now),
			})
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return
	}
	if len(snap.Accounts) == 0 {
		fmt.Println(tr("no accounts yet, sign in to Claude", "还没有账号，请先在 Claude 中登录"))
	}
	for _, a := range snap.Accounts {
		mark := " "
		if a.UUID == snap.Active {
			mark = "*"
		}
		fmt.Printf("%s %s  %s\n", mark, a.label(), usageText(a, snap.Threshold, now))
	}
}

func runSwitchCLI(s *switcher, query string) error {
	active, _ := s.app().activeAccount()
	s.mu.Lock()
	s.active = active
	s.mu.Unlock()
	target, err := s.findAccount(query)
	if err != nil {
		return err
	}
	if target.UUID == active {
		fmt.Printf("Already signed in as %s\n", target.label())
		return nil
	}
	if err := s.switchTo(target.UUID, byHand); err != nil {
		return err
	}
	fmt.Printf("Switched to %s\n", target.label())
	return nil
}
