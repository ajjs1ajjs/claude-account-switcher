package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Account is a Claude account the switcher has seen signed in.
type Account struct {
	UUID             string    `json:"uuid"`
	Org              string    `json:"org"`
	Name             string    `json:"name"`
	Alias            string    `json:"alias,omitempty"`
	Email            string    `json:"email"`
	Plan             string    `json:"plan"`
	Usage            *Usage    `json:"usage,omitempty"`
	Problem          string    `json:"problem,omitempty"`
	TokenExpired     bool      `json:"tokenExpired,omitempty"`
	ProfileCheckedAt time.Time `json:"profileCheckedAt,omitempty"`
}

func (a *Account) label() string {
	name := strings.TrimSpace(a.Alias)
	if name == "" {
		name = a.Name
	}
	if name == "" {
		name = a.Email
	}
	if a.Plan != "" {
		name += " (" + a.Plan + ")"
	}
	return name
}

// State is what the switcher remembers between runs.
type State struct {
	Accounts   []*Account `json:"accounts"`
	AutoSwitch bool       `json:"autoSwitch"`
	Threshold  float64    `json:"threshold"`
	// SpendWeekly moves to an account whose week is about to reset mostly unused.
	SpendWeekly bool      `json:"spendWeekly"`
	LastSwitch  time.Time `json:"lastSwitch"`
	HandSwitch  time.Time `json:"handSwitch"`
	// Why the last switch happened, and the account it left.
	LastCause switchCause `json:"lastCause,omitempty"`
	LastFrom  string      `json:"lastFrom,omitempty"`
	// Spend weekly moved to this account and keeps coming back to it until
	// its week resets, even once more than half of it is used.
	Spending   string    `json:"spending,omitempty"`
	SpendUntil time.Time `json:"spendUntil,omitempty"`
	AppExe     string    `json:"appExe,omitempty"`
	// The daily check for a new release is on unless this is set by hand.
	NoUpdateCheck bool      `json:"noUpdateCheck,omitempty"`
	UpdateChecked time.Time `json:"updateChecked,omitempty"`
	LatestVersion string    `json:"latestVersion,omitempty"`
	UpdateRepo    string    `json:"updateRepo,omitempty"`
	// Language is set by hand, "en", "zh-CN", or "uk", to override the system's.
	Language string `json:"language,omitempty"`
}

// switchCause says why a switch happened.
type switchCause int

const (
	byHand switchCause = iota
	nearlyFull
	spendWeekly
)

const (
	// signedOut is kept in state.json as an account's problem and translated for the menu.
	signedOut        = "signed out, add it again"
	defaultThreshold = 96
	// An auto switch only goes to an account with this much room below the threshold.
	autoHeadroom = 10
	// No second auto switch this soon after the last switch.
	autoCooldown = 10 * time.Minute
	// Spend weekly: an account whose week resets this soon with at most this
	// much of it used is worth moving to before the rest is lost.
	expiringWithin    = 24 * time.Hour
	expiringMaxWeekly = 50
	// A switch made by hand pauses spend weekly this long.
	handPause = 5 * time.Hour
	// Spend weekly is never urgent, so it waits until no chat has been
	// active this long instead of cutting off a reply.
	idleFor = 15 * time.Minute
	// The menu says why the last auto switch happened for this long.
	noteFor = 12 * time.Hour
	// Claude stays closed this long while it asks which stopped chats go on.
	resumeWait = 30 * time.Second

	// The usage endpoint rate-limits per account, and Claude polls it too.
	// The active account is checked more often once it gets close.
	activeEvery = 2 * time.Minute
	hotEvery    = time.Minute
	hotAt       = 85
	idleEvery   = 10 * time.Minute
	// Auto switch only trusts numbers this fresh.
	activeFresh  = 5 * time.Minute
	idleFresh    = idleEvery + 5*time.Minute
	profileEvery = 24 * time.Hour
	maxBackoff   = 30 * time.Minute
)

