package main

import (
	"log"
	"strings"
)

// The menu and dialogs speak English, Simplified Chinese, or Ukrainian. They
// follow the system's first display language; "language" in state.json, set to
// "en", "zh-CN", or "uk", overrides it. Logs stay in English.

// language is set in main (and may be updated from the Settings dialog).
var language = "en"

var ukStrings = map[string]string{
	"Claude Switch":                      "Claude Switch",
	"no accounts yet, sign in to Claude": "ще немає акаунтів, увійдіть у Claude",
	"Open Claude and sign in":            "Відкрийте Claude і увійдіть",
	"Add account…":                       "Додати акаунт…",
	"Add account":                        "Додати акаунт",
	"Restart Claude on its sign-in screen, your current account is kept": "Перезапустити Claude на екрані входу, поточний акаунт збережеться",
	"Refresh usage":                      "Оновити ліміти",
	"Refresh usage and profile info now": "Оновити ліміти та профілі зараз",
	"Refreshing usage…":                  "Оновлення лімітів…",
	"Settings…":                          "Налаштування…",
	"Configure auto-switch, language, and saved accounts": "Автоперемикання, мова та керування акаунтами",
	"Settings":                                   "Налаштування",
	"Start at login":                             "Запускати під час входу",
	"Start at login: ":                           "Автозапуск: ",
	"Check for updates":                          "Перевірити оновлення",
	"Check for a new release on GitHub":          "Перевірити наявність нової версії на GitHub",
	"Download the new version and restart on it": "Завантажити нову версію та перезапустити",
	"Version %s is out, click to update":         "Доступна версія %s — натисніть для оновлення",
	"Checking for updates…":                      "Перевірка оновлень…",
	"Update check failed: ":                      "Не вдалося перевірити оновлення: ",
	"Up to date (v%s)":                           "Остання версія (v%s)",
	"Downloading version %s…":                    "Завантаження версії %s…",
	"Update failed: ":                            "Помилка оновлення: ",
	"Starting version %s…":                       "Запуск версії %s…",
	"the download does not match its checksum":   "контрольна сума завантаженого файлу не збігається",
	"Quit":                                  "Вийти",
	"Switch":                                "Перемикання",
	"Switch the Claude app to this account": "Перемкнути Claude на цей акаунт",
	"Switching to %s…":                      "Перемикання на %s…",
	"Auto switch":                           "Автоперемикання",
	"Importing chats":                       "Імпорт чатів",
	"Importing chats…":                      "Імпорт чатів…",
	"Sign in with the other account in Claude": "Увійдіть в інший акаунт у Claude",
	"%s failed: %v":   "%s не вдалося: %v",
	"backup: %w":      "резервна копія: %w",
	"unknown account": "невідомий акаунт",
	"no saved sign-in for %s, use Add account": "немає збереженого входу для %s, скористайтесь «Додати акаунт»",
	"save current sign-in: %w":                 "збереження поточного входу: %w",
	"restore sign-in: %w":                      "відновлення входу: %w",
	"no signed-in account":                     "немає активного акаунту",
	"signed out, add it again":                 "сесія завершена, додайте знову",
	"usage unknown":                            "ліміти невідомі",
	"5h %.0f%%":                                "5год %.0f%%",
	"week %.0f%%":                              "тиж %.0f%%",
	" until %s":                                " до %s",
	", resets %s":                              ", скидання %s",
	" (stale)":                                 " (застарілі)",
	" (token expired)":                         " (токен прострочено)",
	"the last account":                         "попередній акаунт",
	"Auto-switched at %s, %s was nearly full":  "Автоперемикання о %s: ліміт %s майже вичерпано",
	"Auto-switched at %s to use up this account's week before it resets %s": "Автоперемикання о %s, щоб використати тижневий ліміт до скидання %s",
	"Could not start Claude: ": "Не вдалося запустити Claude: ",
	"Claude did not quit":      "Claude не закрився",
	"Continue chats?":          "Продовжити чати?",
	"Continue":                 "Продовжити",
	"Continue (%d)":            "Продовжити (%d)",
	"Don't continue":           "Не продовжувати",
	"These chats were working when Claude closed for the switch. Claude continues the selected ones when it starts again.": "Ці чати працювали, коли Claude закрився для перемикання. Після перезапуску Claude продовжить вибрані.",
	"These chats were working when Claude closed for the switch. Claude continues the checked ones when it starts again.":  "Ці чати працювали, коли Claude закрився для перемикання. Після перезапуску Claude продовжить позначені.",
	"and %d more, which continue too": "і ще %d, які теж продовжаться",
	"An older Claude Switch is still running. Choose Quit in its tray menu, then start this one again.": "Старіша версія Claude Switch досі працює. Виберіть Quit у її меню трею та запустіть цю версію знову.",
	"move Claude Switch to Applications first":                                                          "спочатку перемістіть Claude Switch у папку «Програми» (Applications)",
	"Could not open Settings: ":                                                                         "Не вдалося відкрити налаштування: ",
}

// tr picks the text for the current language.
func tr(english, chinese string) string {
	switch language {
	case "zh-CN":
		return chinese
	case "uk":
		if s, ok := ukStrings[english]; ok {
			return s
		}
	}
	return english
}

// languageFor maps a language tag such as "zh-Hans-CN", "zh_CN.UTF-8",
// "uk-UA", or "en-US" to a supported language, or "" when there is none.
// Traditional Chinese (zh-TW, zh-HK, zh-Hant) gets "": its readers are not
// served by Simplified Chinese.
func languageFor(tag string) string {
	t, _, _ := strings.Cut(tag, ".")
	t = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(t), "_", "-"))
	parts := strings.Split(t, "-")
	switch {
	case parts[0] == "en":
		return "en"
	case parts[0] == "uk":
		return "uk"
	case parts[0] != "zh":
		return ""
	case len(parts) == 1:
		return "zh-CN"
	}
	switch parts[1] {
	case "hans", "cn", "sg", "my":
		return "zh-CN"
	}
	return ""
}

// chooseLanguage picks the language from the setting in state.json, else
// from the first of the system's display languages.
func chooseLanguage(setting string, system []string) string {
	if setting != "" {
		if l := languageFor(setting); l != "" {
			return l
		}
		log.Printf("language %q in state.json is not supported, use en, zh-CN, or uk", setting)
	}
	if len(system) > 0 {
		switch languageFor(system[0]) {
		case "zh-CN":
			return "zh-CN"
		case "uk":
			return "uk"
		}
	}
	return "en"
}

// useLanguage sets the language of a dialog process to the tray's.
func useLanguage(l string) {
	if mapped := languageFor(l); mapped != "" {
		language = mapped
	}
}

// parseAppleLanguages reads the list "defaults read -g AppleLanguages"
// prints, such as ( "zh-Hans-CN", "en-US" ).
func parseAppleLanguages(out string) []string {
	var langs []string
	for _, line := range strings.Split(out, "\n") {
		l := strings.Trim(strings.TrimSpace(line), `",`)
		if l != "" && l != "(" && l != ")" {
			langs = append(langs, l)
		}
	}
	return langs
}
