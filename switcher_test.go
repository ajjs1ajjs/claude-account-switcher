package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

const sampleConfig = "{\n\t\"locale\": \"en-US\",\n\t\"oauth:tokenCache\": \"old\",\n\t\"nested\": {\n\t\t\"a\": [\n\t\t\t1,\n\t\t\t2\n\t\t]\n\t},\n\t\"lastKnownAccountUuid\": \"acc-a\",\n\t\"oauth:tokenCacheV2\": \"djEwAAAA\",\n\t\"zoom\": 1.5\n}"

func TestObjectRoundTripKeepsFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	write(t, path, sampleConfig)
	o, err := readObject(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.write(path); err != nil {
		t.Fatal(err)
	}
	if got := read(t, path); got != sampleConfig {
		t.Fatalf("round trip changed the file:\n%s", got)
	}
}

// The real app config must survive a round trip byte for byte.
// Set CLAUDE_CONFIG_SAMPLE to a copy of config.json to run it.
func TestRealConfigRoundTrip(t *testing.T) {
	src := os.Getenv("CLAUDE_CONFIG_SAMPLE")
	if src == "" {
		t.Skip("CLAUDE_CONFIG_SAMPLE not set")
	}
	want := read(t, src)
	path := filepath.Join(t.TempDir(), "config.json")
	write(t, path, want)
	o, err := readObject(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.write(path); err != nil {
		t.Fatal(err)
	}
	if read(t, path) != want {
		t.Fatal("real config changed on round trip")
	}
}

func TestProfileSwapKeepsSharedSettings(t *testing.T) {
	d := desktop{dir: t.TempDir()}
	profiles := t.TempDir()
	write(t, d.configPath(), sampleConfig)
	write(t, d.cookieFiles()[0], "cookies-a")

	if err := saveProfile(d, filepath.Join(profiles, "a")); err != nil {
		t.Fatal(err)
	}
	if err := clearSignIn(d); err != nil {
		t.Fatal(err)
	}
	if id, _ := d.activeAccount(); id != "" {
		t.Fatalf("still signed in as %q", id)
	}
	if _, err := os.Stat(d.cookieFiles()[0]); !os.IsNotExist(err) {
		t.Fatal("cookies not cleared")
	}

	// Account b signs in and changes a shared setting.
	cfg, _ := readObject(d.configPath())
	cfg.set("lastKnownAccountUuid", json.RawMessage(`"acc-b"`))
	cfg.set("oauth:tokenCacheV2", json.RawMessage(`"djEwBBBB"`))
	cfg.set("zoom", json.RawMessage(`2`))
	if err := cfg.write(d.configPath()); err != nil {
		t.Fatal(err)
	}
	write(t, d.cookieFiles()[0], "cookies-b")
	write(t, d.cookieFiles()[1], "journal-b")
	if err := saveProfile(d, filepath.Join(profiles, "b")); err != nil {
		t.Fatal(err)
	}

	if err := restoreProfile(d, filepath.Join(profiles, "a")); err != nil {
		t.Fatal(err)
	}
	if id, _ := d.activeAccount(); id != "acc-a" {
		t.Fatalf("active = %q, want acc-a", id)
	}
	if got := read(t, d.cookieFiles()[0]); got != "cookies-a" {
		t.Fatalf("cookies = %q", got)
	}
	if _, err := os.Stat(d.cookieFiles()[1]); !os.IsNotExist(err) {
		t.Fatal("journal of b left behind")
	}
	cfg, _ = readObject(d.configPath())
	if v, _ := cfg.get("zoom"); string(v) != "2" {
		t.Fatalf("shared setting lost: zoom = %s", v)
	}
	if v, _ := cfg.get("oauth:tokenCache"); string(v) != `"old"` {
		t.Fatalf("tokenCache = %s", v)
	}
}

func TestSyncSessions(t *testing.T) {
	root := t.TempDir()
	session := func(acct, org, id string, activity int64) string {
		p := filepath.Join(root, acct, org, "local_"+id+".json")
		write(t, p, `{"sessionId":"local_`+id+`","lastActivityAt":`+jsonInt(activity)+`}`)
		return p
	}
	session("a", "oa", "one", 100)
	session("a", "oa", "two", 300)
	session("a", "oa", "gone", 100)
	write(t, filepath.Join(root, "a", "oa", "deleted_gone"), "1")
	session("a", "oa", "dead", 100)
	write(t, filepath.Join(root, "b", "ob", "deleted_dead"), "1")
	session("b", "ob", "two", 200)
	session("b", "ob", "mine", 50)

	n, err := syncSessions(root, "b", "ob")
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("wrote %d entries, want 2 (one, newer two)", n)
	}
	target := filepath.Join(root, "b", "ob")
	for _, name := range []string{"local_one.json", "local_two.json", "local_mine.json"} {
		if _, err := os.Stat(filepath.Join(target, name)); err != nil {
			t.Fatalf("%s missing", name)
		}
	}
	for _, name := range []string{"local_gone.json", "local_dead.json"} {
		if _, err := os.Stat(filepath.Join(target, name)); err == nil {
			t.Fatalf("deleted chat %s came back", name)
		}
	}
	if at, _ := lastActivity(filepath.Join(target, "local_two.json")); at != 300 {
		t.Fatalf("two not refreshed, activity %d", at)
	}
	if n, _ := syncSessions(root, "b", "ob"); n != 0 {
		t.Fatalf("second sync wrote %d, want 0", n)
	}

	// A brand new account gets its folder created.
	if n, _ := syncSessions(root, "c", "oc"); n != 3 {
		t.Fatalf("new account got %d, want 3", n)
	}
}

