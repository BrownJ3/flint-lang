package main

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type buildDiagnostic struct {
	Message string `json:"message"`
	File    string `json:"file,omitempty"`
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
	Source  string `json:"source,omitempty"`
}

type developmentStatus struct {
	Revision   string           `json:"revision"`
	Diagnostic *buildDiagnostic `json:"diagnostic,omitempty"`
}

type development struct {
	mu     sync.RWMutex
	app    *runtimeServer
	status developmentStatus
	stop   chan struct{}
	done   chan struct{}
}

func startDevelopment(dir string, builder *appBuilder) *development {
	dev := &development{stop: make(chan struct{}), done: make(chan struct{})}
	build := func(sources appSources) {
		app, err := builder.build(sources)
		dev.mu.Lock()
		if err != nil {
			dev.status.Diagnostic = sourceDiagnostic(err, sources)
			dev.mu.Unlock()
			return
		}
		old := dev.app
		dev.app = app
		dev.status = developmentStatus{Revision: strconv.FormatInt(time.Now().UnixNano(), 36)}
		dev.mu.Unlock()
		if old != nil {
			old.workers.close()
		}
	}

	observed := readAppSources(dir)
	built := observed
	build(built)

	go func() {
		defer close(dev.done)
		ticker := time.NewTicker(150 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				next := readAppSources(dir)
				if next == observed && next != built {
					build(next)
					built = next
				}
				observed = next
			case <-dev.stop:
				return
			}
		}
	}()
	return dev
}

func (dev *development) close() {
	close(dev.stop)
	<-dev.done
	if dev.app != nil {
		dev.app.workers.close()
	}
}

var sourceLocation = regexp.MustCompile(`^(?:SyntaxError: )?(server\.fl|browser\.fl):([0-9]+):([0-9]+): (?s:(.*))$`)

func sourceDiagnostic(err error, sources appSources) *buildDiagnostic {
	diagnostic := &buildDiagnostic{Message: err.Error()}
	match := sourceLocation.FindStringSubmatch(diagnostic.Message)
	if match == nil {
		return diagnostic
	}
	diagnostic.File = match[1]
	diagnostic.Line, _ = strconv.Atoi(match[2])
	diagnostic.Column, _ = strconv.Atoi(match[3])
	diagnostic.Message = match[4]
	source := sources.server
	if diagnostic.File == "browser.fl" {
		source = sources.browser
	}
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(source, "\r\n", "\n"), "\r", "\n"), "\n")
	if diagnostic.Line > 0 && diagnostic.Line <= len(lines) {
		diagnostic.Source = lines[diagnostic.Line-1]
	}
	return diagnostic
}

func (dev *development) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	dev.mu.RLock()
	defer dev.mu.RUnlock()
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodGet {
		switch r.URL.Path {
		case "/_flint/dev/status":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			json.NewEncoder(w).Encode(dev.status)
			return
		case "/_flint/dev.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			w.Write(mustEmbed("runtime/dev.js"))
			return
		case "/_flint/style.css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			w.Write(mustEmbed("style.css"))
			return
		}

		if r.URL.Path == "/" || r.URL.Path == "/source/browser" || r.URL.Path == "/source/server" {
			page := `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Flint preview</title><link rel="stylesheet" href="/_flint/style.css"><body><main><h1>Flint preview</h1></main></body></html>`
			if dev.app != nil {
				page = string(dev.app.assets[r.URL.Path].body)
			}
			script := `<script defer id="flint-dev" data-revision="` + dev.status.Revision + `" src="/_flint/dev.js"></script>`
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(strings.Replace(page, "</body>", script+"</body>", 1)))
			return
		}
	}

	if dev.app == nil {
		fail(w, http.StatusServiceUnavailable, "Fix the build error to start the Flint app.")
		return
	}
	if revision := r.Header.Get("X-Flint-Revision"); revision != "" && revision != dev.status.Revision {
		fail(w, http.StatusConflict, "The Flint preview has changed.")
		return
	}
	dev.app.ServeHTTP(w, r)
}
