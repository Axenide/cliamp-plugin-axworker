package main

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

type workerCall struct {
	method, url, body string
	headers           map[string]string
}

type workerReply struct {
	status int
	body   string
}

type fakeWorkerHost struct {
	calls    []workerCall
	writes   []workerCall
	logs     []string
	storage  map[string]string
	replies  map[string]workerReply
	writeErr error
}

func (h *fakeWorkerHost) HTTP(method, url string, headers map[string]string, body string) (int, string) {
	h.calls = append(h.calls, workerCall{method, url, body, headers})
	if reply, ok := h.replies[url]; ok {
		return reply.status, reply.body
	}
	if method == "POST" {
		return 204, ""
	}
	return 404, ""
}

func (h *fakeWorkerHost) DebugWrite(path, payload string) error {
	h.writes = append(h.writes, workerCall{url: path, body: payload})
	return h.writeErr
}

func (h *fakeWorkerHost) StoreGet(key string) string { return h.storage[key] }

func (h *fakeWorkerHost) StoreSet(key, value string) {
	if h.storage == nil {
		h.storage = make(map[string]string)
	}
	h.storage[key] = value
}

func (h *fakeWorkerHost) Log(level, message string) {
	h.logs = append(h.logs, level+": "+message)
}

const updateURL = "https://worker.example/update"

func assertCallCount(t *testing.T, host *fakeWorkerHost, count int) {
	t.Helper()
	if len(host.calls) != count {
		t.Fatalf("want %d calls; got %#v", count, host.calls)
	}
}

func assertUpdate(t *testing.T, host *fakeWorkerHost, index int, body string) {
	t.Helper()
	want := workerCall{"POST", updateURL, body, map[string]string{
		"Authorization": "Bearer sekret", "Content-Type": "application/json",
	}}
	if index >= len(host.calls) || !reflect.DeepEqual(host.calls[index], want) {
		t.Fatalf("want update at #%d: %#v; got %#v", index, want, host.calls)
	}
}

func TestWorkerPlayback(t *testing.T) {
	host := &fakeWorkerHost{}
	w := newWorker(workerConfig{WorkerURL: "https://worker.example///", Secret: "sekret", Heartbeat: 10}, host)
	track := trackEvent{Title: "Everlong", Artist: "Foo Fighters", Album: "The Colour and the Shape", Path: "/track.mp3"}
	const playing = `{"title":"Everlong","artist":"Foo Fighters","album":"The Colour and the Shape","coverUrl":"","url":"","playing":true}`
	stopped := strings.Replace(playing, "true", "false", 1)
	w.TrackChanged(track, true, 1)
	assertUpdate(t, host, 0, playing)
	w.PlaybackState(track, true, 2)
	w.Tick(10)
	assertCallCount(t, host, 1)
	w.Tick(11)
	assertUpdate(t, host, 1, playing)
	w.PlaybackState(track, false, 12)
	assertUpdate(t, host, 2, stopped)
	w.Tick(50)
	assertCallCount(t, host, 3)
	w.PlaybackState(track, true, 51)
	assertUpdate(t, host, 3, playing)
	w.Stop(52)
	w.Stop(53)
	assertCallCount(t, host, 5)
	assertUpdate(t, host, 4, stopped)
	w.Quit(54)
	w.Tick(100)
	w.TrackChanged(track, true, 101)
	assertCallCount(t, host, 6)
	assertUpdate(t, host, 5, stopped)
}

func TestWorkerRetryPausedCover(t *testing.T) {
	const search = "https://itunes.apple.com/search?term=A%20Name%2B%C3%A9&media=music&entity=song&limit=1"
	const deezer = "https://api.deezer.com/search?q=A%20Name%2B%C3%A9&limit=1"
	host := &fakeWorkerHost{replies: map[string]workerReply{
		updateURL: {503, "unavailable"},
		search:    {200, `{"results":[{}]}`},
		deezer:    {200, `{"data":[{"album":{"cover_big":"https://cover.example"},"link":"https://song.example"}]}`},
	}}
	cfg := workerConfig{WorkerURL: "https://worker.example", Secret: "sekret", LookupCovers: true}
	track := trackEvent{Title: "Name+é", Artist: "A"}
	w := newWorker(cfg, host)
	w.TrackChanged(track, true, 100)
	w.PlaybackState(track, false, 101)
	w.Tick(101)
	assertCallCount(t, host, 2)
	if host.calls[1].method != "GET" || host.calls[1].url != search {
		t.Fatalf("unexpected first probe: %#v", host.calls[1])
	}
	w.Tick(102)
	assertCallCount(t, host, 3)
	if host.calls[2].method != "GET" || host.calls[2].url != deezer {
		t.Fatalf("unexpected second probe: %#v", host.calls[2])
	}
	w.Tick(104)
	assertCallCount(t, host, 3)
	const paused = `{"title":"Name+é","artist":"A","album":"","coverUrl":"https://cover.example","url":"https://song.example","playing":false}`
	w.Tick(105)
	assertUpdate(t, host, 3, paused)
	delete(host.replies, updateURL)
	w.Tick(109)
	assertCallCount(t, host, 4)
	w.Tick(110)
	assertUpdate(t, host, 4, paused)
	w.Tick(200)
	assertCallCount(t, host, 5)
	const status = `{"debug":false,"target":"https://worker.example","track":{"title":"Name+é","artist":"A","album":"","coverUrl":"https://cover.example","url":"https://song.example"},"last_sent_playing":false,"last_sent_at":"1970-01-01 00:01:50","cache_entries":1}`
	if got := w.Status(); got != status {
		t.Fatalf("status = %s", got)
	}
	host.calls = nil
	w = newWorker(cfg, host)
	w.TrackChanged(track, false, 201)
	w.Tick(202)
	assertCallCount(t, host, 2)
	assertUpdate(t, host, 1, paused)
}

