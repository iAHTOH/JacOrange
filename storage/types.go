// Package storage содержит общие модели данных и доменную логику
// хранилища торрентов, не зависящую от конкретного бэкенда (файлового
// или PostgreSQL).
package storage

import "time"

// TorrentDetails — запись торрента в том виде, в каком её читают и
// сохраняют парсеры, поиск и HTTP-обработчики.
type TorrentDetails map[string]any

// TorrentInfo — метаданные bucket-ключа в индексе корзин.
type TorrentInfo struct {
	UpdateTime time.Time `json:"updateTime"`
	FileTime   int64     `json:"fileTime"`
}

// MasterEntry — пара «ключ bucket-а → метаданные» для синхронизации и
// упорядоченных обходов.
type MasterEntry struct {
	Key   string
	Value TorrentInfo
}

// SearchParams — параметры поиска Jackett/Torznab/Lampa.
type SearchParams struct {
	APIKey        string
	Query         string
	Title         string
	TitleOriginal string
	Year          int
	IsSerial      int
	CategoryRaw   string
	UserAgent     string
	ImdbID        string
}

// TorrentsParams — параметры поиска /api/v1.0/torrents.
type TorrentsParams struct {
	Search    string
	AltName   string
	Exact     bool
	Type      string
	Sort      string
	Tracker   string
	Voice     string
	VideoType string
	Relased   int
	Quality   int
	Season    int
}

// QualityRowJSON — агрегированная строка таблицы качеств тайтла.
type QualityRowJSON struct {
	Qualitys   []int     `json:"qualitys"`
	Types      []string  `json:"types"`
	Languages  []string  `json:"languages"`
	CreateTime time.Time `json:"createTime"`
	UpdateTime time.Time `json:"updateTime"`
}

// TrackerStats — сводка по одному трекеру: сколько записей он дал,
// у скольких есть магнит и какие bucket-ключи эти записи содержат.
type TrackerStats struct {
	Tracker       string   `json:"tracker"`
	Total         int      `json:"total"`
	WithMagnet    int      `json:"withMagnet"`
	WithoutMagnet int      `json:"withoutMagnet"`
	Keys          []string `json:"keys"`
	KeysCount     int      `json:"keysCount"`
}

// JackettResult — результат поиска в формате Jackett JSON.
type JackettResult struct {
	Results []TorrentDetails
	RqNum   bool
}