type switcher struct {
	dir            string
	mu             sync.Mutex
	st             State
	active         string
	busy           atomic.Bool
	checkingUpdate atomic.Bool
	refreshing     atomic.Bool
	updating       atomic.Bool
	manualUpdate   string
	status         string
	addingAt       time.Time
	onChange       func()
	// After a 429, an account is not asked again before its backoff ends.
	backoff map[string]time.Time
	strikes map[string]int
}

func newSwitcher(dir string) *switcher {
	s := &switcher{dir: dir, st: State{Threshold: defaultThreshold}, onChange: func() {},
		backoff: map[string]time.Time{}, strikes: map[string]int{}}
	if data, err := os.ReadFile(s.statePath()); err == nil {
		var st State
		if err := json.Unmarshal(data, &st); err != nil {
			log.Printf("read state %s: %v (keeping backup)", s.statePath(), err)
			corrupt := s.statePath() + ".corrupt-" + time.Now().Format("20060102-150405")
			if werr := writeFileAtomic(corrupt, data); werr != nil {
				log.Printf("backup corrupt state: %v", werr)
			}
		} else {
			s.st = st
		}
	}
	if s.st.Threshold <= 0 {
		s.st.Threshold = defaultThreshold
	}
	return s
}

func (s *switcher) statePath() string             { return filepath.Join(s.dir, "state.json") }
func (s *switcher) profileDir(uuid string) string { return filepath.Join(s.dir, "accounts", uuid) }
func (s *switcher) backupsDir() string            { return filepath.Join(s.dir, "backups") }

// app looks the data folder up on every use, because Claude can move it in an
// update while the switcher keeps running.
func (s *switcher) app() desktop { return claudeDesktop() }

// saveState writes state.json. Callers hold s.mu.
func (s *switcher) saveState() {
	data, _ := json.MarshalIndent(s.st, "", "  ")
	if err := writeFileAtomic(s.statePath(), data); err != nil {
		log.Printf("save state: %v", err)
	}
}

func (s *switcher) setStatus(msg string) {
	s.mu.Lock()
	s.status = msg
	s.mu.Unlock()
	if msg != "" {
		log.Print(msg)
	}
	s.onChange()
}

func (s *switcher) account(uuid string) *Account {
	for _, a := range s.st.Accounts {
		if a.UUID == uuid {
			return a
		}
	}
	return nil
}

// tokenFor returns an access token for an account: from the app's live config
// when it is signed in, otherwise from its saved profile.
func (s *switcher) tokenFor(ctx context.Context, uuid, active string) (string, error) {
	path := filepath.Join(s.profileDir(uuid), "config.json")
	if uuid == active {
		path = s.app().configPath()
	}
	cache, err := tokenCacheOf(path)
	if err != nil {
		return "", err
	}
	return accessToken(ctx, cache, uuid)
}

// refresh notices sign-ins, keeps usage current and runs the auto switch.
func (s *switcher) refresh(ctx context.Context) {
	if what, do := s.check(ctx); do != nil {
		s.run(what, do)
	}
}

// refreshNow clears backoffs and forces an immediate usage + profile check.
func (s *switcher) refreshNow(ctx context.Context) {
	if s.busy.Load() || !s.refreshing.CompareAndSwap(false, true) {
		return
	}
	defer func() {
		s.refreshing.Store(false)
		s.onChange()
	}()
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
	}
	s.mu.Lock()
	clear(s.backoff)
	clear(s.strikes)
	s.mu.Unlock()
	msg := tr("Refreshing usage…", "正在刷新用量…")
	s.setStatus(msg)
	what, do := s.checkWithOptions(ctx, true)
	s.mu.Lock()
	if s.status == msg {
		s.status = ""
	}
	s.mu.Unlock()
	s.onChange()
	if do != nil {
		s.run(what, do)
	}
}

// check fetches the usage that is due and saves it. It never restarts Claude,
// so -status can use it; the switch or import it finds due is returned instead.
func (s *switcher) check(ctx context.Context) (string, func() error) {
	return s.checkWithOptions(ctx, false)
}

