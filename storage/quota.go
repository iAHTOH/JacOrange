package storage

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Владельцы дневной квоты трекера.
const (
	QuotaOwnerSweep = "sweep"
	QuotaOwnerLive  = "live"
)

// QuotaSweepSharePercent — доля суточной квоты, которую может потратить
// фоновый обход. Остаток зарезервирован для LAMPA / живого поиска.
const QuotaSweepSharePercent = 80

// QuotaState — дневная квота одного трекера. Хранится в PostgreSQL, чтобы
// переживать рестарты и общую работу cron + live-поиска.
type QuotaState struct {
	Tracker       string    `json:"tracker"`
	Day           string    `json:"day"`
	Used          int       `json:"used"`
	SweepUsed     int       `json:"sweepUsed"`
	LearnedLimit  int       `json:"learnedLimit"`
	BlockedUntil  time.Time `json:"blockedUntil"`
	BlockedReason string    `json:"blockedReason"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// QuotaReservation — результат попытки занять одну единицу квоты.
type QuotaReservation struct {
	Allowed bool
	State   QuotaState
	Reason  string
}

// QuotaDay возвращает локальную дату DST-безопасным ключом дневной квоты.
func QuotaDay(t time.Time) string {
	return t.In(time.Local).Format("2006-01-02")
}

// QuotaSweepLimit — сколько единиц может потратить фоновый обход.
func QuotaSweepLimit(limit int) int {
	if limit <= 0 {
		return 0
	}
	return limit * QuotaSweepSharePercent / 100
}

// QuotaReserve применяет попытку резервирования к состоянию. Мутирует st:
// при смене дня счётчики сбрасываются, при разрешении увеличиваются used и
// sweepUsed. Логика общая для всех бэкендов.
func QuotaReserve(st *QuotaState, owner, day string, now time.Time) (bool, string) {
	if owner != QuotaOwnerSweep && owner != QuotaOwnerLive {
		return false, "unknown quota owner"
	}
	day = strings.TrimSpace(day)
	if day == "" {
		day = QuotaDay(now)
	}
	if st.Day != day {
		st.Day = day
		st.Used = 0
		st.SweepUsed = 0
		st.BlockedUntil = time.Time{}
		st.BlockedReason = ""
	}
	if !st.BlockedUntil.IsZero() {
		if now.Before(st.BlockedUntil) {
			reason := st.BlockedReason
			if reason == "" {
				reason = "quota is blocked"
			}
			return false, reason
		}
		st.BlockedUntil = time.Time{}
		st.BlockedReason = ""
	}
	if st.LearnedLimit > 0 {
		if owner == QuotaOwnerSweep && st.Used >= QuotaSweepLimit(st.LearnedLimit) {
			return false, fmt.Sprintf("sweep budget is %d%% of the daily limit (%d/%d)",
				QuotaSweepSharePercent, st.Used, st.LearnedLimit)
		}
		if st.Used >= st.LearnedLimit {
			return false, fmt.Sprintf("daily limit is spent (%d/%d)", st.Used, st.LearnedLimit)
		}
	}
	st.Used++
	if owner == QuotaOwnerSweep {
		st.SweepUsed++
	}
	st.UpdatedAt = now.UTC()
	return true, ""
}

// QuotaRefund возвращает ранее зарезервированную единицу, если запрос не
// состоялся или трекер не списал просмотр/скачивание.
func QuotaRefund(st *QuotaState, owner, day string) {
	if st.Day != day {
		return
	}
	if st.Used > 0 {
		st.Used--
	}
	if owner == QuotaOwnerSweep && st.SweepUsed > 0 {
		st.SweepUsed--
	}
}

// QuotaRecordLimit сохраняет лимит. exact=true — точное число из ответа
// трекера; exact=false — вычисленное опытным путём (записывается только если
// лимит ещё неизвестен, чтобы не перезаписать точное значение).
func QuotaRecordLimit(st *QuotaState, limit int, exact bool) {
	if limit <= 0 {
		return
	}
	if exact || st.LearnedLimit == 0 {
		st.LearnedLimit = limit
	}
}

// QuotaBlock открывает окно ожидания после ответа трекера о лимите.
func QuotaBlock(st *QuotaState, until time.Time, reason string) {
	st.BlockedUntil = until.UTC()
	st.BlockedReason = reason
	st.UpdatedAt = time.Now().UTC()
}

// QuotaStore — часть storage.Store для дневных квот трекеров.
// Вынесена в отдельный интерфейс для документации; Store её включает.
type QuotaStore interface {
	LoadQuota(ctx context.Context, tracker string) (QuotaState, error)
	ReserveQuota(ctx context.Context, tracker, owner, day string, now time.Time) (QuotaReservation, error)
	RefundQuota(ctx context.Context, tracker, owner, day string) error
	RecordQuotaLimit(ctx context.Context, tracker string, limit int, exact bool) error
	BlockQuota(ctx context.Context, tracker string, until time.Time, reason string) error
}
