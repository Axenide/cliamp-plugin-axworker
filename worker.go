package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type workerConfig struct {
	WorkerURL    string
	Secret       string
	Debug        bool
	DebugFile    string
	Heartbeat    int64
	LookupCovers bool
}

type trackEvent struct {
	Title, Artist, Album, Path string
	Live                       bool
}

type workerHost interface {
	HTTP(method, url string, headers map[string]string, body string) (status int, response string)
	DebugWrite(path, payload string) error
	StoreGet(key string) string
	StoreSet(key, value string)
	Log(level, message string)
}

const (
	coverCacheKey   = "covers"
	coverCacheLimit = 200
	workerRetry     = 5
)

type metadata struct {
	Title    string `json:"title"`
	Artist   string `json:"artist"`
	Album    string `json:"album"`
	CoverURL string `json:"coverUrl"`
	URL      string `json:"url"`
}

type statePayload struct {
	metadata
	Playing bool `json:"playing"`
}

type coverResult struct {
	Cover string `json:"cover"`
	URL   string `json:"url"`
}

type coverCache struct {
	Order []string               `json:"order"`
	Map   map[string]coverResult `json:"map"`
}

type coverLookup struct {
	key, id, videoURL, term string
	step                    int
}

type worker struct {
	config            workerConfig
	host              workerHost
	track             trackEvent
	state             statePayload
	cache             coverCache
	pending           *coverLookup
	lookupStarted     bool
	dirty, failed     bool
	lastAttempt       int64
	lastSent          int64
	sent, sentPlaying bool
	closed            bool
}

func newWorker(config workerConfig, host workerHost) *worker {
	if config.Heartbeat <= 0 {
		config.Heartbeat = 60
	}
	if config.Debug {
		if config.DebugFile == "" {
			host.Log("warn", "debug is on but no debug_file configured; nothing will be written")
		}
	} else {
		switch {
		case config.WorkerURL == "":
			host.Log("warn", "no worker_url configured and debug is off; nothing will be sent")
		case config.Secret == "":
			host.Log("warn", "worker_url set but secret is missing; the worker will reject requests")
		}
	}
	w := &worker{config: config, host: host, cache: coverCache{Map: make(map[string]coverResult)}}
	if config.LookupCovers && w.hasTarget() {
		var stored coverCache
		if json.Unmarshal([]byte(host.StoreGet(coverCacheKey)), &stored) == nil {
			for _, key := range stored.Order {
				if entry := stored.Map[key]; entry.Cover != "" {
					w.rememberCover(key, entry)
				}
			}
		}
	}
	return w
}

func (w *worker) TrackChanged(track trackEvent, playing bool, now int64) {
	w.updateTrack(track, playing, now, true)
}

func (w *worker) PlaybackState(track trackEvent, playing bool, now int64) {
	w.updateTrack(track, playing, now, false)
}

func (w *worker) updateTrack(track trackEvent, playing bool, now int64, explicitChange bool) {
	if w.closed {
		return
	}
	sameTrack := track.Title == w.track.Title && track.Artist == w.track.Artist && track.Path == w.track.Path
	if sameTrack && !explicitChange && track.Album == "" {
		track.Album = w.track.Album
	}
	if !sameTrack || track.Album != w.track.Album {
		w.setTrack(track, playing, now)
	} else if playing != w.state.Playing {
		w.state.Playing, w.dirty = playing, true
		w.push(now)
	}
	if playing || explicitChange {
		w.startLookup()
	}
}

func (w *worker) setTrack(track trackEvent, playing bool, now int64) {
	w.track = track
	w.state = statePayload{metadata: metadata{Title: track.Title, Artist: track.Artist, Album: track.Album}, Playing: playing}
	w.pending, w.lookupStarted = nil, false
	w.dirty = true
	w.push(now)
}

func (w *worker) Tick(now int64) {
	if w.closed {
		return
	}
	if w.dirty && w.push(now) {
		return
	}
	if w.pending != nil {
		if !w.probeCover() && w.dirty {
			w.push(now)
		}
		return
	}
	if w.state.Playing && w.sent && now-w.lastSent >= w.config.Heartbeat {
		w.dirty = true
		w.push(now)
	}
}

func (w *worker) Stop(now int64) {
	if w.closed {
		return
	}
	if w.state.Playing {
		w.state.Playing, w.dirty = false, true
	}
	if w.pending != nil {
		w.pending, w.lookupStarted = nil, false
	}
	if w.dirty {
		w.push(now)
	}
}

func (w *worker) Quit(now int64) {
	if w.closed {
		return
	}
	w.closed, w.pending = true, nil
	w.state.Playing, w.dirty, w.failed = false, true, false
	w.push(now)
}

func (w *worker) hasTarget() bool {
	if w.config.Debug {
		return w.config.DebugFile != ""
	}
	return w.config.WorkerURL != ""
}

func (w *worker) push(now int64) bool {
	if (w.state.Title == "" && w.state.Artist == "") || !w.hasTarget() {
		w.dirty = false
		return false
	}
	if w.failed && now-w.lastAttempt < workerRetry {
		return false
	}
	payload, _ := json.Marshal(w.state)
	w.lastAttempt = now
	if w.config.Debug {
		if err := w.host.DebugWrite(w.config.DebugFile, string(payload)+"\n"); err != nil {
			w.failed = true
			w.host.Log("error", "debug write failed: "+err.Error())
			return true
		}
	} else {
		status, body := w.host.HTTP("POST", strings.TrimRight(w.config.WorkerURL, "/")+"/update", map[string]string{
			"Authorization": "Bearer " + w.config.Secret,
			"Content-Type":  "application/json",
		}, string(payload))
		if status < 200 || status >= 300 {
			w.failed = true
			w.host.Log("warn", strings.TrimSpace(fmt.Sprintf("post failed: %d %s", status, body)))
			return true
		}
	}
	w.lastSent, w.sent, w.sentPlaying = now, true, w.state.Playing
	w.dirty, w.failed = false, false
	return true
}

