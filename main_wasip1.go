package main

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	cliamp "github.com/Axenide/cliamp-plugin-axworker/sdk"
)

const tickID = "axworker-tick"

var activeWorker *worker

func main() {}

func init() { cliamp.Handle = handle }

func loadConfig() (workerConfig, error) {
	var values map[string]string
	if err := cliamp.Call("config", nil, &values); err != nil {
		return workerConfig{}, err
	}
	debug, _ := strconv.ParseBool(values["debug"])
	heartbeat, _ := strconv.ParseInt(values["heartbeat"], 10, 64)
	if heartbeat <= 0 {
		heartbeat = 60
	}
	lookup, err := strconv.ParseBool(values["lookup_covers"])
	config := workerConfig{
		WorkerURL:    strings.TrimRight(strings.TrimSpace(values["worker_url"]), "/"),
		Secret:       values["secret"],
		Debug:        debug,
		DebugFile:    strings.TrimSpace(values["debug_file"]),
		Heartbeat:    heartbeat,
		LookupCovers: lookup || err != nil,
	}
	if !debug {
		var secret string
		if err := cliamp.Call("credentials.get", map[string]string{"key": "secret"}, &secret); err == nil && secret != "" {
			config.Secret = secret
		}
	}
	return config, nil
}

type playbackEvent struct {
	Title, Artist, Album, Path, Status string
	Stream, Live                       bool
	Duration                           int
	StreamTitle                        string `json:"stream_title"`
}

func (event playbackEvent) track() trackEvent {
	live := event.Live || event.StreamTitle != ""
	if !live && event.Stream {
		var current playbackEvent
		if err := cliamp.Call("track.get", nil, &current); err == nil && current.Path == event.Path {
			live = current.Live
		} else {
			live = event.Duration <= 0
		}
	}
	return trackEvent{Title: event.Title, Artist: event.Artist, Album: event.Album, Path: event.Path, Live: live}
}

func handle(method string, params json.RawMessage) (any, error) {
	if activeWorker == nil {
		config, err := loadConfig()
		if err != nil {
			return nil, err
		}
		activeWorker = newWorker(config, cliampHost{})
	}
	now := time.Now().Unix()
	switch method {
	case "app.start":
		if activeWorker.hasTarget() {
			if err := cliamp.Call("timer.every", map[string]any{"id": tickID, "seconds": 1}, nil); err != nil {
				cliampHost{}.Log("warn", "could not start heartbeat and cover timer: "+err.Error())
			}
		}
	case "track.change", "playback.state":
		var event playbackEvent
		if err := json.Unmarshal(params, &event); err != nil {
			return nil, err
		}
		switch {
		case method == "track.change":
			activeWorker.TrackChanged(event.track(), true, now)
		case event.Status == "stopped":
			activeWorker.Stop(now)
		case event.Status == "playing" || event.Status == "paused":
			activeWorker.PlaybackState(event.track(), event.Status == "playing", now)
		}
	case "timer":
		var timer struct{ ID string }
		if err := json.Unmarshal(params, &timer); err != nil {
			return nil, err
		}
		if timer.ID == tickID {
			activeWorker.Tick(now)
		}
	case "playback.stop":
		activeWorker.Stop(now)
	case "app.quit":
		activeWorker.Quit(now)
	case "command.status":
		return json.RawMessage(activeWorker.Status()), nil
	}
	return nil, nil
}

type cliampHost struct{}

func (cliampHost) HTTP(method, url string, headers map[string]string, body string) (int, string) {
	params := map[string]any{"method": method, "url": url, "headers": headers}
	if body != "" {
		params["body"] = body
	}
	var response struct {
		Status int
		Body   string
	}
	if err := cliamp.Call("http.request", params, &response); err != nil {
		return 0, err.Error()
	}
	return response.Status, response.Body
}

func (cliampHost) DebugWrite(path, payload string) error {
	return cliamp.Call("fs.write", map[string]string{"path": path, "content": payload}, nil)
}

func (cliampHost) StoreGet(key string) string {
	var value json.RawMessage
	if err := cliamp.Call("store.get", map[string]string{"key": key}, &value); err != nil {
		return ""
	}
	return string(value)
}

func (host cliampHost) StoreSet(key, value string) {
	if err := cliamp.Call("store.set", map[string]any{"key": key, "value": json.RawMessage(value)}, nil); err != nil {
		host.Log("warn", "could not persist cover cache: "+err.Error())
	}
}

func (cliampHost) Log(level, message string) {
	_ = cliamp.Call("log", map[string]string{"level": level, "message": message}, nil)
}
