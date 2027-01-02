//go:build attacktest

package ollama

import (
	"runtime"

	"github.com/bclml/yourbook/src/program"
)

// Pretend gets the program from elsewhere. It is never in a real build.
func Pretend(site, name string, size int64, sum string) {
	program.Hurry()
	from = site
	files = map[string]file{runtime.GOOS + "/" + runtime.GOARCH: {name, size, sum}}
}
