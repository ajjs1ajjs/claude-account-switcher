package main

import (
	"context"
	"fmt"
	"log"
	"runtime"
	"strings"
	"time"

	"fyne.io/systray"
)

const maxAccounts = 16

var thresholds = []float64{90, 94, 96, 98}

type tray struct {
	s           *switcher
	status      *systray.MenuItem
	update      *systray.MenuItem
	accounts    [maxAccounts]*systray.MenuItem
	add         *systray.MenuItem
	refresh     *systray.MenuItem
	settings    *systray.MenuItem
	autostart   *systray.MenuItem
	checkUpdate *systray.MenuItem
	quit        *systray.MenuItem
	lastIcon    string
	updates     chan struct{}
}

func (t *tray) onReady() {
	systray.SetTooltip(appName())
	t.setIcon(-1, defaultThreshold)

	t.status = systray.AddMenuItem("", "")
	t.status.Disable()
	t.status.Hide()
	t.update = systray.AddMenuItem("", tr("Download the new version and restart on it", "下载新版本并以新版本重启"))
	t.update.Hide()
	for i := range t.accounts {
		t.accounts[i] = systray.AddMenuItemCheckbox("", tr("Switch the Claude app to this account", "将 Claude 切换到此账号"), false)
		t.accounts[i].Hide()
	}
	systray.AddSeparator()
	t.add = systray.AddMenuItem(tr("Add account…", "添加账号…"),
		tr("Restart Claude on its sign-in screen, your current account is kept", "重启 Claude 并打开登录页面，当前账号会保留"))
	t.refresh = systray.AddMenuItem(tr("Refresh usage", "刷新用量"),
		tr("Refresh usage and profile info now", "立即刷新用量和账号信息"))
	t.settings = systray.AddMenuItem(tr("Settings…", "设置…"),
		tr("Configure auto-switch, language, and saved accounts", "配置自动切换、语言和已保存账号"))
	systray.AddSeparator()
	// Rewriting an enabled entry keeps its path current, migrates legacy
	// upstream autostart entries, and adds the Windows Task Manager record.
	if autostartEnabled() {
		if err := setAutostart(true); err != nil {
			log.Printf("refresh start at login: %v", err)
		}
	}
	t.autostart = systray.AddMenuItemCheckbox(tr("Start at login", "开机时启动"), "", autostartEnabled())
	t.checkUpdate = systray.AddMenuItem(tr("Check for updates", "检查更新"), tr("Check for a new release on GitHub", "检查 GitHub 上是否有新版本"))
	t.quit = systray.AddMenuItem(tr("Quit", "退出"), "")

	for i, item := range t.accounts {
		go func() {
			for range item.ClickedCh {
				snap := t.s.snapshot()
				if i < len(snap.Accounts) && snap.Accounts[i].UUID != snap.Active {
					go t.s.run(tr("Switch", "切换"), func() error { return t.s.switchTo(snap.Accounts[i].UUID, byHand) })
				}
				t.s.onChange()
			}
		}()
	}
	go func() {
		for {
			select {
			case <-t.add.ClickedCh:
				go t.s.run(tr("Add account", "添加账号"), t.s.addAccount)
			case <-t.refresh.ClickedCh:
				go t.s.refreshNow(context.Background())
			case <-t.settings.ClickedCh:
				go func() {
					langChanged, err := t.s.openSettings()
					if err != nil {
						msg := tr("Could not open Settings: ", "无法打开设置：") + err.Error()
						t.s.setStatus(msg)
						t.s.clearStatusLater(6*time.Second, msg)
						return
					}
					if langChanged {
						t.applyLocale()
					}
					t.s.onChange()
				}()
			case <-t.autostart.ClickedCh:
				if err := setAutostart(!t.autostart.Checked()); err != nil {
					t.s.setStatus(tr("Start at login: ", "开机时启动：") + err.Error())
				}
				setChecked(t.autostart, autostartEnabled())
			case <-t.update.ClickedCh:
				if v := t.s.snapshot().Update; v != "" {
					go t.s.installUpdate(context.Background(), v)
				}
			case <-t.checkUpdate.ClickedCh:
				go t.s.checkUpdateNow(context.Background())
			case <-t.quit.ClickedCh:
				t.quit.Disable()
				go func() {
					t.s.drain()
					systray.Quit()
				}()
				return
			}
		}
	}()

	// Menu updates arrive from worker goroutines; one goroutine applies them.
	t.s.onChange = func() {
		select {
		case t.updates <- struct{}{}:
		default:
		}
	}
	go func() {
		for range t.updates {
			t.render()
		}
	}()
	t.s.onChange()
	go t.loop()
	go t.updateLoop()
}

