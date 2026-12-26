package convert

import (
	"encoding/json"
	"testing"
	"time"
)

func TestScalarConverters(t *testing.T) {
	if got := String(nil); got != "" {
		t.Errorf("String(nil) = %q", got)
	}
	if got := String(42); got != "42" {
		t.Errorf("String(42) = %q", got)
	}
	if got := StringTrim("  value "); got != "value" {
		t.Errorf("StringTrim = %q", got)
	}
	if got := Int(" 17 "); got != 17 {
		t.Errorf("Int = %d", got)
	}
	if got := Int(json.Number("23")); got != 23 {
		t.Errorf("Int(json.Number) = %d", got)
	}
	if got := Int64(float64(9)); got != 9 {
		t.Errorf("Int64 = %d", got)
	}
	if got := Atoi("-12x"); got != -12 {
		t.Errorf("Atoi = %d", got)
	}
}

func TestSliceAndTimeConverters(t *testing.T) {
	got := StringSlice([]any{" a ", "b", 1})
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("StringSlice = %#v", got)
	}
	if got := IntSlice("1, 2,3"); len(got) != 3 || got[2] != 3 {
		t.Fatalf("IntSlice = %#v", got)
	}
	want := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	if got := Time("2026-03-04T05:06:07Z"); !got.Equal(want) {
		t.Fatalf("Time = %v, want %v", got, want)
	}
	if got := Time("bad"); !got.IsZero() {
		t.Fatalf("Time(bad) = %v, want zero", got)
	}
}