func (s *switcher) checkWithOptions(ctx context.Context, force bool) (string, func() error) {
	if s.busy.Load() {
		return "", nil
	}
	active, err := s.app().activeAccount()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("read app config: %v", err)
	}
	_, exe := desktopProcesses()

	s.mu.Lock()
	s.active = active
	if exe != "" {
		s.st.AppExe = exe
	}
	adding := !s.addingAt.IsZero()
	if adding && active != "" {
		// A sign-in landed during Add account (either brand new or re-authenticating
		// a signed-out account); clear backoff so we verify it right away.
		delete(s.backoff, active)
		delete(s.strikes, active)
	}
	type job struct {
		uuid        string
		new         bool
		needProfile bool
	}
	now := time.Now()
	var jobs []job
	if active != "" && s.account(active) == nil && (force || now.After(s.backoff[active])) {
		jobs = append(jobs, job{uuid: active, new: true, needProfile: true})
	}
	for _, a := range s.st.Accounts {
		every := idleEvery
		if a.UUID == active {
			every = activeEvery
			if a.Usage != nil && a.Usage.current(now).peak() >= hotAt {
				every = hotEvery
			}
		}
		readding := adding && a.UUID == active
		due := force || readding || a.Usage == nil || now.Sub(a.Usage.CheckedAt) >= every-5*time.Second
		if due && (force || readding || now.After(s.backoff[a.UUID])) {
			needProfile := force || readding || a.ProfileCheckedAt.IsZero() || now.Sub(a.ProfileCheckedAt) >= profileEvery
			jobs = append(jobs, job{uuid: a.UUID, new: false, needProfile: needProfile})
		}
	}
	s.mu.Unlock()

	signedIn := false
	for _, j := range jobs {
		token, err := s.tokenFor(ctx, j.uuid, active)
		var p profile
		gotProfile := false
		var u *Usage
		if err == nil && j.needProfile {
			if pf, perr := fetchProfile(ctx, token); perr == nil {
				p, gotProfile = pf, true
			} else if j.new {
				err = perr
			} else {
				log.Printf("profile %s: %v", shortID(j.uuid), perr)
			}
		}
		if err == nil {
			u, err = fetchUsage(ctx, token)
		}

		s.mu.Lock()
		var limited *rateLimited
		if errors.As(err, &limited) {
			s.strikes[j.uuid]++
			wait := rateLimitBackoff(s.strikes[j.uuid], limited.after)
			s.backoff[j.uuid] = time.Now().Add(wait)
			log.Printf("usage %s: rate limited, next try in %s", shortID(j.uuid), wait)
		} else if err == nil {
			delete(s.strikes, j.uuid)
		}
		a := s.account(j.uuid)
		if j.new && err == nil {
			a = &Account{
				UUID:             j.uuid,
				Org:              p.Organization.UUID,
				Name:             p.Account.DisplayName,
				Email:            p.Account.Email,
				Plan:             p.plan(),
				ProfileCheckedAt: time.Now(),
			}
			s.st.Accounts = append(s.st.Accounts, a)
			signedIn = true
			log.Printf("added account %s", a.label())
		} else if a != nil && gotProfile {
			if p.Organization.UUID != "" {
				a.Org = p.Organization.UUID
			}
			if p.Account.DisplayName != "" {
				a.Name = p.Account.DisplayName
			}
			if p.Account.Email != "" {
				a.Email = p.Account.Email
			}
			if plan := p.plan(); plan != "" {
				a.Plan = plan
			}
			a.ProfileCheckedAt = time.Now()
		}
		if a != nil {
			switch {
			case err == nil:
				a.Usage, a.Problem, a.TokenExpired = u, "", false
				if adding && j.uuid == active {
					signedIn = true
				}
			case errors.Is(err, errTokenExpired):
				a.TokenExpired = true
				wait := idleEvery
				if j.uuid == active {
					wait = activeEvery
				}
				s.backoff[j.uuid] = time.Now().Add(wait)
				log.Printf("usage %s: cached access token expired", a.label())
			case errors.Is(err, errSignedOut):
				a.Problem, a.TokenExpired = signedOut, false
			case limited != nil:
				// Logged above; the last numbers stay until the next try.
			default:
				wait := idleEvery
				if j.uuid == active {
					wait = activeEvery
				}
				s.backoff[j.uuid] = time.Now().Add(wait)
				log.Printf("usage %s: %v", a.label(), err)
			}
		}
		s.mu.Unlock()
	}

	lastChat := lastChatWrite(s.app().sessionsDir())
	s.mu.Lock()
	adding = !s.addingAt.IsZero()
	if signedIn && adding {
		s.addingAt, s.status = time.Time{}, ""
	} else if adding && time.Since(s.addingAt) > 15*time.Minute {
		s.addingAt, s.status = time.Time{}, ""
	}
	s.saveState()
	target, cause := s.autoTarget(desktopRunning(), lastChat, time.Now())
	s.mu.Unlock()
	s.onChange()

	switch {
	case signedIn && adding:
		// A fresh sign-in (new or re-added): restart once so the chats of the other accounts show up.
		return tr("Importing chats", "导入聊天"), s.importChats
	case target != nil:
		return tr("Auto switch", "自动切换"), func() error { return s.switchTo(target.UUID, cause) }
	}
	return "", nil
}