func (t *tray) applyLocale() {
	t.update.SetTooltip(tr("Download the new version and restart on it", "下载新版本并以新版本重启"))
	for _, item := range t.accounts {
		item.SetTooltip(tr("Switch the Claude app to this account", "将 Claude 切换到此账号"))
	}
	t.add.SetTitle(tr("Add account…", "添加账号…"))
	t.add.SetTooltip(tr("Restart Claude on its sign-in screen, your current account is kept", "重启 Claude 并打开登录页面，当前账号会保留"))
	t.refresh.SetTitle(tr("Refresh usage", "刷新用量"))
	t.refresh.SetTooltip(tr("Refresh usage and profile info now", "立即刷新用量和账号信息"))
	t.settings.SetTitle(tr("Settings…", "设置…"))
	t.settings.SetTooltip(tr("Configure auto-switch, language, and saved accounts", "配置自动切换、语言和已保存账号"))
	t.autostart.SetTitle(tr("Start at login", "开机时启动"))
	t.checkUpdate.SetTitle(tr("Check for updates", "检查更新"))
	t.checkUpdate.SetTooltip(tr("Check for a new release on GitHub", "检查 GitHub 上是否有新版本"))
	t.quit.SetTitle(tr("Quit", "退出"))
}

// loop runs refresh every few seconds while a new sign-in is expected,
// otherwise every minute; refresh decides which accounts are due.
func (t *tray) loop() {
	var last time.Time
	for ; ; time.Sleep(5 * time.Second) {
		if !t.s.adding() && time.Since(last) < hotEvery {
			continue
		}
		last = time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		t.s.refresh(ctx)
		cancel()
	}
}

// updateLoop looks for a new release a minute after start, then every hour;
// checkUpdate decides whether a day has passed since the last answer.
func (t *tray) updateLoop() {
	time.Sleep(time.Minute)
	for {
		t.s.checkUpdate(context.Background())
		time.Sleep(time.Hour)
	}
}

func (t *tray) render() {
	snap := t.s.snapshot()
	now := time.Now()

	switch {
	case snap.Status != "":
		t.status.SetTitle(snap.Status)
		t.status.Show()
	case snap.Note != "":
		t.status.SetTitle(snap.Note)
		t.status.Show()
	default:
		t.status.Hide()
	}
	if snap.Update != "" {
		t.update.SetTitle(fmt.Sprintf(tr("Version %s is out, click to update", "新版本 %s 已发布，点击更新"), snap.Update))
		if snap.Updating {
			t.update.Disable()
		} else {
			t.update.Enable()
		}
		t.update.Show()
	} else {
		t.update.Hide()
	}
	if snap.CheckingUpdate || snap.Updating {
		t.checkUpdate.Disable()
	} else {
		t.checkUpdate.Enable()
	}
	if len(snap.Accounts) == 0 && snap.Status == "" {
		t.status.SetTitle(tr("Open Claude and sign in", "请打开 Claude 并登录"))
		t.status.Show()
	}

	if len(snap.Accounts) > maxAccounts {
		log.Printf("showing %d of %d saved accounts (tray menu limit %d)", maxAccounts, len(snap.Accounts), maxAccounts)
	}
	activePct := -1.0
	tip := appName()
	for i, item := range t.accounts {
		if i >= len(snap.Accounts) {
			item.Hide()
			continue
		}
		a := snap.Accounts[i]
		detail := usageText(a, snap.Threshold, now)
		item.SetTitle(a.label() + menuTab + detail)
		setChecked(item, a.UUID == snap.Active)
		if snap.Busy {
			item.Disable()
		} else {
			item.Enable()
		}
		item.Show()
		if a.UUID == snap.Active {
			tip = a.label() + "\n" + detail
			if a.Usage != nil {
				activePct = a.Usage.current(now).peak()
			}
		}
	}
	systray.SetTooltip(tip)
	t.setIcon(activePct, snap.Threshold)

	if snap.Busy {
		t.add.Disable()
		t.refresh.Disable()
	} else {
		t.add.Enable()
		if snap.Refreshing {
			t.refresh.Disable()
		} else {
			t.refresh.Enable()
		}
	}
}

