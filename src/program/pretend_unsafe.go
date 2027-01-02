//go:build attacktest

package program

import "time"

// Hurry makes the pauses between tries short. It is never in a real build.
func Hurry() { pause = 10 * time.Millisecond }
