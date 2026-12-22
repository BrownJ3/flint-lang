package main

import (
	"bytes"
	"encoding/json"
	"html/template"
)

type sourceSegment struct {
	Text string
	Tone string
}

type sourceLine struct {
	Number   int
	Segments []sourceSegment
}

func sourcePage(vm *engine, title, description, file, raw, source string) ([]byte, error) {
	encoded, err := vm.call("sourceSections", source)
	if err != nil {
		return nil, err
	}
	var segments [][]sourceSegment
	if err := json.Unmarshal([]byte(encoded), &segments); err != nil {
		return nil, err
	}
	lines := make([]sourceLine, len(segments))
	for i, line := range segments {
		lines[i] = sourceLine{i + 1, line}
	}
	page, err := template.New("source").Parse(string(mustEmbed("runtime/source.html")))
	if err != nil {
		return nil, err
	}
	var output bytes.Buffer
	err = page.Execute(&output, struct {
		Title, Description, File, Raw string
		Lines                         []sourceLine
	}{title, description, file, raw, lines})
	return output.Bytes(), err
}
