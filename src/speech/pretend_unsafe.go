//go:build attacktest

package speech

import (
	"runtime"

	"github.com/bclml/yourbook/src/program"
)

// Pretend gets the program and the model from elsewhere. It is never in a real
// build.
func Pretend(site string, archive, model program.File) {
	program.Hurry()
	from, models, usual = site, site, model
	files = map[string]program.File{runtime.GOOS + "/" + runtime.GOARCH: archive}
}
