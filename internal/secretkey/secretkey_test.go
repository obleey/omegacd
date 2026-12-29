package secretkey

import "testing"

func TestPlain(t *testing.T) {
	for kv, want := range map[[2]string]bool{
		{"MARIADB_ROOT_PASSWORD", "hunter2"}:    true,
		{"API_TOKEN", "abc123"}:                 true,
		{"AWS_SECRET_ACCESS_KEY", "wJalr"}:      true,
		{"apikey", "x1"}:                        true,
		{"DB_PASSWORD", "${DB_PASSWORD}"}:       false, // filled in from a (SOPS) .env
		{"DB_PASSWORD_FILE", "/run/secrets/db"}: false, // a path
		{"SSH_KEY_PATH", "/keys/id"}:            false,
		{"REQUIRE_PASSWORD", "true"}:            false, // a flag
		{"SESSION_SECRET", ""}:                  false,
		{"DB_NAME", "wordpress"}:                false, // not a secret name
		{"dataStoreEncryptionKey", "c2VjcmV0"}:  true,
		{"API_TOKEN", "a$$b"}:                   false, // a template the app may fill in
		// C6: names it missed
		{"DB_PASS", "v"}:                                true,
		{"PASS_SMTP", "v"}:                              true,
		{"PASSPORT_NUMBER", "x12"}:                      false, // PASS inside a word
		{"BYPASS_CACHE", "always"}:                      false,
		{"DB_PWD", "v"}:                                 true,
		{"PWD", "/home/app"}:                            false, // the shell's working directory
		{"OLDPWD", "/home"}:                             false,
		{"GOOGLE_CREDENTIALS", "{}x"}:                   true,
		{"AWS_CREDENTIAL", "abc"}:                       true,
		{"AUTH_KEY", "abc"}:                             true,
		{"authKey", "abc"}:                              true,
		{"JWT_KEY", "abc"}:                              true,
		{"SIGNING_KEY", "abc"}:                          true,
		{"MASTERKEY", "abc"}:                            true,
		{"PUBLIC_KEY", "ssh-ed25519 AAAA"}:              false, // not every *_KEY
		{"DATABASE_URL", "postgres://u:p@db/app"}:       true,  // a password in a URL, whatever the name
		{"REDIS_URL", "redis://:p@cache:6379"}:          true,
		{"DATABASE_URL", "postgres://u@db/app"}:         false, // no password
		{"DATABASE_URL", "postgres://u:${PW}@db/app"}:   false, // filled in
		{"HOMEPAGE", "https://example.com/a:b@c"}:       false, // : and @ in the path, not the user part
		{"APP_KEY", "base64:abc"}:                       true,
		{"APP_KEYS", "a,b"}:                             true,
		{"RABBITMQ_ERLANG_COOKIE", "abc"}:               true,
		{"WORDPRESS_LOGGED_IN_KEY", "abc"}:              true,
		{"WORDPRESS_NONCE_SALT", "abc"}:                 true,
		{"HASH_SALT", "abc"}:                            true,
		{"ACTIVE_RECORD_ENCRYPTION_PRIMARY_KEY", "abc"}: true,
		{"DATABASE_URL", "postgres://u:p/q@db/app"}:     true, // a / in the password
		{"JDBC_URL", "jdbc:postgresql://u:p@db/app"}:    true,
		{"SALTSTACK_MASTER", "salt.local"}:              false, // SALT inside a word
		{"BORG_PASSPHRASE", "abc"}:                      true,
		{"SERVICE_ROLE_KEY", "eyJ"}:                     true,
		{"HMAC_KEY", "abc"}:                             true,
		{"SESSION_KEY", "abc"}:                          true,
	} {
		if got := Plain(kv[0], kv[1]); got != want {
			t.Errorf("%s=%s: %v, want %v", kv[0], kv[1], got, want)
		}
	}
	if !Literal("API_TOKEN", "a$b") || Literal("DB_NAME", "x$y") { // read from an env file: a $ left is the value's own
		t.Error("Literal")
	}
}