func TestWorkerYouTubeAndSupersession(t *testing.T) {
	host := &fakeWorkerHost{}
	w := newWorker(workerConfig{WorkerURL: "https://worker.example", Secret: "sekret", LookupCovers: true}, host)
	track := trackEvent{Title: "Video", Path: "youtu.be/abcdefghijk", Live: true}
	w.TrackChanged(trackEvent{Title: "Abandoned", Artist: "An Artist"}, true, 1)
	w.TrackChanged(track, true, 1)
	assertCallCount(t, host, 2)
	const imageBase = "https://i.ytimg.com/vi/abcdefghijk/"
	for i, image := range []string{"maxresdefault.jpg", "hq720.jpg"} {
		w.Tick(int64(2 + i))
		assertCallCount(t, host, 3+i)
		if call := host.calls[2+i]; call.method != "HEAD" || call.url != imageBase+image {
			t.Fatalf("unexpected probe: %#v", call)
		}
	}
	w.Tick(4)
	assertUpdate(t, host, 4, `{"title":"Video","artist":"","album":"","coverUrl":"https://i.ytimg.com/vi/abcdefghijk/mqdefault.jpg","url":"https://youtu.be/abcdefghijk","playing":true}`)
	w.PlaybackState(trackEvent{Title: "Radio", Artist: "Station", Live: true, Path: "https://stream.example/?v=abcdefghijk"}, true, 5)
	w.Tick(6)
	assertCallCount(t, host, 6)
}

func TestWorkerDebugAndNoTarget(t *testing.T) {
	host := &fakeWorkerHost{writeErr: errors.New("disk full")}
	w := newWorker(workerConfig{Debug: true, DebugFile: "/state.json", WorkerURL: "https://unused.example"}, host)
	w.PlaybackState(trackEvent{Title: "Debug"}, false, 0)
	w.Tick(4)
	host.writeErr = nil
	w.Tick(5)
	assertCallCount(t, host, 0)
	write := workerCall{url: "/state.json", body: "{\"title\":\"Debug\",\"artist\":\"\",\"album\":\"\",\"coverUrl\":\"\",\"url\":\"\",\"playing\":false}\n"}
	if !reflect.DeepEqual(host.writes, []workerCall{write, write}) || !reflect.DeepEqual(host.logs, []string{"error: debug write failed: disk full"}) {
		t.Fatalf("writes=%#v; logs=%#v", host.writes, host.logs)
	}
	host = &fakeWorkerHost{}
	w = newWorker(workerConfig{WorkerURL: "https://worker.example"}, host)
	w.TrackChanged(trackEvent{Path: "/untagged.mp3"}, true, 1)
	w.Tick(2)
	assertCallCount(t, host, 0)
	if len(host.logs) != 1 || !strings.Contains(host.logs[0], "secret is missing") {
		t.Fatalf("missing secret warning: %#v", host.logs)
	}
}

func TestWorkerMissingDeliveryTargetSkipsLookups(t *testing.T) {
	for _, tt := range []struct {
		name    string
		config  workerConfig
		warning string
	}{
		{"missing endpoint", workerConfig{LookupCovers: true}, "no worker_url configured"},
		{"missing debug path", workerConfig{LookupCovers: true, Debug: true, WorkerURL: "https://unused.example"}, "no debug_file configured"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			host := &fakeWorkerHost{}
			w := newWorker(tt.config, host)
			track := trackEvent{Title: "Silent", Artist: "Artist", Path: "youtu.be/abcdefghijk"}
			w.TrackChanged(track, true, 1)
			w.Tick(2)
			w.Tick(6)
			w.Tick(100)
			w.Quit(101)
			assertCallCount(t, host, 0)
			if len(host.writes) != 0 || len(host.logs) != 1 || !strings.Contains(host.logs[0], tt.warning) {
				t.Fatalf("writes=%#v; logs=%#v", host.writes, host.logs)
			}
		})
	}
}

