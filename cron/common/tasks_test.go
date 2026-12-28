package common

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

type testTask struct {
	Page int    `json:"page"`
	When string `json:"when"`
}

func TestTaskFileRoundTripAndMissingFile(t *testing.T) {
	dir := t.TempDir()
	got, err := LoadTasks[map[string][]testTask](dir, "kinozal")
	if err != nil {
		t.Fatalf("LoadTasks missing: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("missing task file decoded %v", got)
	}

	in := map[string][]testTask{"1": {{Page: 0, When: "today"}}}
	if err := SaveTasks(dir, "kinozal", in); err != nil {
		t.Fatalf("SaveTasks: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "temp", "kinozal_taskParse.json")); err != nil {
		t.Fatalf("task file not at expected path: %v", err)
	}
	back, err := LoadTasks[map[string][]testTask](dir, "kinozal")
	if err != nil {
		t.Fatalf("LoadTasks: %v", err)
	}
	if !reflect.DeepEqual(back, in) {
		t.Errorf("round trip = %#v, want %#v", back, in)
	}
}

func TestCloneTaskMapIsDeep(t *testing.T) {
	in := map[string][]testTask{"a": {{Page: 1}}}
	out := CloneTaskMap(in)
	out["a"][0].Page = 99
	out["b"] = []testTask{{Page: 2}}
	if in["a"][0].Page != 1 || len(in) != 1 {
		t.Fatalf("CloneTaskMap shares storage: %#v", in)
	}
	nested := CloneNestedTaskMap(map[string]map[string][]testTask{
		"c": {"arg": {{Page: 3}}},
	})
	nested["c"]["arg"][0].Page = 77
	if in["a"][0].Page != 1 || nested["c"]["arg"][0].Page != 77 {
		t.Fatal("nested clone check failed")
	}
}
