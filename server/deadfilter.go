package server

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"jacorange/core"
	"jacorange/storage"
)

const (
	// Живой ответ трекера держим полчаса: повторные поисковые запросы не
	// должны дёргать announce на каждый показ списка.
	deadTorrentAliveTTL = 30 * time.Minute
	// Мёртвый торрент скрываем дольше, но не навсегда: перезалив с тем же
	// info-hash или вернувшийся сидер должны снова появиться в выдаче.
	deadTorrentDeadTTL = 6 * time.Hour
	// Если трекер не дал определённого ответа (таймаут, Cloudflare, passkey),
	// перепроверяем скоро, но не на каждом запросе.
	deadTorrentUnknownTTL = 5 * time.Minute

	deadTorrentProbeTimeout = 6 * time.Second
	deadTorrentProbesPerReq = 12
)

// Ограничиваем число одновременных announce-опросов: один запрос Lampa может
// вернуть десятки строк, а трекеры не любят всплески.
var deadTorrentProbeSlots = make(chan struct{}, 4)

type deadTorrentEntry struct {
	dead      bool
	nextCheck time.Time
	// sig — отпечаток списка трекеров магнита на момент проверки. Live-поиск
	// может дозаполнить голый magnet трекерами — тогда старый вердикт
	// (особенно Unknown для магнита без tr=) больше не актуален.
	sig string
}

// deadTorrentState хранит вердикты по info-hash только в памяти. В БД ничего
// не пишем: вердикт — временное свойство сети/трекера, а не свойство записи.
type deadTorrentState struct {
	mu       sync.Mutex
	entries  map[string]deadTorrentEntry
	inflight map[string]struct{}
	// probe подменяется в тестах; nil означает core.ProbeTrackerHealth.
	probe func(context.Context, string) core.TrackerHealth
}

type deadProbeTask struct {
	hash   string
	magnet string
	title  string
	sig    string
}

// filterDeadTorrents возвращает строки, которые можно отдавать Lampa, и
// запускает фоновую проверку неизвестных/просроченных info-hash.
//
// Первый запрос всегда видит строку: проверка асинхронная. Если трекер
// ответил «unregistered/no peers», следующий запрос её уже не получит. Это
// сознательно не трогает БД и не требует полного обхода базы.
func (s *Server) filterDeadTorrents(items []storage.TorrentDetails) []storage.TorrentDetails {
	if len(items) == 0 {
		return items
	}
	keep := s.deadTorrentVisibility(items)
	out := make([]storage.TorrentDetails, 0, len(items))
	for i, item := range items {
		if keep[i] {
			out = append(out, item)
		}
	}
	return out
}

// filterDeadBucket applies the same verdicts to one storage bucket (map keyed
// by posting url) while preserving its keys.
func (s *Server) filterDeadBucket(bucket map[string]storage.TorrentDetails) map[string]storage.TorrentDetails {
	if len(bucket) == 0 {
		return bucket
	}
	keys := make([]string, 0, len(bucket))
	items := make([]storage.TorrentDetails, 0, len(bucket))
	for key, item := range bucket {
		keys = append(keys, key)
		items = append(items, item)
	}
	keep := s.deadTorrentVisibility(items)
	out := make(map[string]storage.TorrentDetails, len(bucket))
	for i, key := range keys {
		if keep[i] {
			out[key] = items[i]
		}
	}
	return out
}

// filterDeadBuckets filters the map returned by OpenReadMany.
func (s *Server) filterDeadBuckets(buckets map[string]map[string]storage.TorrentDetails) map[string]map[string]storage.TorrentDetails {
	if len(buckets) == 0 {
		return buckets
	}
	out := make(map[string]map[string]storage.TorrentDetails, len(buckets))
	for key, bucket := range buckets {
		filtered := s.filterDeadBucket(bucket)
		if len(filtered) > 0 {
			out[key] = filtered
		}
	}
	return out
}

