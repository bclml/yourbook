package speech

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/bclml/yourbook/src/program"
	"github.com/bclml/yourbook/src/tools"
)

// The build of whisper.cpp that we know. For a newer one, change it together
// with the sizes and sums, which its page on GitHub lists. The workflow "model"
// tries it. There is none for Macs.
const build = "b5907"

const title = "the speech program"

var (
	from  = "https://github.com/ggml-org/whisper.cpp/releases/download/" + build + "/"
	files = map[string]program.File{
		"windows/amd64": {URL: "whisper-bin-x64.zip", Size: 9168428, Sum: "ecca07b277d943e9b9f4712856a144b857271a6b333104e511e1988e80db582b"},
		"windows/arm64": {URL: "whisper-bin-win-cpu-arm64.zip", Size: 4379517, Sum: "4e522946827dcbc517d3cd7ee8d6cfe760e8143076924ac8513622694aa3ccfd"},
		"linux/amd64":   {URL: "whisper-bin-ubuntu-x64.tar.gz", Size: 10413708, Sum: "a6199027fe5b4239c84171d2bca4c0ff44ec86a515494d5a39b237b212d429bd"},
		"linux/arm64":   {URL: "whisper-bin-ubuntu-arm64.tar.gz", Size: 4623550, Sum: "da2e86ac058e1db0281167355428665b82c0d92e4506d186a3894bec55ceefef"},
	}

	models = "https://huggingface.co/ggerganov/whisper.cpp/resolve/5359861c739e955e79d9a303bcbc70fb988958b1/"
	// The usual one understands better. The small one is for small computers.
	usual = program.File{Title: "the speech model", URL: "ggml-base.bin", Size: 147951465, Sum: "60ed5bc3dd14eea856493d334349b405782ddcaf0028d4b5df4088345fba2efe"}
	small = program.File{Title: "the speech model", URL: "ggml-tiny.bin", Size: 77691713, Sum: "be07e048e1e599ad46341c8d2a135645097a538221678b7acdd1b1919c6e1b21"}
)

// program finds the one that the person installed, or else ours.
func (e *Ear) program() string {
	if p := tools.Find(command); p != "" {
		return p
	}
	for _, in := range []string{"Release", "*"} { // one folder deep
		for _, end := range []string{".exe", ""} {
			if found, _ := filepath.Glob(filepath.Join(e.dir, "program-"+build, in, command+end)); len(found) > 0 {
				return found[0]
			}
		}
	}
	return ""
}

// missing is what there is to download.
func (e *Ear) missing(memory int64) (all []program.File) {
	if f, ok := files[runtime.GOOS+"/"+runtime.GOARCH]; ok && e.program() == "" {
		f.Title, f.URL = title, from+f.URL
		all = append(all, f)
	}
	if e.model() == "" {
		m := usual
		if memory > 0 && memory < 3<<30 {
			m = small
		}
		m.URL = models + m.URL
		all = append(all, m)
	}
	return all
}

func total(all []program.File) (size int64) {
	for _, f := range all {
		size += f.Size
	}
	return size
}

// SetUp gets what is missing, in the background. Memory is what the computer
// has, or 0.
func (e *Ear) SetUp(ctx context.Context, memory int64) error {
	all := e.missing(memory)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.now.Busy {
		return errors.New("it is being set up already")
	}
	e.now = Status{Busy: true}
	go func() {
		var err error
		size, done := total(all), int64(0)
		for _, f := range all {
			if err = e.get(ctx, f, func(part float64) {
				e.mu.Lock()
				e.now.Part = (float64(done) + part*float64(f.Size)) / float64(size)
				e.mu.Unlock()
			}); err != nil {
				break
			}
			done += f.Size
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		e.now = Status{}
		if err != nil {
			e.now.Problem = err.Error()
		}
	}()
	return nil
}

func (e *Ear) get(ctx context.Context, f program.File, progress func(float64)) error {
	if err := os.MkdirAll(e.dir, 0o755); err != nil {
		return err
	}
	to := filepath.Join(e.dir, f.URL[strings.LastIndex(f.URL, "/")+1:])
	if err := program.Fetch(ctx, f, to, progress); err != nil || f.Title != title {
		return err
	}
	ready := filepath.Join(e.dir, "program-"+build)
	if err := errors.Join(os.RemoveAll(ready), os.Mkdir(ready, 0o755)); err != nil {
		return err
	}
	err := program.Unpack(ctx, to, ready, needed)
	if err == nil {
		err = e.try(ctx)
	}
	if err != nil {
		return errors.Join(err, os.RemoveAll(ready))
	}
	old, _ := filepath.Glob(filepath.Join(e.dir, "program-*"))
	for _, dir := range old {
		if dir != ready {
			_ = os.RemoveAll(dir)
		}
	}
	return os.Remove(to)
}

// needed leaves out the makers' other programs and tests.
func needed(name string) bool {
	name = strings.ToLower(name[strings.LastIndex(name, "/")+1:])
	return strings.HasPrefix(name, command) || name == "license" ||
		(strings.HasSuffix(name, ".dll") || strings.Contains(name, ".so")) && (strings.Contains(name, "ggml") || strings.Contains(name, "whisper"))
}

// try sees whether it runs here at all.
func (e *Ear) try(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	run := e.program()
	if run != "" && tools.Quiet(ctx, run, "--help").Run() == nil {
		return nil
	}
	if runtime.GOOS == "windows" {
		return errors.New("the speech program doesn't run on this computer. It needs Microsoft's free “Visual C++ Redistributable”. Install that, and press the button again")
	}
	return errors.New("the speech program doesn't run on this computer. Its system may be too old for it")
}
