package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNewerVersion(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"0.3.0", "0.2.0", true},
		{"0.10.0", "0.9.9", true},
		{"1.0.0", "0.99.99", true},
		{"0.2.1", "0.2.0", true},
		{"0.2.0", "0.2.0", false},
		{"0.1.9", "0.2.0", false},
		{"", "0.2.0", false},
		{"0.3", "0.2.0", false},
		{"0.3.0-beta", "0.2.0", false},
	} {
		if got := newerVersion(c.a, c.b); got != c.want {
			t.Errorf("newerVersion(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestCheckUpdate(t *testing.T) {
	tag, calls := "v99.0.0", 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Write([]byte(`{"tag_name":"` + tag + `"}`))
	}))
	defer srv.Close()
	defer func(old string) { latestAPI = old }(latestAPI)
	latestAPI = srv.URL

	s := &switcher{dir: t.TempDir(), onChange: func() {}}
	s.checkUpdate(context.Background())
	if got := s.snapshot().Update; got != "99.0.0" {
		t.Fatalf("update = %q, want 99.0.0", got)
	}
	s.checkUpdate(context.Background())
	if calls != 1 {
		t.Fatalf("asked GitHub %d times within a day", calls)
	}

	s.st.NoUpdateCheck = true
	if got := s.snapshot().Update; got != "" {
		t.Fatalf("update shown with the check off: %q", got)
	}
	s.st.UpdateChecked = time.Time{}
	s.checkUpdate(context.Background())
	if calls != 1 {
		t.Fatal("asked GitHub with the check off")
	}

	tag = "v" + version
	s.st.NoUpdateCheck = false
	s.checkUpdate(context.Background())
	if got := s.snapshot().Update; calls != 2 || got != "" {
		t.Fatalf("after turning the check on: %d calls, update %q", calls, got)
	}

	tag = "nightly"
	s.st.UpdateChecked = time.Time{}
	s.checkUpdate(context.Background())
	if !s.st.UpdateChecked.IsZero() {
		t.Fatal("an odd tag counted as a check")
	}

	// A cached version from the upstream repo must not show up after switching repos.
	s.st.UpdateRepo = "https://github.com/SnlperStripes/claude-account-switcher"
	s.st.LatestVersion = "99.0.0"
	if got := s.snapshot().Update; got != "" {
		t.Fatalf("stale update from old repo shown: %q", got)
	}
}

func TestFetchRelease(t *testing.T) {
	bin := []byte("new switcher")
	sum := sha256.Sum256(bin)
	good := hex.EncodeToString(sum[:]) + "  " + releaseAsset() + "\n"
	sha := good
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/download/v9.9.9/" + releaseAsset():
			w.Write(bin)
		case "/download/v9.9.9/" + releaseAsset() + ".sha256":
			w.Write([]byte(sha))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	defer func(old string) { releasesURL = old }(releasesURL)
	releasesURL = srv.URL
	if releaseAsset() == "" {
		t.Skip("no release build for this platform")
	}

	got, err := fetchRelease(context.Background(), "9.9.9")
	if err != nil || string(got) != string(bin) {
		t.Fatalf("fetchRelease = %q, %v", got, err)
	}
	sha = hex.EncodeToString(sum[:]) + "\t" + releaseAsset() + "\n"
	if got, err := fetchRelease(context.Background(), "9.9.9"); err != nil || string(got) != string(bin) {
		t.Fatalf("fetchRelease with tab-separated sha256 = %q, %v", got, err)
	}
	sha = "abcd\n"
	if _, err := fetchRelease(context.Background(), "9.9.9"); err == nil {
		t.Fatal("accepted a malformed short checksum")
	}
	sha = strings.Repeat("0", 64) + "  " + releaseAsset() + "\n"
	if _, err := fetchRelease(context.Background(), "9.9.9"); err == nil {
		t.Fatal("accepted a download that does not match its checksum")
	}
	if _, err := fetchRelease(context.Background(), "9.9.8"); err == nil {
		t.Fatal("accepted a missing release")
	}
}