// deadTorrentVisibility decides which rows may be shown now and schedules
// background probes for unknown or stale verdicts.
func (s *Server) deadTorrentVisibility(items []storage.TorrentDetails) []bool {
	now := time.Now()
	keep := make([]bool, len(items))
	var tasks []deadProbeTask

	s.dead.mu.Lock()
	if s.dead.entries == nil {
		s.dead.entries = make(map[string]deadTorrentEntry)
	}
	if s.dead.inflight == nil {
		s.dead.inflight = make(map[string]struct{})
	}
	for i, item := range items {
		magnet := asString(item["magnet"])
		hash, _, trackers := core.ParseMagnet(magnet)
		if hash == "" {
			keep[i] = true
			continue
		}
		sig := strings.Join(trackers, "\x00")
		entry, seen := s.dead.entries[hash]
		sigChanged := seen && entry.sig != sig
		if seen && entry.dead {
			// Скрытую строку не показываем и во время перепроверки: если
			// торрент оживёт, она вернётся только после ответа TrackerAlive.
			if !sigChanged && now.Before(entry.nextCheck) {
				continue
			}
			if _, busy := s.dead.inflight[hash]; !busy && len(tasks) < deadTorrentProbesPerReq {
				s.dead.inflight[hash] = struct{}{}
				tasks = append(tasks, deadProbeTask{hash: hash, magnet: magnet, title: asString(item["title"]), sig: sig})
			}
			continue
		}
		keep[i] = true
		due := !seen || sigChanged || !now.Before(entry.nextCheck)
		if due {
			if _, busy := s.dead.inflight[hash]; !busy && len(tasks) < deadTorrentProbesPerReq {
				s.dead.inflight[hash] = struct{}{}
				tasks = append(tasks, deadProbeTask{hash: hash, magnet: magnet, title: asString(item["title"]), sig: sig})
			}
		}
	}
	// Не даём карте расти бесконечно на сервере, который отвечает клиентам
	// весь день: просроченные записи давно не влияют на фильтрацию.
	if len(s.dead.entries) > 4096 {
		for h, e := range s.dead.entries {
			if !e.dead && e.nextCheck.Before(now) {
				delete(s.dead.entries, h)
			}
		}
	}
	s.dead.mu.Unlock()

	for _, task := range tasks {
		s.scheduleDeadProbe(task)
	}
	return keep
}

func (s *Server) scheduleDeadProbe(task deadProbeTask) {
	s.Background(func() {
		defer s.finishDeadProbe(task.hash)

		base := s.baseContext()
		select {
		case deadTorrentProbeSlots <- struct{}{}:
			defer func() { <-deadTorrentProbeSlots }()
		case <-base.Done():
			return
		}

		s.dead.mu.Lock()
		probe := s.dead.probe
		s.dead.mu.Unlock()
		if probe == nil {
			probe = func(ctx context.Context, magnet string) core.TrackerHealth {
				return core.ProbeTrackerHealth(ctx, s.deadProbeMagnet(ctx, magnet))
			}
		}
		ctx, cancel := context.WithTimeout(base, deadTorrentProbeTimeout)
		verdict := probe(ctx, task.magnet)
		cancel()

		ttl := deadTorrentUnknownTTL
		dead := false
		switch verdict {
		case core.TrackerAlive:
			ttl = deadTorrentAliveTTL
		case core.TrackerDead:
			ttl = deadTorrentDeadTTL
			dead = true
		}

		s.dead.mu.Lock()
		prev, seen := s.dead.entries[task.hash]
		if verdict == core.TrackerUnknown && seen {
			// Неопределённый повтор не меняет прежний вердикт: иначе
			// временный сбой трекера возвращал бы мёртвую строку в выдачу.
			dead = prev.dead
		}
		s.dead.entries[task.hash] = deadTorrentEntry{dead: dead, nextCheck: time.Now().Add(ttl), sig: task.sig}
		s.dead.mu.Unlock()

		switch {
		case dead && !(seen && prev.dead):
			log.Printf("deadtorrent: скрыт %s %q", task.hash, task.title)
		case !dead && seen && prev.dead && verdict == core.TrackerAlive:
			log.Printf("deadtorrent: снова виден %s %q", task.hash, task.title)
		}
	})
}

func (s *Server) finishDeadProbe(hash string) {
	s.dead.mu.Lock()
	delete(s.dead.inflight, hash)
	s.dead.mu.Unlock()
}
