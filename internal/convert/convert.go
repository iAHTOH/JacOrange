// Package convert holds the small value-coercion helpers shared by parsers,
// storage and HTTP layers. Centralising them keeps string/int/time conversion
// identical no matter which package decoded a record.
package convert

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// String converts any scalar record value to a string. nil becomes "".
func String(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []byte:
		return string(x)
	case fmt.Stringer:
		return x.String()
	default:
		return fmt.Sprint(x)
	}
}

// StringTrim is String with surrounding whitespace removed (used where a
// record field is written back into a trimmed database column).
func StringTrim(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case nil:
		return ""
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		return strings.TrimSpace(fmt.Sprint(x))
	}
}

// Int converts a record value to int, parsing numeric strings.
func Int(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int32:
		return int(x)
	case int64:
		return int(x)
	case float64:
		return int(x)
	case float32:
		return int(x)
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	case nil:
		return 0
	default:
		n, _ := strconv.Atoi(strings.TrimSpace(fmt.Sprint(x)))
		return n
	}
}

// Int64 is Int without the narrowing to int.
func Int64(v any) int64 {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int32:
		return int64(x)
	case int64:
		return x
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		return int64(Atoi(x))
	case nil:
		return 0
	default:
		n, _ := strconv.ParseInt(strings.TrimSpace(fmt.Sprint(x)), 10, 64)
		return n
	}
}

// Atoi parses a trimmed decimal integer with the same forgiving prefix
// behaviour numeric record fields historically used.
func Atoi(s string) int {
	s = strings.TrimSpace(s)
	n := 0
	neg := false
	for i, c := range s {
		if i == 0 && (c == '-' || c == '+') {
			neg = c == '-'
			continue
		}
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	if neg {
		return -n
	}
	return n
}

// StringSlice normalises the list shapes used in records ([]string, []any and
// comma-separated strings) into []string.
func StringSlice(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			if s, ok := it.(string); ok {
				if s = strings.TrimSpace(s); s != "" {
					out = append(out, s)
				}
			}
		}
		return out
	case string:
		if strings.TrimSpace(x) == "" {
			return nil
		}
		parts := strings.Split(x, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out
	default:
		return nil
	}
}

// IntSlice normalises the list shapes used in records into []int.
func IntSlice(v any) []int {
	switch x := v.(type) {
	case []int:
		return x
	case []int32:
		out := make([]int, 0, len(x))
		for _, it := range x {
			out = append(out, int(it))
		}
		return out
	case []any:
		out := make([]int, 0, len(x))
		for _, it := range x {
			out = append(out, Int(it))
		}
		return out
	case string:
		if strings.TrimSpace(x) == "" {
			return nil
		}
		parts := strings.Split(x, ",")
		out := make([]int, 0, len(parts))
		for _, p := range parts {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, Atoi(p))
			}
		}
		return out
	default:
		return nil
	}
}

// Time parses the timestamp representations found in record maps.
func Time(v any) time.Time {
	switch t := v.(type) {
	case time.Time:
		if t.IsZero() {
			return time.Time{}
		}
		return t
	case string:
		if strings.TrimSpace(t) == "" {
			return time.Time{}
		}
		for _, layout := range []string{
			time.RFC3339Nano,
			"2006-01-02T15:04:05.9999999Z07:00",
			"2006-01-02T15:04:05Z07:00",
			"2006-01-02T15:04:05",
		} {
			if tt, err := time.Parse(layout, t); err == nil {
				return tt
			}
		}
	}
	return time.Time{}
}
