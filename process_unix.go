//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"syscall"
)

func startDetachedProcess(executable string, args []string, env []string, stdoutFile, stderrFile *os.File) (int, error) {
	cmd := exec.Command(executable, args...)
	cmd.Env = env
	cmd.Stdout = stdoutFile
	cmd.Stderr = stderrFile
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := cmd.Start(); err != nil {
		return 0, err
	}

	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	return pid, nil
}

func isProcessRunning(pid int) bool {
	if pid <= 0 {
		return false
	}

	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func terminateProcess(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("invalid process id %d", pid)
	}

	err := syscall.Kill(pid, syscall.SIGTERM)
	if err == syscall.ESRCH {
		return nil
	}

	return err
}

func openBrowser(url string) error {
	var command string
	switch runtime.GOOS {
	case "darwin":
		command = "open"
	default:
		command = "xdg-open"
	}

	cmd := exec.Command(command, url)
	if err := cmd.Start(); err != nil {
		return err
	}

	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}

	return nil
}
