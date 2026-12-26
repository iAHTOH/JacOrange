package storage

import (
	"jacorange/internal/convert"
)

func asString(v any) string { return convert.String(v) }

func asInt(v any) int { return convert.Int(v) }

func asStringSlice(v any) []string {
	if arr, ok := v.([]any); ok {
		out := make([]string, 0, len(arr))
		for _, it := range arr {
			out = append(out, asString(it))
		}
		return out
	}
	if arr2, ok := v.([]string); ok {
		return arr2
	}
	return nil
}