func jsonInt(v int64) string { b, _ := json.Marshal(v); return string(b) }

func TestAutoTarget(t *testing.T) {
	now := time.Now()
	idle := now.Add(-time.Hour)
	s := &switcher{st: State{AutoSwitch: true, Threshold: 96}, active: "a"}
	full := &Account{UUID: "a", Usage: &Usage{Session: 97, CheckedAt: now}}
	roomy := &Account{UUID: "b", Usage: &Usage{Session: 20, Weekly: 40, CheckedAt: now}}
	tight := &Account{UUID: "c", Usage: &Usage{Session: 90, CheckedAt: now}}
	reset := &Account{UUID: "d", Usage: &Usage{Session: 100, SessionReset: now.Add(-time.Minute), Weekly: 10, CheckedAt: now}}
	s.st.Accounts = []*Account{full, tight, roomy, reset}

	if got, _ := s.autoTarget(true, idle, now); got != reset {
		t.Fatalf("picked %v, want d (its session window already reset)", got)
	}
	if got, _ := s.autoTarget(false, idle, now); got != nil {
		t.Fatal("switched while Claude is closed")
	}
	full.Usage.CheckedAt = now.Add(-activeFresh - time.Minute)
	if got, _ := s.autoTarget(true, idle, now); got != nil {
		t.Fatal("switched on stale numbers for the active account")
	}
	full.Usage.CheckedAt = now
	reset.Usage.CheckedAt = now.Add(-idleFresh - time.Minute)
	if got, _ := s.autoTarget(true, idle, now); got != roomy {
		t.Fatalf("picked %v, want b once d is stale", got)
	}
	reset.Usage.CheckedAt = now
	s.st.LastSwitch = now.Add(-time.Minute)
	if got, _ := s.autoTarget(true, idle, now); got != nil {
		t.Fatal("switched again during the cooldown")
	}
	s.st.LastSwitch = time.Time{}
	full.Usage.Session = 50
	if got, _ := s.autoTarget(true, idle, now); got != nil {
		t.Fatalf("switched below the threshold to %s", got.UUID)
	}
}

