package app

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// Тест: секция update читается из init.yaml целиком.
func TestUpdateSectionParses(t *testing.T) {
	var cfg Config
	parseYAMLIntoConfig(`update:
  enable: false
  check_interval: 30m
  prerelease: true
  github_token: "ghp_secret"
  docker: false
  auto: true
`, &cfg)
	want := UpdateSettings{
		Enable:        false,
		CheckInterval: "30m",
		Prerelease:    true,
		GitHubToken:   "ghp_secret",
		Docker:        false,
		Auto:          true,
	}
	if cfg.Update != want {
		t.Errorf("update = %+v, want %+v", cfg.Update, want)
	}
}

// Тест: секция переживает сохранение настроек (MarshalYAML → parse), иначе
// форма настроек молча сбрасывала бы её при следующей правке.
func TestUpdateRoundTrip(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Update = UpdateSettings{
		Enable:        true,
		CheckInterval: "2h",
		Prerelease:    true,
		GitHubToken:   "ghp_x",
		Docker:        false,
		Auto:          true,
	}
	var parsed Config
	parseYAMLIntoConfig(MarshalYAML(cfg), &parsed)
	if !reflect.DeepEqual(parsed.Update, cfg.Update) {
		t.Errorf("update потерялся при пересохранении: %+v", parsed.Update)
	}
}

// Тест: значения по умолчанию — обновление выключено (ничего не ходит в
// GitHub, пока администратор не включит или не нажмёт «Проверить»),
// интервал 6 часов, Docker OTA разрешён, автоустановка выключена.
func TestUpdateDefaults(t *testing.T) {
	u := DefaultConfig().Update
	if u.Enable {
		t.Error("обновление по умолчанию выключено: ни фоновой проверки, ни автоустановки")
	}
	if u.CheckInterval != DefaultUpdateCheckInterval.String() {
		t.Errorf("check_interval = %q, want %q", u.CheckInterval, DefaultUpdateCheckInterval)
	}
	if !u.Docker {
		t.Error("update.docker должен быть включён: без сокета он всё равно ничего не делает")
	}
	if u.Auto || u.Prerelease {
		t.Errorf("auto и prerelease по умолчанию выключены: %+v", u)
	}
}

// Тест: интервал проверки — с умолчанием, минимумом в минуту и без паники на
// мусоре в конфиге.
func TestUpdateInterval(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"", DefaultUpdateCheckInterval},
		{"6h", 6 * time.Hour},
		{"30m", 30 * time.Minute},
		{"10s", time.Minute}, // меньше минуты — прижимаем к минуте (квота GitHub)
		{"-1h", DefaultUpdateCheckInterval},
		{"0", DefaultUpdateCheckInterval},
		{"каждый час", DefaultUpdateCheckInterval},
	}
	for _, c := range cases {
		got := UpdateSettings{CheckInterval: c.in}.Interval()
		if got != c.want {
			t.Errorf("Interval(%q) = %s, want %s", c.in, got, c.want)
		}
	}
}

// Тест: токен GitHub не светится в JSON для внешних клиентов (SafeConfigJSON).
func TestUpdateTokenMasked(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Update.GitHubToken = "ghp_secret"
	out := SafeConfigJSON(cfg)
	if strings.Contains(out, "ghp_secret") {
		t.Errorf("github_token утёк в SafeConfigJSON: %s", out)
	}
}
