// Package secretkey tells whether an environment variable is a secret written out in plain text.
package secretkey

import (
	"regexp"
	"strings"
)

var (
	secretName = regexp.MustCompile(`(?i)PASSWORD|PASSWD|SECRET|TOKEN|API_?KEY|PRIVATE_?KEY|ACCESS_?KEY|ENCRYPTION_?KEY`)
	pathName   = regexp.MustCompile(`(?i)_(FILE|PATH)$`)
	flagValue  = regexp.MustCompile(`(?i)^(true|false|yes|no|on|off|0|1)?$`)
)

// Plain reports whether key=value, as written in a compose file or an env file, looks like a secret written out
// literally: a secret-like name (not a *_FILE or *_PATH path), a real value (not empty or a flag), and no $ (${VAR}
// filled in from elsewhere, or a template the app fills in itself).
func Plain(key, value string) bool {
	return Literal(key, value) && !strings.Contains(value, "$")
}

// Literal is Plain for a value already read, nothing left to fill in: single-quoted, or parsed from an env file.
func Literal(key, value string) bool {
	key, value = strings.TrimSpace(key), strings.TrimSpace(value)
	return secretName.MatchString(key) && !pathName.MatchString(key) && !flagValue.MatchString(value)
}