// autoTarget picks the account to switch to and says why: the active one is
// nearly full, or another one's week is about to reset mostly unused.
// lastChat is when a chat was last active. Callers hold s.mu.
func (s *switcher) autoTarget(running bool, lastChat, now time.Time) (*Account, switchCause) {
	cur := s.account(s.active)
	if !running || cur == nil || cur.Usage == nil || now.Sub(cur.Usage.CheckedAt) > activeFresh || now.Sub(s.st.LastSwitch) < autoCooldown {
		return nil, byHand
	}
	if s.st.AutoSwitch && cur.Usage.current(now).peak() >= s.st.Threshold {
		var best *Account
		for _, a := range s.st.Accounts {
			if s.usable(a, cur, now) && (best == nil || a.Usage.current(now).peak() < best.Usage.current(now).peak()) {
				best = a
			}
		}
		if best != nil {
			return best, nearlyFull
		}
	}
	// The active account keeps going while its own week is the one running out.
	if s.st.SpendWeekly && now.Sub(s.st.HandSwitch) >= handPause && now.Sub(lastChat) >= idleFor && !s.spendable(cur, now) {
		var best *Account
		for _, a := range s.st.Accounts {
			if s.usable(a, cur, now) && s.spendable(a, now) && (best == nil || a.Usage.WeeklyReset.Before(best.Usage.WeeklyReset)) {
				best = a
			}
		}
		if best != nil {
			return best, spendWeekly
		}
	}
	return nil, byHand
}

// usable says whether an auto switch may go to a: fresh numbers and room
// well below the threshold. Callers hold s.mu.
func (s *switcher) usable(a, cur *Account, now time.Time) bool {
	return a != cur && a.Usage != nil && a.Problem == "" && now.Sub(a.Usage.CheckedAt) <= idleFresh &&
		a.Usage.current(now).peak() < s.st.Threshold-autoHeadroom
}

// spendable says whether a's week should be used up first: it resets soon
// with much of it unused, or spend weekly already moved there and that week
// has not reset yet. a has usage. Callers hold s.mu.
func (s *switcher) spendable(a *Account, now time.Time) bool {
	if a.UUID == s.st.Spending && now.Before(s.st.SpendUntil) {
		return true
	}
	u := a.Usage.current(now)
	left := u.WeeklyReset.Sub(now)
	return !u.WeeklyReset.IsZero() && left > 0 && left <= expiringWithin && u.Weekly <= expiringMaxWeekly
}

func shortID(id string) string {
	return id[:min(len(id), 8)]
}

func rateLimitBackoff(strikes int, serverWait time.Duration) time.Duration {
	if serverWait > 0 {
		return min(serverWait, maxBackoff)
	}
	shift := max(0, min(strikes-1, 4))
	return min(activeEvery<<shift, maxBackoff)
}

// drain waits until any running switch, import, or update finishes and holds
// the busy lock so no new operation begins before the process exits.
func (s *switcher) drain() {
	for !s.busy.CompareAndSwap(false, true) {
		time.Sleep(200 * time.Millisecond)
	}
	for s.updating.Load() {
		time.Sleep(200 * time.Millisecond)
	}
}

