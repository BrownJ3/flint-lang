package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// A built app is the flint program with the compiled app added to its end. When flint starts it looks
// there first, so the result is one file that needs no compiler, sources, or other programs.
const builtAppMark = "FLINT-APP-1\n"

type builtApp struct {
	Flint  string // the version that compiled it
	Routes []string
	SQLite bool
	Image  json.RawMessage
	Assets map[string]builtAsset
}

type builtAsset struct {
	Body []byte
	Mime string
}

const buildUsage = "Usage: flint build <app-directory> [-o <file>] [--target <system>/<processor>]"

func buildCommand(args []string, stdout, stderr io.Writer) error {
	target := runtime.GOOS + "/" + runtime.GOARCH
	var directory, output string
	for i := 0; i < len(args); i++ {
		switch {
		case (args[i] == "-o" || args[i] == "--target") && i+1 < len(args):
			if args[i] == "-o" {
				output = args[i+1]
			} else {
				target = args[i+1]
			}
			i++
		case strings.HasPrefix(args[i], "-") || directory != "":
			return errors.New(buildUsage)
		default:
			directory = args[i]
		}
	}
	system, processor, ok := strings.Cut(target, "/")
	if directory == "" || !ok || system == "" || processor == "" || strings.ContainsAny(processor, `/\`) {
		return errors.New(buildUsage)
	}
	ending := ""
	if system == "windows" {
		ending = ".exe"
	}
	if output == "" {
		path, err := filepath.Abs(directory)
		if err != nil {
			return err
		}
		output = filepath.Base(path) + "-app" + ending
	}

	program, err := os.Executable()
	if err != nil {
		return err
	}
	if target != runtime.GOOS+"/"+runtime.GOARCH {
		name := "flint-" + system + "-" + processor + ending
		program = filepath.Join(filepath.Dir(program), name)
		if _, err := os.Stat(program); err != nil {
			return fmt.Errorf("building for %s needs Flint for that system at %s\nMake it in the Flint folder with: CGO_ENABLED=0 GOOS=%s GOARCH=%s go build -trimpath -ldflags='-s -w' -o bin/%s .",
				target, program, system, processor, name)
		}
	}

	sources := readAppSources(directory)
	vm := startEngine()
	app, err := prepareSources(vm, sources)
	vm.close()
	if err != nil {
		sourceDiagnostic(err, sources).print(stderr)
		return errCheckFailed
	}
	built := builtApp{Flint: stageSources(), SQLite: app.sqlite, Image: app.image, Assets: map[string]builtAsset{}}
	for route := range app.routes {
		built.Routes = append(built.Routes, route)
	}
	for path, file := range app.assets {
		built.Assets[path] = builtAsset{file.body, file.mime}
	}
	if err := writeBuiltApp(program, output, built); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Built %s for %s.\n", output, target)
	return nil
}

func writeBuiltApp(program, output string, app builtApp) (err error) {
	if info, err := os.Lstat(output); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s already exists and is not a file; choose another name with -o", output)
	} else if err == nil {
		// Replace an earlier build, even a damaged or outdated one, but nothing else.
		app, err := readBuiltApp(output)
		var unusable unusableApp
		if err != nil && !errors.As(err, &unusable) {
			return err
		}
		if app == nil && err == nil {
			return fmt.Errorf("%s already exists and isn't a built Flint app; choose another name with -o", output)
		}
	}
	content, err := json.Marshal(app)
	if err != nil {
		return err
	}
	source, err := os.Open(program)
	if err != nil {
		return err
	}
	defer source.Close()
	// Replace an older build only once the new one is complete.
	file, err := os.CreateTemp(filepath.Dir(output), ".flint-build-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = io.Copy(file, source)
	if err == nil {
		sum := sha256.Sum256(content)
		content = binary.BigEndian.AppendUint64(append(content, sum[:]...), uint64(len(content)))
		_, err = file.Write(append(content, builtAppMark...))
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := os.Chmod(file.Name(), 0755); err != nil {
		return err
	}
	return os.Rename(file.Name(), output)
}

// unusableApp is a Flint app that was damaged, or made by another version.
type unusableApp string

func (problem unusableApp) Error() string { return string(problem) }

// readBuiltApp returns the app at the end of a program, or nil when there is none.
func readBuiltApp(path string) (*builtApp, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	ending := make([]byte, 8+len(builtAppMark))
	start := info.Size() - int64(len(ending))
	if start < 0 {
		return nil, nil
	}
	if _, err := file.ReadAt(ending, start); err != nil {
		return nil, err
	}
	if string(ending[8:]) != builtAppMark {
		return nil, nil
	}
	size := binary.BigEndian.Uint64(ending)
	if start < sha256.Size || size > uint64(start-sha256.Size) {
		return nil, unusableApp("this Flint app is damaged; build it again")
	}
	content := make([]byte, size+sha256.Size)
	if _, err := file.ReadAt(content, start-int64(len(content))); err != nil {
		return nil, err
	}
	content, saved := content[:size], content[size:]
	if sum := sha256.Sum256(content); !bytes.Equal(sum[:], saved) {
		return nil, unusableApp("this Flint app is damaged; build it again")
	}
	var app builtApp
	if err := json.Unmarshal(content, &app); err != nil {
		return nil, unusableApp("this Flint app is damaged; build it again: " + err.Error())
	}
	if app.Flint != stageSources() {
		return nil, unusableApp("this app was compiled by a different version of Flint than the one inside it; rebuild both from the same version")
	}
	return &app, nil
}

func (built *builtApp) server() *runtimeServer {
	app := &runtimeServer{image: built.Image, sqlite: built.SQLite, routes: map[string]bool{}, assets: map[string]asset{}}
	for _, route := range built.Routes {
		app.routes[route] = true
	}
	for path, file := range built.Assets {
		app.assets[path] = asset{file.Body, file.Mime}
	}
	return app
}
