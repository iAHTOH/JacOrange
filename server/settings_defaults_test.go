package server

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"jacorange/app"
)

// Ограничения формы не должны запрещать сохранение штатного конфига.
// В частности, нули P2P означают значения по умолчанию, а не ошибку:
// min="1" в закрытом разделе блокировал сохранение любых других настроек.
func TestSettingsAcceptsDefaultConfigNumbers(t *testing.T) {
	raw, err := json.Marshal(app.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	inputRE := regexp.MustCompile(`<input\b[^>]*>`)
	attrRE := regexp.MustCompile(`([\w-]+)="([^"]*)"`)
	count := 0
	for _, input := range inputRE.FindAllString(readWWW(t, "settings.html"), -1) {
		attrs := map[string]string{}
		for _, match := range attrRE.FindAllStringSubmatch(input, -1) {
			attrs[match[1]] = match[2]
		}
		path := attrs["data-path"]
		if attrs["type"] != "number" || path == "" {
			continue
		}
		count++
		var value any = config
		for _, key := range strings.Split(path, ".") {
			object, ok := value.(map[string]any)
			if !ok {
				t.Fatalf("путь %s отсутствует в конфигурации", path)
			}
			value = object[key]
		}
		// Поля с omitempty в JSON отсутствуют, когда равны нулю — это
		// штатное состояние для «значение по умолчанию».
		var number float64
		if value != nil {
			var ok bool
			number, ok = value.(float64)
			if !ok {
				t.Fatalf("%s: ожидалось число, получено %T", path, value)
			}
		}
		for _, bound := range []string{"min", "max"} {
			if attrs[bound] == "" {
				continue
			}
			limit, err := strconv.ParseFloat(attrs[bound], 64)
			if err != nil {
				t.Fatalf("%s: неверное ограничение %s: %v", path, bound, err)
			}
			if bound == "min" && number < limit || bound == "max" && number > limit {
				t.Errorf("%s: значение по умолчанию %g нарушает %s=%g и блокирует сохранение формы", path, number, bound, limit)
			}
		}
	}
	if count == 0 {
		t.Fatal("в форме не найдены числовые поля")
	}
}
