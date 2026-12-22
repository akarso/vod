//go:build !linux

package ffmpeg

import "os/exec"

func lowerPriority() {}

func dieWithParent(*exec.Cmd) {}
