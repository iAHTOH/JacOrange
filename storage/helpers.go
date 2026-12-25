package storage

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

func asString(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

func asInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	case string:
		// strconv.Atoi avoids the heap escape of &i that Sscanf forces,
		// and runs ~10× faster on string→int conversion.
		i, _ := strconv.Atoi(strings.TrimSpace(n))
		return i
	default:
		return 0
	}
}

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
