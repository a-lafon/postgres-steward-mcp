package main

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

// A signal sent to the npm launcher alone reaches the server, except SIGINT, which a terminal sends to both. The launcher
// ends with the exit code of the server.
func TestNpmLauncherForwardsSignals(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	platform, err := exec.Command(node, "-p", "process.platform + '-' + process.arch").Output() //nolint:gosec // node of the PATH
	test.NoErr(t, err)
	dir := t.TempDir()
	launcher, err := os.ReadFile("../../npm/bin/postgres-steward-mcp.js")
	test.NoErr(t, err)
	bin := filepath.Join(dir, "node_modules", "postgres-steward-mcp-"+strings.TrimSpace(string(platform)), "bin")
	test.NoErr(t, os.MkdirAll(bin, 0o750))
	test.NoErr(t, os.WriteFile(filepath.Join(dir, "launcher.js"), launcher, 0o600))
	// It stands for the server, and gives up after 5 seconds without a signal.
	const server = "#!/bin/sh\ntrap 'exit 7' TERM\ntrap 'exit 9' INT\necho ready\nfor _ in $(seq 50); do sleep 0.1; done\n"
	test.NoErr(t, os.WriteFile(filepath.Join(bin, "postgres-steward-mcp"), []byte(server), 0o700)) //nolint:gosec // an executable

	cmd := exec.Command(node, filepath.Join(dir, "launcher.js")) //nolint:gosec // written above
	out, err := cmd.StdoutPipe()
	test.NoErr(t, err)
	test.NoErr(t, cmd.Start())
	_, err = bufio.NewReader(out).ReadString('\n')
	test.NoErr(t, err)
	test.NoErr(t, cmd.Process.Signal(syscall.SIGINT))
	time.Sleep(300 * time.Millisecond) // the server has the time to end if it gets it
	test.NoErr(t, cmd.Process.Signal(syscall.SIGTERM))
	_ = cmd.Wait() // an exit code other than 0 is an error
	test.Equal(t, cmd.ProcessState.ExitCode(), 7)
}