// run does one app restart at a time and reports the outcome in the menu.
func (s *switcher) run(what string, f func() error) {
	if !s.busy.CompareAndSwap(false, true) {
		return
	}
	err := f()
	s.busy.Store(false)
	if err != nil {
		s.setStatus(fmt.Sprintf(tr("%s failed: %v", "%s失败：%v"), what, err))
		return
	}
	s.mu.Lock()
	if s.addingAt.IsZero() {
		s.status = ""
	}
	s.mu.Unlock()
	s.onChange()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	s.refresh(ctx)
}

// restart closes the app, runs change on its files and starts it again. If
// change fails, the app files are put back as they were.
func (s *switcher) restart(change func(active string) error) error {
	quitAt := time.Now()
	running := runningChats(projectsDir(), quitAt)
	if err := quitDesktop(); err != nil {
		return err
	}
	s.mu.Lock()
	exe := s.st.AppExe
	s.mu.Unlock()
	defer func() {
		if err := startDesktop(exe); err != nil {
			s.setStatus(tr("Could not start Claude: ", "无法启动 Claude：") + err.Error())
		}
	}()
	bk, err := backup(s.app(), s.backupsDir())
	if err != nil {
		return fmt.Errorf(tr("backup: %w", "备份：%w"), err)
	}
	active, err := s.app().activeAccount()
	if err == nil {
		err = change(active)
	}
	if err != nil {
		if rerr := restoreBackup(s.app(), bk); rerr != nil {
			log.Printf("restore backup %s: %v", bk, rerr)
		}
		return err
	}
	s.askResume(quitAt, running)
	return nil
}

// askResume lets the user pick which of the chats the quit stopped mid-turn
// the app continues on its start. Nobody answering means all of them, the
// same as a restart without the switcher.
func (s *switcher) askResume(quitAt time.Time, running map[string]bool) {
	uuid, err := s.app().activeAccount()
	s.mu.Lock()
	a := s.account(uuid)
	s.mu.Unlock()
	if err != nil || a == nil {
		return
	}
	cut := takeCutChats(s.app().sessionsDir(), a.UUID, a.Org, quitAt, running)
	if len(cut) == 0 {
		return
	}
	keep := chooseResume(a.label(), cut, resumeWait)
	n := 0
	for i, c := range cut {
		if keep[i] {
			n++
			continue
		}
		if err := clearCutMark(c.path); err != nil {
			log.Printf("clear quit mark of %s: %v", c.path, err)
		}
	}
	log.Printf("%d of %d stopped chats continue in %s", n, len(cut), a.label())
}

// saveActive keeps the signed-in account's latest login before it is replaced.
func (s *switcher) saveActive(active string) error {
	if active == "" {
		return nil
	}
	return saveProfile(s.app(), s.profileDir(active))
}

// switchTo signs the app in as uuid, for the reason in cause.
func (s *switcher) switchTo(uuid string, cause switchCause) error {
	s.mu.Lock()
	target := s.account(uuid)
	from := s.active
	s.mu.Unlock()
	if target == nil {
		return errors.New(tr("unknown account", "未知账号"))
	}
	switch cause {
	case nearlyFull:
		log.Printf("auto switch to %s: the active account is nearly full", target.label())
	case spendWeekly:
		log.Printf("auto switch to %s: its weekly usage resets soon", target.label())
	}
	if _, err := os.Stat(filepath.Join(s.profileDir(uuid), "config.json")); err != nil && uuid != from {
		return fmt.Errorf(tr("no saved sign-in for %s, use Add account", "没有 %s 的已保存登录，请使用“添加账号”"), target.label())
	}
	s.setStatus(fmt.Sprintf(tr("Switching to %s…", "正在切换到 %s…"), target.label()))
	err := s.restart(func(active string) error {
		if active == uuid {
			return nil
		}
		if err := s.saveActive(active); err != nil {
			return fmt.Errorf(tr("save current sign-in: %w", "保存当前登录：%w"), err)
		}
		if err := restoreProfile(s.app(), s.profileDir(uuid)); err != nil {
			return fmt.Errorf(tr("restore sign-in: %w", "恢复登录：%w"), err)
		}
		n, err := syncSessions(s.app().sessionsDir(), target.UUID, target.Org)
		log.Printf("switched to %s, %d chats imported", target.label(), n)
		s.importProjects(target)
		return err
	})
	if err == nil {
		s.mu.Lock()
		s.st.LastSwitch = time.Now()
		s.st.LastCause, s.st.LastFrom = cause, from
		switch cause {
		case byHand:
			// The user's pick ends spending another account's week.
			s.st.HandSwitch = s.st.LastSwitch
			s.st.Spending, s.st.SpendUntil = "", time.Time{}
		case spendWeekly:
			if target.Usage != nil {
				s.st.Spending, s.st.SpendUntil = uuid, target.Usage.WeeklyReset
			}
		}
		s.active = uuid
		delete(s.backoff, uuid)
		delete(s.strikes, uuid)
		s.saveState()
		s.mu.Unlock()
	}
	return err
}

