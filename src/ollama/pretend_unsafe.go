//go:build attacktest

package ollama

import (
	"runtime"
	"time"
)

// Pretend gets the program from elsewhere. It is never in a real build.
func Pretend(site, name string, size int64, sum string) {
	from, pause = site, 10*time.Millisecond
	files = map[string]file{runtime.GOOS + "/" + runtime.GOARCH: {name, size, sum}}
}