func TestSpendWeekly(t *testing.T) {
	now := time.Now()
	idle := now.Add(-time.Hour)
	s := &switcher{st: State{SpendWeekly: true, Threshold: 96}, active: "a"}
	cur := &Account{UUID: "a", Usage: &Usage{Session: 30, Weekly: 40, WeeklyReset: now.Add(5 * 24 * time.Hour), CheckedAt: now}}
	later := &Account{UUID: "b", Usage: &Usage{Weekly: 0, WeeklyReset: now.Add(20 * time.Hour), CheckedAt: now}}
	sooner := &Account{UUID: "c", Usage: &Usage{Weekly: 10, WeeklyReset: now.Add(8 * time.Hour), CheckedAt: now}}
	s.st.Accounts = []*Account{cur, later, sooner}

	if got, _ := s.autoTarget(true, idle, now); got != sooner {
		t.Fatalf("picked %v, want c (its week resets first)", got)
	}
	sooner.Usage.Weekly = 70
	if got, _ := s.autoTarget(true, idle, now); got != later {
		t.Fatalf("picked %v, want b once c has used most of its week", got)
	}
	later.Usage.Session = 90
	if got, _ := s.autoTarget(true, idle, now); got != nil {
		t.Fatalf("switched to %s with its 5-hour limit nearly full", got.UUID)
	}
	later.Usage.Session = 0
	later.Usage.WeeklyReset = now.Add(30 * time.Hour)
	if got, _ := s.autoTarget(true, idle, now); got != nil {
		t.Fatal("switched for a week that resets in more than a day")
	}
	later.Usage.WeeklyReset = now.Add(20 * time.Hour)
	cur.Usage.WeeklyReset = now.Add(10 * time.Hour)
	if got, _ := s.autoTarget(true, idle, now); got != nil {
		t.Fatal("left an account whose own week is running out unused")
	}
	cur.Usage.WeeklyReset = now.Add(5 * 24 * time.Hour)
	s.st.HandSwitch = now.Add(-time.Hour)
	if got, _ := s.autoTarget(true, idle, now); got != nil {
		t.Fatal("overrode a switch made by hand an hour ago")
	}
	s.st.HandSwitch = time.Time{}
	s.st.SpendWeekly = false
	if got, _ := s.autoTarget(true, idle, now); got != nil {
		t.Fatal("switched with the setting off")
	}

	// Being nearly full still wins and picks the roomiest account,
	// not the one whose week resets first.
	s.st.SpendWeekly, s.st.AutoSwitch = true, true
	cur.Usage.Session = 97
	later.Usage.Weekly = 30
	roomy := &Account{UUID: "d", Usage: &Usage{Weekly: 5, WeeklyReset: now.Add(6 * 24 * time.Hour), CheckedAt: now}}
	s.st.Accounts = append(s.st.Accounts, roomy)
	if got, why := s.autoTarget(true, idle, now); got != roomy || why != nearlyFull {
		t.Fatalf("picked %v (cause %d), want d because a is nearly full", got, why)
	}
}

func TestParseThreshold(t *testing.T) {
	for text, want := range map[string]float64{"85": 85, " 85 ": 85, "85%": 85, "85 %": 85, "1": 1, "99": 99} {
		if got, ok := parseThreshold(text); !ok || got != want {
			t.Errorf("parseThreshold(%q) = %v, %v, want %v", text, got, ok, want)
		}
	}
	for _, text := range []string{"", "0", "100", "-5", "85.5", "abc", "%"} {
		if got, ok := parseThreshold(text); ok {
			t.Errorf("parseThreshold(%q) = %v, want no threshold", text, got)
		}
	}
}

func TestSettingsPageInsertsRequest(t *testing.T) {
	page, err := fillPage(settingsPage, settingsRequest{Threshold: 72, Presets: thresholds, Headroom: autoHeadroom, Lang: "en", Version: "0.8.0"})
	if err != nil {
		t.Fatal(err)
	}
	if want := `"threshold":72,"presets":[90,94,96,98],"headroom":10`; !strings.Contains(page, want) {
		t.Fatalf("request not inserted in place of the sample data")
	}
}

