package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The unified Settings dialog: auto-switch rules, threshold, language,
// account aliases/removal, and quick access to the data folder and log.

//go:embed settings.html
var settingsPage string

// settingsFlag starts this program as the settings dialog. It reads a
// settingsRequest on stdin and writes a settingsResult JSON object (or null
// when cancelled) on stdout.
const settingsFlag = "-settings-dialog"

type settingsAccount struct {
	UUID   string `json:"uuid"`
	Name   string `json:"name"`
	Alias  string `json:"alias"`
	Email  string `json:"email"`
	Plan   string `json:"plan"`
	Active bool   `json:"active"`
}

type settingsRequest struct {
	AutoSwitch  bool              `json:"autoSwitch"`
	SpendWeekly bool              `json:"spendWeekly"`
	Threshold   float64           `json:"threshold"`
	Presets     []float64         `json:"presets"`
	Headroom    float64           `json:"headroom"`
	Language    string            `json:"language"`
	Lang        string            `json:"lang"`
	Accounts    []settingsAccount `json:"accounts"`
	Version     string            `json:"version"`
}

type settingsResult struct {
	Action      string            `json:"action,omitempty"`
	AutoSwitch  bool              `json:"autoSwitch"`
	SpendWeekly bool              `json:"spendWeekly"`
	Threshold   float64           `json:"threshold"`
	Language    string            `json:"language"`
	Aliases     map[string]string `json:"aliases,omitempty"`
	Removed     []string          `json:"removed,omitempty"`
}

// openSettings shows the Settings dialog and applies the user's changes.
func (s *switcher) openSettings() (bool, error) {
	s.mu.Lock()
	req := settingsRequest{
		AutoSwitch:  s.st.AutoSwitch,
		SpendWeekly: s.st.SpendWeekly,
		Threshold:   s.st.Threshold,
		Presets:     thresholds,
		Headroom:    autoHeadroom,
		Language:    s.st.Language,
		Lang:        language,
		Version:     version,
	}
	for _, a := range s.st.Accounts {
		req.Accounts = append(req.Accounts, settingsAccount{
			UUID:   a.UUID,
			Name:   a.Name,
			Alias:  a.Alias,
			Email:  a.Email,
			Plan:   a.Plan,
			Active: a.UUID == s.active,
		})
	}
	s.mu.Unlock()

	out, err := askInDialogProcess(settingsFlag, req, 12*time.Hour)
	if err != nil {
		return false, err
	}
	trimmed := strings.TrimSpace(string(out))
	if trimmed == "" || trimmed == "null" {
		return false, nil
	}
	var res settingsResult
	if err := json.Unmarshal(out, &res); err != nil {
		return false, fmt.Errorf("unexpected answer %q", out)
	}
	switch res.Action {
	case "openData":
		shellOpen(s.dir)
		return false, nil
	case "openLog":
		shellOpen(filepath.Join(s.dir, "switcher.log"))
		return false, nil
	}
	langChanged := s.applySettings(res)
	return langChanged, nil
}

// parseThreshold reads a typed threshold such as "85" or "85 %".
func parseThreshold(text string) (float64, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), "%")))
	if err != nil || n < 1 || n > 99 {
		return 0, false
	}
	return float64(n), true
}

// runSettingsDialog is the settings dialog process. Closing the window counts
// as Cancel.
func runSettingsDialog() int {
	var req settingsRequest
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		fmt.Fprintln(os.Stderr, "bad request:", err)
		return 2
	}
	useLanguage(req.Lang)
	page, err := fillPage(settingsPage, req)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	height := 490 + min(len(req.Accounts), 4)*52
	answer, err := showWebDialog(dialogWindow{Title: tr("Settings", "设置"), Width: 460, Height: height}, page)
	if err != nil {
		log.Printf("settings dialog: %v", err)
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if answer == nil {
		answer = json.RawMessage("null")
	}
	os.Stdout.Write(answer)
	return 0
}
