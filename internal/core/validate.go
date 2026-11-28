package core

import (
	"errors"
	"regexp"
	"strings"
)

// languageRe admits BCP-47-shaped caption language codes: a 2-3 letter
// primary subtag plus optional -subtags of 2-8 alphanumerics ("en", "pt-BR",
// "zh-Hans", "es-419", "en-orig"). It deliberately rejects everything else.
var languageRe = regexp.MustCompile(`^[A-Za-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)

// errInvalidLanguage is static on purpose: the rejected value is
// attacker-controlled (task 22) and must not be echoed into responses/logs.
var errInvalidLanguage = errors.New(`invalid language code: use a code such as "en", "vi" or "pt-BR"`)

// ValidateLanguage checks a caller-supplied transcript language. Empty is
// valid (it means "auto-detect"). The value reaches yt-dlp's --sub-langs,
// which treats it as a regex/comma list: "all", ".*" or "en.*,de.*" would fan
// out to every auto-translated track (429s, IP reputation), and newlines or
// long values would flow into errors.log. Not an argv-injection guard —
// go-ytdlp passes the value as its own argv element.
func ValidateLanguage(language string) error {
	if language == "" {
		return nil
	}
	// "all" has the 2-3 letter shape but is yt-dlp's every-track keyword.
	if strings.EqualFold(language, "all") || !languageRe.MatchString(language) {
		return errInvalidLanguage
	}
	return nil
}
