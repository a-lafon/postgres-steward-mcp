package db

import (
	"context"
	"os/exec"
	"syscall"
)

// shellCommand writes the command line itself: cmd does not read the quotes the way os/exec escapes them. /S makes it
// take off the outer quotes and keep the rest as written, and /D skips the AutoRun commands, which could print.
func shellCommand(ctx context.Context, command string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "cmd")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd /D /S /C "` + command + `"`}
	return cmd
}
