package main

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// buildFlint compiles the real program, because a built app is a copy of it.
func buildFlint(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("building Flint needs Go")
	}
	program := filepath.Join(t.TempDir(), "flint")
	if runtime.GOOS == "windows" {
		program += ".exe"
	}
	if output, err := exec.Command("go", "build", "-o", program, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	return program
}

// startApp runs a program until the test ends and returns its address.
func startApp(t *testing.T, program, directory string, args ...string) string {
	t.Helper()
	command := exec.Command(program, args...)
	command.Dir = directory
	command.Env = append(os.Environ(), "FLINT_PORT=0", "FLINT_HOST=", "FLINT_DATA_DIR=")
	var problems bytes.Buffer
	command.Stderr = &problems
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	})
	line, _ := bufio.NewReader(output).ReadString('\n')
	address := regexp.MustCompile(`http://\S+`).FindString(line)
	if address == "" {
		_ = command.Process.Kill()
		t.Fatalf("no address in %q: %s", line, problems.String())
	}
	return strings.TrimSuffix(address, "/")
}

func TestBuiltAppRunsAlone(t *testing.T) {
	flint := buildFlint(t)
	// An empty folder: the built app must not need the sources, Flint, or anything else.
	alone := t.TempDir()
	built := filepath.Join(alone, "issues.exe")
	if output, err := exec.Command(flint, "build", "issues", "-o", built).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	address := startApp(t, built, alone)
	request := func(method, path, body string) (int, string) {
		t.Helper()
		request, err := http.NewRequest(method, address+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		content, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, string(content)
	}
	if status, reply := request("POST", "/rpc/list_issues", "[false]"); status != 200 || strings.TrimSpace(reply) != "[]" {
		t.Fatalf("list returned %d: %s", status, reply)
	}
	if status, reply := request("POST", "/rpc/save_issue", `["","",{"title":"First","details":"","closed":false}]`); status != 200 || !strings.Contains(reply, `"saved"`) {
		t.Fatalf("create returned %d: %s", status, reply)
	}
	if status, reply := request("POST", "/rpc/list_issues", "[false]"); status != 200 || !strings.Contains(reply, `"First"`) {
		t.Fatalf("list after saving returned %d: %s", status, reply)
	}
	for _, path := range []string{"/", "/browser.fl", "/server.fl", "/source/server", "/_flint/browser.js"} {
		if status, reply := request("GET", path, ""); status != 200 || reply == "" {
			t.Fatalf("%s returned %d", path, status)
		}
	}
	// Only the shared part of server.fl may leave the server.
	if _, shared := request("GET", "/server.fl", ""); strings.Contains(shared, "sqlite_query") {
		t.Fatal("the built app shows private server code")
	}
	if _, err := os.Stat(filepath.Join(alone, "data", "app.sqlite3")); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(built, "run").CombinedOutput(); err == nil || !strings.Contains(string(output), "built Flint app") {
		t.Fatalf("a built app accepted arguments: %s", output)
	}
}

func TestBuildProblems(t *testing.T) {
	directory := t.TempDir()
	var output, problems bytes.Buffer
	for _, args := range [][]string{{}, {"issues", "feedback"}, {"issues", "--fast"}, {"issues", "--target", "linux"}, {"issues", "--target", "linux/../x"}, {"issues", "-o"}} {
		if err := buildCommand(args, &output, &problems); err == nil || err.Error() != buildUsage {
			t.Errorf("%q returned %v", args, err)
		}
	}
	other := "plan9/" + runtime.GOARCH
	if err := buildCommand([]string{"issues", "--target", other}, &output, &problems); err == nil || !strings.Contains(err.Error(), "GOOS=plan9") {
		t.Errorf("missing target returned %v", err)
	}
	if err := buildCommand([]string{"issues", "-o", directory}, &output, &problems); err == nil || !strings.Contains(err.Error(), "not a file") {
		t.Errorf("building over a folder returned %v", err)
	}

	program := filepath.Join(directory, "program")
	if err := os.WriteFile(program, []byte("program"), 0644); err != nil {
		t.Fatal(err)
	}
	if app, err := readBuiltApp(program); app != nil || err != nil {
		t.Errorf("a plain program returned %v, %v", app, err)
	}
	built := filepath.Join(directory, "built")
	if err := writeBuiltApp(program, built, builtApp{Flint: stageSources(), Routes: []string{"one"}}); err != nil {
		t.Fatal(err)
	}
	if app, err := readBuiltApp(built); err != nil || app == nil || len(app.Routes) != 1 {
		t.Errorf("a built app returned %v, %v", app, err)
	}
	if err := writeBuiltApp(program, built, builtApp{Flint: "older"}); err != nil {
		t.Fatal(err)
	}
	if _, err := readBuiltApp(built); err == nil || !strings.Contains(err.Error(), "different version") {
		t.Errorf("another version returned %v", err)
	}
	if err := writeBuiltApp(program, built, builtApp{Flint: stageSources(), Routes: []string{"one"}}); err != nil {
		t.Fatalf("replacing an older build returned %v", err)
	}
	content, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}
	content[bytes.Index(content, []byte(`"one"`))+1] = 'x'
	if err := os.WriteFile(built, content, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readBuiltApp(built); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("one changed byte returned %v", err)
	}
	// A file it can't read could be anything, so it stays too.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		if err := os.Chmod(program, 0); err != nil {
			t.Fatal(err)
		}
		if err := writeBuiltApp(built, program, builtApp{}); !errors.Is(err, os.ErrPermission) {
			t.Errorf("building over an unreadable file returned %v", err)
		}
		if err := os.Chmod(program, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeBuiltApp(built, program, builtApp{}); err == nil || !strings.Contains(err.Error(), "isn't a built Flint app") {
		t.Errorf("building over another file returned %v", err)
	}
	if kept, err := os.ReadFile(program); err != nil || string(kept) != "program" {
		t.Errorf("the other file now holds %q, %v", kept, err)
	}
	t.Setenv("FLINT_HOST", "0.0.0.0")
	if err := run([]string{"dev", directory}); err == nil || !strings.Contains(err.Error(), "only serves this computer") {
		t.Errorf("flint dev on every address returned %v", err)
	}
	damaged := append([]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, builtAppMark...)
	if err := os.WriteFile(built, damaged, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readBuiltApp(built); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("a damaged app returned %v", err)
	}
}

func TestDeeplyNestedSource(t *testing.T) {
	vm := startEngine()
	defer vm.close()
	const depth = 5000
	source := "server fn f(x: Int) -> Int {\n" + strings.Repeat("(", depth) + "x" + strings.Repeat(")", depth) + "\n}\n"
	if _, err := compileSources(vm, appSources{server: source, browser: "fn mount() -> Bool { true }\n", serverMemory: true}); err != nil {
		t.Error(err)
	}
	if _, err := vm.eval("(function again() { return again() })()"); err == nil || !strings.Contains(err.Error(), "nested too deeply") {
		t.Errorf("endless recursion returned %v", err)
	}
}
