// Package secretkey tells whether an environment variable is a secret written out in plain text.
package secretkey

import (
	"regexp"
	"strings"
)

var (
	secretName = regexp.MustCompile(`(?i)PASSWORD|PASSWD|PASSPHRASE|(^|_)PASS(_|$)|.PWD$|SECRET|TOKEN|CREDENTIAL|JWT|(^|_)SALTS?(_|$)|` +
		`ERLANG_COOKIE|(^|_)APP_KEYS?$|(API|PRIVATE|ACCESS|AUTH|SIGNING|MASTER|LOGGED_IN|NONCE|SERVICE_ROLE|HMAC|SESSION)_?KEY|ENCRYPTION_?\w*KEY`)
	shellDir  = regexp.MustCompile(`(?i)^OLDPWD$`) // .PWD$ leaves PWD itself out
	pathName  = regexp.MustCompile(`(?i)_(FILE|PATH)$`)
	flagValue = regexp.MustCompile(`(?i)^(true|false|yes|no|on|off|0|1)?$`)
	urlPass   = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.:-]*://[^/?#@\s:]*:[^?#@\s]+@`) // scheme://user:password@
)

// Plain reports whether key=value, as written in a compose file or an env file, looks like a secret written out
// literally: a secret-like name (not a *_FILE or *_PATH path) or a URL holding a password, a real value (not empty or
// a flag), and no $ (${VAR} filled in from elsewhere, or a template the app fills in itself).
func Plain(key, value string) bool {
	return Literal(key, value) && !strings.Contains(value, "$")
}

// Literal is Plain for a value already read, nothing left to fill in: single-quoted, or parsed from an env file.
func Literal(key, value string) bool {
	key, value = strings.TrimSpace(key), strings.TrimSpace(value)
	named := secretName.MatchString(key) && !shellDir.MatchString(key) && !pathName.MatchString(key)
	return (named || urlPass.MatchString(value)) && !flagValue.MatchString(value)
}