func TestWorkerTrackChangeKeepsRetryCooldown(t *testing.T) {
	host := &fakeWorkerHost{replies: map[string]workerReply{updateURL: {503, ""}}}
	w := newWorker(workerConfig{WorkerURL: "https://worker.example", Secret: "sekret"}, host)
	w.TrackChanged(trackEvent{Title: "First"}, true, 10)
	w.TrackChanged(trackEvent{Title: "Second"}, true, 11)
	w.PlaybackState(trackEvent{Title: "Latest"}, false, 12)
	w.Tick(14)
	assertCallCount(t, host, 1)
	delete(host.replies, updateURL)
	w.Tick(15)
	assertCallCount(t, host, 2)
	assertUpdate(t, host, 1, `{"title":"Latest","artist":"","album":"","coverUrl":"","url":"","playing":false}`)
}

func TestWorkerStopCancelsPendingLookup(t *testing.T) {
	host := &fakeWorkerHost{}
	w := newWorker(workerConfig{WorkerURL: "https://worker.example", Secret: "sekret", LookupCovers: true}, host)
	track := trackEvent{Title: "Video", Path: "youtu.be/abcdefghijk"}
	w.TrackChanged(track, true, 1)
	w.Tick(2)
	w.Stop(3)
	w.Tick(4)
	w.Tick(5)
	assertCallCount(t, host, 3)
	assertUpdate(t, host, 2, `{"title":"Video","artist":"","album":"","coverUrl":"","url":"","playing":false}`)
	w.PlaybackState(track, true, 6)
	w.Tick(7)
	assertCallCount(t, host, 5)
	if got := host.calls[4]; got.method != "HEAD" || !strings.HasSuffix(got.url, "/maxresdefault.jpg") {
		t.Fatalf("expected a fresh lookup on resume, got %#v", got)
	}
}

func TestWorkerDeduplicatesPairedTrackEvents(t *testing.T) {
	for _, order := range []string{"playback first", "track first"} {
		t.Run(order, func(t *testing.T) {
			host := &fakeWorkerHost{}
			w := newWorker(workerConfig{WorkerURL: "https://worker.example", Secret: "sekret", LookupCovers: true}, host)
			track := trackEvent{Title: "Video", Album: "Album", Path: "youtu.be/abcdefghijk"}
			first, second := w.PlaybackState, w.TrackChanged
			if order == "track first" {
				first, second = second, first
			}
			const playing = `{"title":"Video","artist":"","album":"Album","coverUrl":"","url":"","playing":true}`
			first(track, true, 1)
			assertUpdate(t, host, 0, playing)
			w.Tick(2)
			second(track, true, 2)
			assertCallCount(t, host, 2)
			w.Tick(3)
			assertCallCount(t, host, 3)
			if got := host.calls[2]; got.method != "HEAD" || !strings.HasSuffix(got.url, "/hq720.jpg") {
				t.Fatalf("duplicate event reset the pending lookup: %#v", got)
			}
			w.Stop(4)
			assertUpdate(t, host, 3, strings.Replace(playing, "true", "false", 1))
			first(track, true, 5)
			second(track, true, 5)
			assertCallCount(t, host, 5)
			assertUpdate(t, host, 4, playing)
		})
	}
}

func TestWorkerPairedEventsPreserveMetadataUpdates(t *testing.T) {
	host := &fakeWorkerHost{}
	w := newWorker(workerConfig{WorkerURL: "https://worker.example", Secret: "sekret"}, host)
	track := trackEvent{Title: "Song", Artist: "Artist", Path: "/song.mp3"}
	w.PlaybackState(track, true, 1)
	track.Album = "Album"
	w.TrackChanged(track, true, 1)
	assertUpdate(t, host, 1, `{"title":"Song","artist":"Artist","album":"Album","coverUrl":"","url":"","playing":true}`)
	withoutAlbum := track
	withoutAlbum.Album = ""
	w.PlaybackState(withoutAlbum, true, 2)
	assertCallCount(t, host, 2)
	track.Album = "Corrected Album"
	w.PlaybackState(track, true, 3)
	assertUpdate(t, host, 2, `{"title":"Song","artist":"Artist","album":"Corrected Album","coverUrl":"","url":"","playing":true}`)
	track.Title = "Corrected Song"
	w.TrackChanged(track, true, 4)
	assertUpdate(t, host, 3, `{"title":"Corrected Song","artist":"Artist","album":"Corrected Album","coverUrl":"","url":"","playing":true}`)
}