func (w *worker) Status() string {
	target := w.config.WorkerURL
	if w.config.Debug {
		target = "debug file: " + w.config.DebugFile
	}
	lastSent := "never"
	if w.sent {
		lastSent = time.Unix(w.lastSent, 0).UTC().Format("2006-01-02 15:04:05")
	}
	data, _ := json.Marshal(struct {
		Debug           bool     `json:"debug"`
		Target          string   `json:"target"`
		Track           metadata `json:"track"`
		LastSentPlaying bool     `json:"last_sent_playing"`
		LastSentAt      string   `json:"last_sent_at"`
		CacheEntries    int      `json:"cache_entries"`
	}{w.config.Debug, target, w.state.metadata, w.sentPlaying, lastSent, len(w.cache.Order)})
	return string(data)
}

func (w *worker) startLookup() {
	if !w.hasTarget() || !w.config.LookupCovers || w.lookupStarted || (w.track.Title == "" && w.track.Artist == "") {
		return
	}
	w.lookupStarted = true
	if id, videoURL := youtubeSource(w.track.Path); id != "" {
		w.pending = &coverLookup{key: "yt:" + id, id: id, videoURL: videoURL}
		return
	}
	if w.track.Live || w.track.Artist == "" {
		return
	}
	name := w.track.Album
	if name == "" {
		name = w.track.Title
	}
	if name != "" {
		term := w.track.Artist + " " + name
		w.pending = &coverLookup{key: "lookup:" + strings.ToLower(term), term: term}
	}
}

var youtubeIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{11,}$`)

func youtubeSource(path string) (id, videoURL string) {
	if !strings.Contains(path, "://") {
		path = "https://" + strings.TrimPrefix(path, "//")
	}
	u, err := url.Parse(path)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", ""
	}
	host := strings.ToLower(u.Hostname())
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	switch {
	case host == "youtu.be":
		id = parts[0]
	case host == "youtube.com" || strings.HasSuffix(host, ".youtube.com"):
		id = u.Query().Get("v")
		if id == "" && len(parts) >= 2 {
			switch parts[0] {
			case "shorts", "embed", "live":
				id = parts[1]
			}
		}
	}
	if !youtubeIDPattern.MatchString(id) {
		return "", ""
	}
	return id, path
}

func (w *worker) rememberCover(key string, result coverResult) {
	if _, exists := w.cache.Map[key]; !exists {
		if len(w.cache.Order) == coverCacheLimit {
			delete(w.cache.Map, w.cache.Order[0])
			w.cache.Order = w.cache.Order[1:]
		}
		w.cache.Order = append(w.cache.Order, key)
	}
	w.cache.Map[key] = result
}

func (w *worker) finishCover(result coverResult, save bool) {
	lookup := w.pending
	w.pending = nil
	if result.Cover == "" {
		return
	}
	if save {
		w.rememberCover(lookup.key, result)
		data, _ := json.Marshal(w.cache)
		w.host.StoreSet(coverCacheKey, string(data))
	}
	if lookup.videoURL != "" {
		result.URL = lookup.videoURL
	}
	w.state.CoverURL, w.state.URL, w.dirty = result.Cover, result.URL, true
}

func (w *worker) probeCover() bool {
	lookup := w.pending
	if cached, ok := w.cache.Map[lookup.key]; ok {
		w.finishCover(cached, false)
		return false
	}
	if lookup.id != "" {
		base := "https://i.ytimg.com/vi/" + lookup.id + "/"
		candidates := [...]string{"maxresdefault.jpg", "hq720.jpg", "mqdefault.jpg"}
		cover := base + candidates[lookup.step]
		if lookup.step == 2 {
			w.finishCover(coverResult{Cover: cover, URL: lookup.videoURL}, true)
			return false
		}
		lookup.step++
		if status, _ := w.host.HTTP("HEAD", cover, nil, ""); status == 200 {
			w.finishCover(coverResult{Cover: cover, URL: lookup.videoURL}, true)
		}
		return true
	}
	term := strings.ReplaceAll(url.QueryEscape(lookup.term), "+", "%20")
	if lookup.step == 0 {
		lookup.step++
		status, body := w.host.HTTP("GET", "https://itunes.apple.com/search?term="+term+"&media=music&entity=song&limit=1", nil, "")
		var data struct {
			Results []struct {
				Artwork string `json:"artworkUrl100"`
				URL     string `json:"trackViewUrl"`
			} `json:"results"`
		}
		if status == 200 && json.Unmarshal([]byte(body), &data) == nil && len(data.Results) > 0 && data.Results[0].Artwork != "" {
			r := data.Results[0]
			w.finishCover(coverResult{Cover: strings.ReplaceAll(r.Artwork, "100x100bb", "300x300bb"), URL: r.URL}, true)
		}
		return true
	}
	status, body := w.host.HTTP("GET", "https://api.deezer.com/search?q="+term+"&limit=1", nil, "")
	var data struct {
		Data []struct {
			Album struct {
				Cover string `json:"cover_big"`
			} `json:"album"`
			URL string `json:"link"`
		} `json:"data"`
	}
	if status == 200 && json.Unmarshal([]byte(body), &data) == nil && len(data.Data) > 0 {
		r := data.Data[0]
		w.finishCover(coverResult{Cover: r.Album.Cover, URL: r.URL}, true)
	} else {
		w.pending = nil
	}
	return true
}