func TestAccountAliasAndFindAndRemove(t *testing.T) {
	dir := t.TempDir()
	s := newSwitcher(dir)
	s.st.Accounts = []*Account{
		{UUID: "11111111-aaaa", Name: "Alex", Email: "work@example.com", Plan: "Max"},
		{UUID: "22222222-bbbb", Name: "Alex", Email: "home@example.com", Plan: "Pro"},
	}
	s.active = "11111111-aaaa"
	write(t, filepath.Join(s.profileDir("22222222-bbbb"), "config.json"), "{}")

	langChanged := s.applySettings(settingsResult{
		AutoSwitch:  true,
		SpendWeekly: true,
		Threshold:   90,
		Language:    "uk",
		Aliases:     map[string]string{"11111111-aaaa": "Work", "22222222-bbbb": "Personal"},
	})
	if !langChanged {
		t.Fatal("expected langChanged=true")
	}
	if got := s.account("11111111-aaaa").label(); got != "Work (Max)" {
		t.Fatalf("label = %q, want Work (Max)", got)
	}
	if a, err := s.findAccount("Work"); err != nil || a.UUID != "11111111-aaaa" {
		t.Fatalf("findAccount(Work) = (%v, %v)", a, err)
	}
	if a, err := s.findAccount("home@example.com"); err != nil || a.UUID != "22222222-bbbb" {
		t.Fatalf("findAccount(email) = (%v, %v)", a, err)
	}
	if a, err := s.findAccount("22222222"); err != nil || a.UUID != "22222222-bbbb" {
		t.Fatalf("findAccount(prefix) = (%v, %v)", a, err)
	}

	// Active account cannot be removed through applySettings; inactive one is removed with its profile.
	s.applySettings(settingsResult{
		Threshold: 90,
		Language:  "uk",
		Removed:   []string{"11111111-aaaa", "22222222-bbbb"},
	})
	if s.account("11111111-aaaa") == nil {
		t.Fatal("active account was removed")
	}
	if s.account("22222222-bbbb") != nil {
		t.Fatal("inactive account was not removed")
	}
	if _, err := os.Stat(s.profileDir("22222222-bbbb")); !os.IsNotExist(err) {
		t.Fatal("removed account profile directory still exists")
	}
	// Restore global language after test.
	language = "en"
}

func TestUsageTextStaleAndTokenExpired(t *testing.T) {
	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.Local)
	a := Account{Usage: &Usage{Session: 10, Weekly: 20, CheckedAt: now.Add(-2 * time.Hour)}}
	if got := usageText(a, 96, now); !strings.HasSuffix(got, " (stale)") {
		t.Fatalf("stale usage = %q, want (stale) suffix", got)
	}
	a.TokenExpired = true
	if got := usageText(a, 96, now); !strings.HasSuffix(got, " (token expired)") {
		t.Fatalf("expired usage = %q, want (token expired) suffix", got)
	}
}

