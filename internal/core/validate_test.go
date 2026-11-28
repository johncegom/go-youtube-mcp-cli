package core

import (
	"strings"
	"testing"
)

// ValidateLanguage guards the one caller-supplied value that reaches
// yt-dlp's --sub-langs (a regex/comma list) and errors.log. Task 22: over
// HTTP these arguments are attacker-controlled.
func TestValidateLanguage(t *testing.T) {
	ok := []string{"", "en", "vi", "de-DE", "pt-BR", "en-orig", "zh-Hans", "fil", "es-419"}
	for _, l := range ok {
		if err := ValidateLanguage(l); err != nil {
			t.Errorf("ValidateLanguage(%q) = %v, want nil", l, err)
		}
	}
	bad := []string{
		"all", "ALL", "All", ".*", "en.*", "en,de", "en.*,de.*", "--exec=x", "-x", "en\n", "en\r\nx",
		" en", "en ", "   ", "\t", "\n", "e", "english", "日本語", "en_US", "en-", "-en", "en--US",
		strings.Repeat("a", 10*1024),
	}
	for _, l := range bad {
		if err := ValidateLanguage(l); err == nil {
			t.Errorf("ValidateLanguage(%q) = nil, want error", l)
		}
	}
}

func TestValidateLanguage_ErrorDoesNotEchoInput(t *testing.T) {
	err := ValidateLanguage("--exec=EVIL\nINJECTED")
	if err == nil {
		t.Fatal("want error")
	}
	if strings.Contains(err.Error(), "EVIL") || strings.Contains(err.Error(), "\n") {
		t.Errorf("error echoes hostile input: %q", err.Error())
	}
}