// addAccount keeps the current sign-in and opens the app on its login screen.
func (s *switcher) addAccount() error {
	s.setStatus(tr("Sign in with the other account in Claude", "请在 Claude 中登录另一个账号"))
	err := s.restart(func(active string) error {
		if err := s.saveActive(active); err != nil {
			return err
		}
		return clearSignIn(s.app())
	})
	if err == nil {
		s.mu.Lock()
		s.addingAt = time.Now()
		s.mu.Unlock()
	}
	return err
}

// importChats makes the chats of all accounts visible in the signed-in one.
func (s *switcher) importChats() error {
	s.setStatus(tr("Importing chats…", "正在导入聊天…"))
	return s.restart(func(active string) error {
		s.mu.Lock()
		a := s.account(active)
		s.mu.Unlock()
		if a == nil {
			return errors.New(tr("no signed-in account", "没有已登录的账号"))
		}
		n, err := syncSessions(s.app().sessionsDir(), a.UUID, a.Org)
		log.Printf("%d chats imported into %s", n, a.label())
		s.importProjects(a)
		return err
	})
}

// importProjects copies the projects of all accounts into a. A failure only
// costs the project grouping, so it is logged and the switch goes on.
func (s *switcher) importProjects(a *Account) {
	n, err := syncSpaces(s.app().spacesDir(), a.UUID, a.Org, filepath.Join(s.dir, "spaces-seen.json"))
	if err != nil {
		log.Printf("projects not imported into %s: %v", a.label(), err)
		return
	}
	log.Printf("%d projects imported into %s", n, a.label())
}

// findAccount locates a saved account by UUID (exact or prefix), email, alias,
// display name, or formatted label.
func (s *switcher) findAccount(query string) (*Account, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, errors.New("empty account query")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var matches []*Account
	for _, a := range s.st.Accounts {
		if strings.EqualFold(a.UUID, q) ||
			strings.EqualFold(a.Email, q) ||
			(a.Alias != "" && strings.EqualFold(a.Alias, q)) ||
			strings.EqualFold(a.Name, q) ||
			strings.EqualFold(a.label(), q) {
			cp := *a
			return &cp, nil
		}
		if strings.HasPrefix(strings.ToLower(a.UUID), strings.ToLower(q)) ||
			strings.Contains(strings.ToLower(a.Email), strings.ToLower(q)) ||
			strings.Contains(strings.ToLower(a.label()), strings.ToLower(q)) {
			cp := *a
			matches = append(matches, &cp)
		}
	}
	switch len(matches) {
	case 0:
		return nil, fmt.Errorf("no account matching %q", query)
	case 1:
		return matches[0], nil
	default:
		var labels []string
		for _, m := range matches {
			labels = append(labels, m.label())
		}
		return nil, fmt.Errorf("multiple accounts match %q: %s", query, strings.Join(labels, ", "))
	}
}

// removeAccount deletes a saved account's profile and removes it from state.
func (s *switcher) removeAccount(uuid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.removeAccountLocked(uuid)
}

