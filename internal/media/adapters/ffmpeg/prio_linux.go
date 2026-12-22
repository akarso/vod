package ffmpeg

import (
	"log/slog"
	"os/exec"
	"syscall"
)

// dieWithParent kills ffmpeg when the encoder dies without stopping it.
func dieWithParent(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
}

const (
	ioprioWhoProcess = 1
	ioprioClassIdle  = 3
	ioprioClassShift = 13
)

// lowerPriority sets nice 19 and the idle I/O class on the calling thread
// (who 0 = the calling thread on Linux).
func lowerPriority() {
	if err := syscall.Setpriority(syscall.PRIO_PROCESS, 0, 19); err != nil {
		slog.Warn("ffmpeg: cannot lower CPU priority", "error", err)
	}
	if _, _, e := syscall.Syscall(syscall.SYS_IOPRIO_SET, ioprioWhoProcess, 0, ioprioClassIdle<<ioprioClassShift); e != 0 {
		slog.Warn("ffmpeg: cannot set idle I/O class", "error", e)
	}
}
