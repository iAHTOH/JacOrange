package storage

import (
	"math"
	"time"
)

// ToFileTimeUTC converts a time to Windows FILETIME (100-ns ticks since
// 1601-01-01 UTC), the format sync clients compare.
func ToFileTimeUTC(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	const ticksPerSecond = int64(10000000)
	const ticksBetweenEpochs = int64(116444736000000000) // 100-ns ticks from 1601-01-01 to 1970-01-01 (Windows FILETIME epoch)
	return t.UTC().Unix()*ticksPerSecond + int64(t.UTC().Nanosecond())/100 + ticksBetweenEpochs
}

// NormalizeFileTime converts a FileTime that may have been generated with the
// old C# DateTime epoch (ticks since 0001-01-01) to the correct Windows FILETIME
// epoch (ticks since 1601-01-01). Values below 5e17 are assumed already correct.
// The difference between the two epochs is 504911232000000000 ticks.
func NormalizeFileTime(ft int64) int64 {
	const csharpEpochDiff = int64(504911232000000000) // 621355968000000000 - 116444736000000000
	if ft > 500_000_000_000_000_000 {
		return ft - csharpEpochDiff
	}
	return ft
}

// SyncFileTime returns the next float64-distinct value above ft.
// Torrs and similar clients compare FileTime values as float64; at magnitudes
// around 1.34e17, float64 ULP = 16 ticks (1.6 µs), so values within the same
// 16-tick bucket compare equal. Returning math.Nextafter(float64(ft)) guarantees
// col.FileTime > filetime is true in the client, advancing the sync cursor.
func SyncFileTime(ft int64) int64 {
	return int64(math.Nextafter(float64(ft), math.MaxFloat64))
}

// TorrentTime читает поле времени записи (RFC3339-строку или time.Time).
// Пустое или нечитаемое значение возвращает нулевое время.
func TorrentTime(t TorrentDetails, key string) time.Time {
	raw, ok := t[key]
	if !ok || raw == nil {
		return time.Time{}
	}
	switch v := raw.(type) {
	case string:
		return parseDotNetTime(v)
	case time.Time:
		return v
	default:
		return time.Time{}
	}
}

// ParseTime parses the timestamp layouts a record field may carry. The bool
// reports whether the value was a readable time (an empty or malformed value
// is not an error — records legitimately ship without updateTime).
func ParseTime(v string) (time.Time, bool) {
	t := parseDotNetTime(v)
	if t.IsZero() {
		return time.Time{}, false
	}
	return t, true
}

func parseDotNetTime(v string) time.Time {
	if v == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.9999999Z07:00", "2006-01-02T15:04:05Z07:00", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, v); err == nil {
			return t
		}
	}
	return time.Time{}
}
