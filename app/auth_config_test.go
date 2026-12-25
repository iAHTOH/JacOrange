package app

import (
	"reflect"
	"strings"
	"testing"
)

// Секция auth читается из init.yaml.
func TestAuthSectionParses(t *testing.T) {
	var cfg Config
	parseYAMLIntoConfig(`auth:
  enable: true
  login: "boss"
  password_hash: "$2a$10$abcdefghijklmnopqrstuv"
`, &cfg)
	want := AuthSettings{Enable: true, Login: "boss", PasswordHash: "$2a$10$abcdefghijklmnopqrstuv"}
	if !reflect.DeepEqual(cfg.Auth, want) {
		t.Errorf("auth = %+v, want %+v", cfg.Auth, want)
	}
}

// Учётная запись переживает сохранение настроек из панели: иначе первая же
// правка формы сбрасывала бы пароль администратора.
func TestAuthRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Auth = AuthSettings{Enable: true, Login: "boss", PasswordHash: "$2a$10$abc"}
	var parsed Config
	parseYAMLIntoConfig(MarshalYAML(cfg), &parsed)
	if !reflect.DeepEqual(parsed.Auth, cfg.Auth) {
		t.Errorf("auth потерялся при пересохранении: %+v", parsed.Auth)
	}
}

// По умолчанию вход включён, логин admin, хеша нет — это и есть
// admin/admin с обязательной сменой пароля при первом входе.
func TestAuthDefaults(t *testing.T) {
	a := DefaultConfig().Auth
	if !a.Enable || a.Login != AuthDefaultLogin || a.PasswordHash != "" {
		t.Errorf("auth по умолчанию = %+v", a)
	}
	if AuthDefaultLogin != "admin" || AuthDefaultPasswd != "admin" {
		t.Errorf("умолчание должно быть admin/admin, а не %q/%q", AuthDefaultLogin, AuthDefaultPasswd)
	}
}

// Хеш пароля не должен утекать в панель через /admin/config.
func TestAuthHashMasked(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Auth.PasswordHash = "$2a$10$supersecrethash"
	if out := SafeConfigJSON(cfg); strings.Contains(out, "supersecrethash") {
		t.Errorf("password_hash не замаскирован: %s", out)
	}
}