func TestUsageTextShowsWeeklyReset(t *testing.T) {
	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.Local)
	a := Account{Usage: &Usage{Session: 20, Weekly: 40, WeeklyReset: now.Add(2 * 24 * time.Hour)}}
	if got, want := usageText(a, 96, now), "5h 20% · week 40%, resets Thu 12:00"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	a.Usage.Weekly = 97
	if got, want := usageText(a, 96, now), "5h 20% · week 97% until Thu 12:00"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	a.Usage.Weekly, a.Usage.WeeklyReset = 0, now.Add(6*24*time.Hour+time.Hour)
	if got, want := usageText(a, 96, now), "5h 20% · week 0%, resets Mon 12 Oct 13:00"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestUsageTextShowsSessionReset(t *testing.T) {
	oldLocal := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = oldLocal })
	now := time.Date(2026, 10, 25, 19, 10, 0, 0, time.UTC)
	for _, tc := range []struct {
		percent float64
		want    string
	}{
		{0, "5h 0%, resets 21:20 · week 0%"},
		{1, "5h 1%, resets 21:20 · week 0%"},
		{96, "5h 96%, resets 21:20 · week 0%"},
		{98, "5h 98% until 21:20 · week 0%"},
		{100, "5h 100% until 21:20 · week 0%"},
	} {
		a := Account{Usage: &Usage{Session: tc.percent, SessionReset: now.Add(2*time.Hour + 10*time.Minute)}}
		if got := usageText(a, 98, now); got != tc.want {
			t.Errorf("session %.0f: got %q, want %q", tc.percent, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name  string
		reset time.Time
		want  string
	}{
		{"missing", time.Time{}, "5h 100% · week 0%"},
		{"due", now, "5h 100% · week 0%"},
		{"expired", now.Add(-time.Minute), "5h 0% · week 0%"},
	} {
		a := Account{Usage: &Usage{Session: 100, SessionReset: tc.reset}}
		if got := usageText(a, 98, now); got != tc.want {
			t.Errorf("%s reset: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestUsageTextResetDatesAcrossTimeZones(t *testing.T) {
	// These dates cross both European and US clock changes. Use local calendar
	// dates rather than adding multiples of 24h, which can change the wall time.
	oldLocal := time.Local
	t.Cleanup(func() { time.Local = oldLocal })
	for _, zone := range []string{"UTC", "Europe/Berlin", "America/New_York", "Asia/Kolkata"} {
		t.Run(zone, func(t *testing.T) {
			loc, err := time.LoadLocation(zone)
			if err != nil {
				t.Fatal(err)
			}
			time.Local = loc
			now := time.Date(2026, 10, 25, 0, 0, 0, 0, loc)
			a := Account{Usage: &Usage{Session: 20, Weekly: 40,
				SessionReset: time.Date(2026, 10, 26, 0, 0, 0, 0, loc),
				WeeklyReset:  time.Date(2026, 11, 1, 4, 29, 0, 0, loc)}}
			want := "5h 20%, resets Mon 00:00 · week 40%, resets Sun 1 Nov 04:29"
			if got := usageText(a, 98, now); got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

func TestSpendWeeklyWaitsAndComesBack(t *testing.T) {
	now := time.Now()
	idle := now.Add(-time.Hour)
	s := &switcher{st: State{SpendWeekly: true, AutoSwitch: true, Threshold: 96}, active: "a"}
	a := &Account{UUID: "a", Usage: &Usage{Session: 30, Weekly: 40, WeeklyReset: now.Add(5 * 24 * time.Hour), CheckedAt: now}}
	b := &Account{UUID: "b", Usage: &Usage{Weekly: 10, WeeklyReset: now.Add(20 * time.Hour), CheckedAt: now}}
	s.st.Accounts = []*Account{a, b}

	if got, _ := s.autoTarget(true, now.Add(-5*time.Minute), now); got != nil {
		t.Fatal("switched while a chat was active 5 minutes ago")
	}
	if got, cause := s.autoTarget(true, idle, now); got != b || cause != spendWeekly {
		t.Fatalf("picked %v (cause %d), want b to spend its week", got, cause)
	}

	// Spend weekly moved to b. Its 5-hour limit fills at 55% of its week,
	// so the nearly full rule goes back to a.
	s.st.Spending, s.st.SpendUntil = "b", b.Usage.WeeklyReset
	s.active = "b"
	b.Usage.Session, b.Usage.Weekly = 97, 55
	if got, cause := s.autoTarget(true, idle, now); got != a || cause != nearlyFull {
		t.Fatalf("picked %v (cause %d), want a because b is nearly full", got, cause)
	}
	s.active = "a"
	if got, _ := s.autoTarget(true, idle, now); got != nil {
		t.Fatal("went back to b while its 5-hour limit is still full")
	}
	// b's 5-hour window resets: back to b although more than half its week is used.
	b.Usage.Session, b.Usage.SessionReset = 97, now.Add(-time.Minute)
	if got, _ := s.autoTarget(true, idle, now); got != b {
		t.Fatalf("picked %v, want b again once its 5-hour window reset", got)
	}
	// Once b's week has reset there is nothing left to spend.
	s.st.SpendUntil = now.Add(-time.Minute)
	b.Usage.WeeklyReset = now.Add(-time.Minute)
	if got, _ := s.autoTarget(true, idle, now); got != nil {
		t.Fatal("kept spending a week that already reset")
	}
}

func TestAutoNote(t *testing.T) {
	now := time.Date(2026, 10, 7, 9, 0, 0, 0, time.Local)
	s := &switcher{}
	s.st.Accounts = []*Account{{UUID: "a", Name: "Pepe", Plan: "Pro"}}
	s.st.LastSwitch = now.Add(-6 * time.Hour)
	if got := s.autoNote(now); got != "" {
		t.Fatalf("note after a switch by hand: %q", got)
	}
	s.st.LastCause, s.st.LastFrom = nearlyFull, "a"
	if got, want := s.autoNote(now), "Auto-switched at 03:00, Pepe (Pro) was nearly full"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	s.st.LastCause, s.st.SpendUntil = spendWeekly, now.Add(9*time.Hour)
	if got, want := s.autoNote(now), "Auto-switched at 03:00 to use up this account's week before it resets 18:00"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	s.st.LastSwitch = now.Add(-noteFor - time.Minute)
	if got := s.autoNote(now); got != "" {
		t.Fatalf("note still shown after %s: %q", noteFor, got)
	}
}

func TestLastChatWrite(t *testing.T) {
	root := t.TempDir()
	if got := lastChatWrite(root); !got.IsZero() {
		t.Fatalf("no chats, got %v", got)
	}
	old, recent := filepath.Join(root, "a", "oa", "local_one.json"), filepath.Join(root, "b", "ob", "local_two.json")
	write(t, old, "{}")
	write(t, recent, "{}")
	write(t, filepath.Join(root, "b", "ob", "deleted_three"), "1")
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	os.Chtimes(old, at.Add(-time.Hour), at.Add(-time.Hour))
	os.Chtimes(recent, at, at)
	os.Chtimes(filepath.Join(root, "b", "ob", "deleted_three"), time.Now(), time.Now())
	if got := lastChatWrite(root); !got.Equal(at) {
		t.Fatalf("got %v, want %v", got, at)
	}
}

func TestCookieFilesFollowAppLayout(t *testing.T) {
	d := desktop{dir: t.TempDir()}
	files := d.cookieFiles()
	if got, want := files[0], filepath.Join(d.dir, "Cookies"); got != want {
		t.Fatalf("without Network/: %q, want %q", got, want)
	}
	if len(files) != 4 || filepath.Base(files[2]) != "Cookies-wal" || filepath.Base(files[3]) != "Cookies-shm" {
		t.Fatalf("cookieFiles = %v, want Cookies, Cookies-journal, Cookies-wal, Cookies-shm", files)
	}
	if err := os.Mkdir(filepath.Join(d.dir, "Network"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got, want := d.cookieFiles()[0], filepath.Join(d.dir, "Network", "Cookies"); got != want {
		t.Fatalf("with Network/: %q, want %q", got, want)
	}
}

func TestNewSwitcherCorruptStateBackedUp(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "state.json"), "{corrupt json")
	s := newSwitcher(dir)
	if s.st.Threshold != defaultThreshold {
		t.Fatalf("threshold = %v, want %v", s.st.Threshold, defaultThreshold)
	}
	matches, err := filepath.Glob(filepath.Join(dir, "state.json.corrupt-*"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected 1 corrupt backup, got %v (err=%v)", matches, err)
	}
	if got := read(t, matches[0]); got != "{corrupt json" {
		t.Fatalf("backup content = %q", got)
	}
}

func TestSwitcherDrainWaitsForBusy(t *testing.T) {
	s := newSwitcher(t.TempDir())
	s.busy.Store(true)
	s.updating.Store(true)
	done := make(chan struct{})
	go func() {
		s.drain()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("drain returned while busy")
	case <-time.After(50 * time.Millisecond):
	}
	s.busy.Store(false)
	select {
	case <-done:
		t.Fatal("drain returned while updating")
	case <-time.After(50 * time.Millisecond):
	}
	s.updating.Store(false)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("drain did not return after busy and updating cleared")
	}
	if !s.busy.Load() {
		t.Fatal("drain did not hold busy lock")
	}
}

func TestPickAccessToken(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	expired := now.Add(-time.Minute).UnixMilli()
	fresh := now.Add(time.Hour).UnixMilli()

	plain, _ := json.Marshal(map[string]any{
		"acct:acc-a|c:o:aud:user:profile": map[string]any{"token": "tok-old", "expiresAt": expired},
		"acct:acc-b|c:o:aud:user:profile": map[string]any{"token": "tok-fresh", "expiresAt": fresh},
	})
	if tok, err := pickAccessToken(plain, "acc-b", now); err != nil || tok != "tok-fresh" {
		t.Fatalf("acc-b = (%q, %v), want (tok-fresh, nil)", tok, err)
	}
	if _, err := pickAccessToken(plain, "acc-a", now); !errors.Is(err, errTokenExpired) {
		t.Fatalf("acc-a err = %v, want errTokenExpired", err)
	}
	if _, err := pickAccessToken(plain, "acc-c", now); !errors.Is(err, errSignedOut) {
		t.Fatalf("acc-c err = %v, want errSignedOut", err)
	}
}

func TestRateLimitBackoffAndShortID(t *testing.T) {
	if got := shortID("abc"); got != "abc" {
		t.Fatalf("shortID(abc) = %q, want abc", got)
	}
	if got := shortID("0123456789abcdef"); got != "01234567" {
		t.Fatalf("shortID long = %q, want 01234567", got)
	}
	if got := rateLimitBackoff(1, 0); got != activeEvery {
		t.Fatalf("strike 1 = %s, want %s", got, activeEvery)
	}
	if got := rateLimitBackoff(2, 0); got != 2*activeEvery {
		t.Fatalf("strike 2 = %s, want %s", got, 2*activeEvery)
	}
	if got := rateLimitBackoff(100, 0); got != maxBackoff {
		t.Fatalf("strike 100 = %s, want %s", got, maxBackoff)
	}
	if got := rateLimitBackoff(1, 2*time.Hour); got != maxBackoff {
		t.Fatalf("clamped server wait = %s, want %s", got, maxBackoff)
	}
	if got := rateLimitBackoff(1, 45*time.Second); got != 45*time.Second {
		t.Fatalf("server wait = %s, want 45s", got)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	if got := parseRetryAfter("", now); got != 0 {
		t.Fatalf("empty = %s, want 0", got)
	}
	if got := parseRetryAfter("30", now); got != 30*time.Second {
		t.Fatalf("30 = %s, want 30s", got)
	}
	if got := parseRetryAfter("-5", now); got != 0 {
		t.Fatalf("-5 = %s, want 0", got)
	}
	if got := parseRetryAfter("999999", now); got != maxBackoff {
		t.Fatalf("999999 = %s, want %s", got, maxBackoff)
	}
	future := now.Add(90 * time.Second).Format(http.TimeFormat)
	if got := parseRetryAfter(future, now); got != 90*time.Second {
		t.Fatalf("future date = %s, want 90s", got)
	}
	past := now.Add(-time.Minute).Format(http.TimeFormat)
	if got := parseRetryAfter(past, now); got != 0 {
		t.Fatalf("past date = %s, want 0", got)
	}
	if got := parseRetryAfter("not-a-date", now); got != 0 {
		t.Fatalf("invalid = %s, want 0", got)
	}
}

func TestPruneBackupsKeepsNewest(t *testing.T) {
	root := t.TempDir()
	for i := range keepBackups + 3 {
		dir := filepath.Join(root, fmt.Sprintf("20261129-0000%02d", i))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	pruneBackups(root)
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != keepBackups {
		t.Fatalf("kept %d backups, want %d", len(entries), keepBackups)
	}
	if entries[0].Name() != "20261129-000003" {
		t.Fatalf("oldest kept = %q, want 20261129-000003", entries[0].Name())
	}
}

func TestSetupLogRotatesOverOneMegabyte(t *testing.T) {
	oldOut := log.Writer()
	t.Cleanup(func() { log.SetOutput(oldOut) })

	path := filepath.Join(t.TempDir(), "switcher.log")
	if err := os.WriteFile(path, make([]byte, (1<<20)+100), 0o600); err != nil {
		t.Fatal(err)
	}
	closeLog := setupLog(path, false)
	log.Print("after rotate")
	log.SetOutput(oldOut)
	closeLog()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() >= 1<<20 {
		t.Fatalf("log size = %d after rotation, expected < 1 MB", info.Size())
	}
}
