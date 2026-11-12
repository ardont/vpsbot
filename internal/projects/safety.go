package projects

import (
	"os"
	"path/filepath"
	"regexp"
)

type DangerRule struct {
	Regex  *regexp.Regexp
	Reason string
}

var dangerRules = []DangerRule{
	{
		Regex:  regexp.MustCompile(`(?i)\brm\s+-[a-z]*r[a-z]*f[a-z]*\s+([/~*]|(\.\./)+|\$HOME)`),
		Reason: "Удаление системных или корневых директорий (rm -rf)",
	},
	{
		Regex:  regexp.MustCompile(`(?i)\brm\s+-[a-z]*f[a-z]*r[a-z]*\s+([/~*]|(\.\./)+|\$HOME)`),
		Reason: "Удаление системных или корневых директорий (rm -fr)",
	},
	{
		Regex:  regexp.MustCompile(`(?i)\bmkfs(\.[a-z0-9]+)?\b`),
		Reason: "Форматирование файловой системы (mkfs)",
	},
	{
		Regex:  regexp.MustCompile(`(?i)\bdd\s+.*of=/dev/(sd[a-z]|nvme|vd[a-z]|null|zero)`),
		Reason: "Прямая перезапись блочного устройства (dd of=/dev/...)",
	},
	{
		Regex:  regexp.MustCompile(`(?i):\(\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`),
		Reason: "Форк-бомба (исчерпание дескрипторов процессов)",
	},
	{
		Regex:  regexp.MustCompile(`(?i)\bchmod\s+-[a-z]*R[a-z]*\s+777\s+([/~]|/etc|/var|/usr)`),
		Reason: "Сброс прав доступа системных директорий (chmod -R 777)",
	},
	{
		Regex:  regexp.MustCompile(`(?i)\b(shutdown|reboot|poweroff|init\s+[06])\b`),
		Reason: "Перезагрузка или выключение сервера",
	},
	{
		Regex:  regexp.MustCompile(`(?i)(curl|wget)\s+.*\|\s*(ba)?sh`),
		Reason: "Загрузка и выполнение внешнего скрипта через пайп (| bash)",
	},
	{
		Regex:  regexp.MustCompile(`(?i)>\s*/dev/(sd[a-z]|nvme|vd[a-z])`),
		Reason: "Прямая запись в блочный диск сервера",
	},
}

// CheckContentSafety checks whether a command string or script content contains dangerous commands.
func CheckContentSafety(content string) (isDangerous bool, reason string) {
	for _, rule := range dangerRules {
		if rule.Regex.MatchString(content) {
			return true, rule.Reason
		}
	}
	return false, ""
}

// CheckFileSafety reads the file and scans it for dangerous commands.
func CheckFileSafety(filePath string) (isDangerous bool, reason string) {
	cleanPath := filepath.Clean(filePath)
	data, err := os.ReadFile(cleanPath)
	if err != nil {
		// If cannot read, cannot verify safety
		return false, ""
	}

	return CheckContentSafety(string(data))
}