func appName() string { return tr("Claude Switch", "Claude 切换") }

// menuTab right-aligns the usage on Windows, where a tab in a menu title
// starts a right-aligned column.
var menuTab = map[bool]string{true: "\t", false: "    "}[runtime.GOOS == "windows"]

func usageText(a Account, threshold float64, now time.Time) string {
	if a.Problem == signedOut {
		return tr(signedOut, "登录已失效，请重新添加")
	}
	if a.Problem != "" {
		return a.Problem
	}
	if a.Usage == nil {
		if a.TokenExpired {
			return tr("usage unknown", "用量未知") + tr(" (token expired)", "（令牌已过期）")
		}
		return tr("usage unknown", "用量未知")
	}
	u := a.Usage.current(now)
	parts := []string{fmt.Sprintf(tr("5h %.0f%%", "5小时 %.0f%%"), u.Session), fmt.Sprintf(tr("week %.0f%%", "本周 %.0f%%"), u.Weekly)}
	parts[0] += resetPart(u.Session, u.SessionReset, threshold, now)
	// The weekly reset is always shown: it decides how much of the week is left to use.
	parts[1] += resetPart(u.Weekly, u.WeeklyReset, threshold, now)
	text := strings.Join(parts, " · ")
	switch {
	case a.TokenExpired:
		text += tr(" (token expired)", "（令牌已过期）")
	case !a.Usage.CheckedAt.IsZero() && now.Sub(a.Usage.CheckedAt) > idleFresh:
		text += tr(" (stale)", "（数据较旧）")
	}
	return text
}

// resetPart says when a limit resets: "until" once it is at the threshold,
// so it reads as blocked until then.
func resetPart(pct float64, at time.Time, threshold float64, now time.Time) string {
	switch {
	case at.IsZero() || !at.After(now):
		return ""
	case pct >= threshold:
		return fmt.Sprintf(tr(" until %s", "，%s 才重置"), resetText(at, now))
	}
	return fmt.Sprintf(tr(", resets %s", "，%s 重置"), resetText(at, now))
}

var (
	weekdaysZH = [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
	weekdaysUK = [...]string{"Нд", "Пн", "Вт", "Ср", "Чт", "Пт", "Сб"}
	monthsUK   = [...]string{"", "січ", "лют", "бер", "кві", "тра", "чер", "лип", "сер", "вер", "жов", "лис", "гру"}
)

func resetText(at, now time.Time) string {
	at, now = at.Local(), now.Local()
	switch {
	case at.YearDay() == now.YearDay() && at.Year() == now.Year():
		return at.Format("15:04")
	case at.Sub(now) < 6*24*time.Hour:
		switch language {
		case "zh-CN":
			return weekdaysZH[at.Weekday()] + " " + at.Format("15:04")
		case "uk":
			return weekdaysUK[at.Weekday()] + " " + at.Format("15:04")
		default:
			return at.Format("Mon 15:04")
		}
	}
	// A weekday alone would read as today for a reset a week out.
	switch language {
	case "zh-CN":
		return at.Format("1月2日 ") + weekdaysZH[at.Weekday()] + " " + at.Format("15:04")
	case "uk":
		return fmt.Sprintf("%s %d %s %s", weekdaysUK[at.Weekday()], at.Day(), monthsUK[at.Month()], at.Format("15:04"))
	default:
		return at.Format("Mon 2 Jan 15:04")
	}
}

func (t *tray) setIcon(pct, threshold float64) {
	key := fmt.Sprintf("%.0f/%.0f", pct, threshold)
	if key == t.lastIcon {
		return
	}
	t.lastIcon = key
	systray.SetIcon(trayIcon(pct, threshold))
}

func setChecked(item *systray.MenuItem, on bool) {
	if on != item.Checked() {
		if on {
			item.Check()
		} else {
			item.Uncheck()
		}
	}
}