func (s *switcher) removeAccountLocked(uuid string) bool {
	for i, a := range s.st.Accounts {
		if a.UUID != uuid {
			continue
		}
		s.st.Accounts = append(s.st.Accounts[:i], s.st.Accounts[i+1:]...)
		delete(s.backoff, uuid)
		delete(s.strikes, uuid)
		if s.st.Spending == uuid {
			s.st.Spending, s.st.SpendUntil = "", time.Time{}
		}
		if err := os.RemoveAll(s.profileDir(uuid)); err != nil {
			log.Printf("remove profile %s: %v", shortID(uuid), err)
		}
		log.Printf("removed account %s", a.label())
		return true
	}
	return false
}

// applySettings saves user-edited settings from the Settings dialog.
func (s *switcher) applySettings(res settingsResult) bool {
	s.mu.Lock()
	s.st.AutoSwitch = res.AutoSwitch
	s.st.SpendWeekly = res.SpendWeekly
	if res.Threshold >= 1 && res.Threshold <= 99 {
		s.st.Threshold = res.Threshold
	}
	langChanged := false
	newLang := res.Language
	if newLang != "" && languageFor(newLang) == "" {
		newLang = ""
	}
	if s.st.Language != newLang {
		s.st.Language = newLang
		langChanged = true
	}
	for uuid, alias := range res.Aliases {
		if a := s.account(uuid); a != nil {
			a.Alias = strings.TrimSpace(alias)
		}
	}
	for _, uuid := range res.Removed {
		if uuid != s.active {
			s.removeAccountLocked(uuid)
		}
	}
	s.saveState()
	s.mu.Unlock()
	if langChanged {
		language = chooseLanguage(newLang, systemLanguages())
	}
	s.onChange()
	return langChanged
}

// snapshot is a copy of what the menu shows.
type snapshot struct {
	Accounts       []Account
	Active         string
	AutoSwitch     bool
	SpendWeekly    bool
	Threshold      float64
	Status         string
	Note           string
	Busy           bool
	Refreshing     bool
	Updating       bool
	CheckingUpdate bool
	// Update is a version newer than this one, empty while there is none.
	Update string
}

func (s *switcher) snapshot() snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := snapshot{
		Active:         s.active,
		AutoSwitch:     s.st.AutoSwitch,
		SpendWeekly:    s.st.SpendWeekly,
		Threshold:      s.st.Threshold,
		Status:         s.status,
		Note:           s.autoNote(time.Now()),
		Busy:           s.busy.Load(),
		Refreshing:     s.refreshing.Load(),
		Updating:       s.updating.Load(),
		CheckingUpdate: s.checkingUpdate.Load(),
	}
	if !s.st.NoUpdateCheck && s.st.UpdateRepo == repoURL && newerVersion(s.st.LatestVersion, version) {
		snap.Update = s.st.LatestVersion
	}
	if newerVersion(s.manualUpdate, version) && (snap.Update == "" || newerVersion(s.manualUpdate, snap.Update)) {
		snap.Update = s.manualUpdate
	}
	for _, a := range s.st.Accounts {
		snap.Accounts = append(snap.Accounts, *a)
	}
	return snap
}

// autoNote says why the last switch happened when the switcher made it on
// its own, for a while afterwards. Callers hold s.mu.
func (s *switcher) autoNote(now time.Time) string {
	if now.Sub(s.st.LastSwitch) > noteFor {
		return ""
	}
	at := resetText(s.st.LastSwitch, now)
	switch s.st.LastCause {
	case nearlyFull:
		from := tr("the last account", "上一个账号")
		if a := s.account(s.st.LastFrom); a != nil {
			from = a.label()
		}
		return fmt.Sprintf(tr("Auto-switched at %s, %s was nearly full", "已于 %s 自动切换，%s 的额度快用完了"), at, from)
	case spendWeekly:
		return fmt.Sprintf(tr("Auto-switched at %s to use up this account's week before it resets %s", "已于 %s 自动切换，在 %s 重置前用掉此账号的周额度"), at, resetText(s.st.SpendUntil, now))
	}
	return ""
}

func (s *switcher) adding() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.addingAt.IsZero()
}
