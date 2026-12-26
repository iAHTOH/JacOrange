// Package common holds the small persistence primitives shared by the cron
// parsers: task files under Data/temp and their cloning helpers.
package common

import (
	"encoding/json"
	"os"
	"path/filepath"

	"jacorange/internal/atomicfile"
)

// TaskPath is the per-tracker page task file path.
func TaskPath(dataDir, tracker string) string {
	return filepath.Join(dataDir, "temp", tracker+"_taskParse.json")
}

// LoadTasks decodes one tracker task file. A missing file yields the zero
// value and no error, matching the parsers' first-run behaviour.
func LoadTasks[T any](dataDir, tracker string) (T, error) {
	var out T
	b, err := os.ReadFile(TaskPath(dataDir, tracker))
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return out, err
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return out, err
	}
	return out, nil
}

// SaveTasks atomically writes v to the tracker task file.
func SaveTasks[T any](dataDir, tracker string, v T) error {
	path := TaskPath(dataDir, tracker)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return atomicfile.Write(path, b, 0o644)
}

// EnsureTaskMap returns a non-nil map so callers can always index and save.
func EnsureTaskMap[T any](m map[string][]T) map[string][]T {
	if m == nil {
		return map[string][]T{}
	}
	return m
}

// CloneTaskMap copies a category -> page-task map deeply enough that callers
// can iterate a snapshot while another goroutine updates p.tasks.
func CloneTaskMap[T any](in map[string][]T) map[string][]T {
	out := make(map[string][]T, len(in))
	for k, list := range in {
		v := make([]T, len(list))
		copy(v, list)
		out[k] = v
	}
	return out
}

// CloneNestedTaskMap is CloneTaskMap for the kinozal shape
// category -> argument -> tasks.
func CloneNestedTaskMap[T any](in map[string]map[string][]T) map[string]map[string][]T {
	out := make(map[string]map[string][]T, len(in))
	for k, byArg := range in {
		sub := make(map[string][]T, len(byArg))
		for arg, list := range byArg {
			v := make([]T, len(list))
			copy(v, list)
			sub[arg] = v
		}
		out[k] = sub
	}
	return out
}

// CloneTaskList copies a flat task slice.
func CloneTaskList[T any](in []T) []T {
	out := make([]T, len(in))
	copy(out, in)
	return out
}