func TestReplaceExe(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "switcher.exe")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := replaceExe(exe, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(exe); string(got) != "new" {
		t.Fatalf("exe = %q after the update", got)
	}
	if got, _ := os.ReadFile(exe + ".old"); string(got) != "old" {
		t.Fatalf("exe.old = %q", got)
	}
	if _, err := os.Stat(exe + ".new"); !os.IsNotExist(err) {
		t.Fatal("the download was left next to exe")
	}

	restoreExe(exe)
	if got, _ := os.ReadFile(exe); string(got) != "old" {
		t.Fatalf("exe = %q after restoring", got)
	}
}

func TestCheckUpdateNow(t *testing.T) {
	tag, calls := "v"+version, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Write([]byte(`{"tag_name":"` + tag + `"}`))
	}))
	defer srv.Close()
	defer func(old string) { latestAPI = old }(latestAPI)
	latestAPI = srv.URL

	s := &switcher{dir: t.TempDir(), onChange: func() {}}
	s.st.UpdateChecked = time.Now()
	s.st.UpdateRepo = repoURL
	s.checkUpdateNow(context.Background())
	if calls != 1 {
		t.Fatalf("expected forced check even within updateEvery, got %d calls", calls)
	}
	if got := s.snapshot().Status; !strings.Contains(got, version) {
		t.Fatalf("expected up-to-date status containing %q, got %q", version, got)
	}

	tag = "v99.0.0"
	s.checkUpdateNow(context.Background())
	if calls != 2 {
		t.Fatalf("expected second forced check, got %d calls", calls)
	}
	snap := s.snapshot()
	if snap.Update != "99.0.0" || snap.Status != "" {
		t.Fatalf("unexpected snapshot after update found: update=%q status=%q", snap.Update, snap.Status)
	}

	// Manual check still surfaces an update when automatic checks are disabled.
	s.st.NoUpdateCheck = true
	s.manualUpdate = ""
	s.checkUpdateNow(context.Background())
	if snap := s.snapshot(); snap.Update != "99.0.0" {
		t.Fatalf("manual update with NoUpdateCheck=true got %q, want 99.0.0", snap.Update)
	}

	// Once up to date again, manualUpdate clears.
	tag = "v" + version
	s.checkUpdateNow(context.Background())
	if snap := s.snapshot(); snap.Update != "" {
		t.Fatalf("expected empty update after up-to-date manual check, got %q", snap.Update)
	}

	// checkUpdateNow is ignored while an update is already installing.
	s.updating.Store(true)
	callsBefore := calls
	s.checkUpdateNow(context.Background())
	s.updating.Store(false)
	if calls != callsBefore {
		t.Fatalf("checkUpdateNow ran while updating (%d -> %d)", callsBefore, calls)
	}
}

func TestClearStatusLaterDoesNotClobberNewerStatus(t *testing.T) {
	s := newSwitcher(t.TempDir())
	s.setStatus("old message")
	s.clearStatusLater(20*time.Millisecond, "old message")
	s.setStatus("newer message")
	time.Sleep(60 * time.Millisecond)
	if got := s.snapshot().Status; got != "newer message" {
		t.Fatalf("status = %q, want newer message", got)
	}
	s.clearStatusLater(20*time.Millisecond, "newer message")
	time.Sleep(60 * time.Millisecond)
	if got := s.snapshot().Status; got != "" {
		t.Fatalf("status = %q, want empty", got)
	}
}

func TestAppBundlePathAndPlistUpdate(t *testing.T) {
	want := filepath.FromSlash("/Applications/Claude Switch.app")
	if got := appBundlePath(filepath.FromSlash("/Applications/Claude Switch.app/Contents/MacOS/claude-account-switcher")); got != want {
		t.Fatalf("appBundlePath = %q, want %q", got, want)
	}
	if got := appBundlePath(filepath.FromSlash("/usr/local/bin/claude-account-switcher")); got != "" {
		t.Fatalf("raw binary appBundlePath = %q, want empty", got)
	}
	plist := `<plist><dict>
  <key>CFBundleShortVersionString</key>
  <string>0.5.0</string>
  <key>CFBundleVersion</key>
  <string>0.5.0</string>
</dict></plist>`
	updated := string(updatePlistVersion([]byte(plist), "0.8.0"))
	if strings.Contains(updated, "0.5.0") || strings.Count(updated, "<string>0.8.0</string>") != 2 {
		t.Fatalf("unexpected plist update:\n%s", updated)
	}
}
