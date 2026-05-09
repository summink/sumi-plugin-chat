package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParsePort(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		input   string
		want    int
		wantErr bool
	}{
		{name: "default", input: "7860", want: 7860},
		{name: "trimmed", input: " 9000 ", want: 9000},
		{name: "zero", input: "0", wantErr: true},
		{name: "too large", input: "70000", wantErr: true},
		{name: "text", input: "abc", wantErr: true},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := parsePort(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parsePort(%q) expected error", tc.input)
				}
				return
			}
			if err != nil {
				t.Fatalf("parsePort(%q) error = %v", tc.input, err)
			}
			if got != tc.want {
				t.Fatalf("parsePort(%q) = %d, want %d", tc.input, got, tc.want)
			}
		})
	}
}

func TestLoadRunningServerStateRemovesStaleFile(t *testing.T) {
	paths := appPaths{
		AppDir:    t.TempDir(),
		DataFile:  filepath.Join(t.TempDir(), "data.db"),
		StateFile: filepath.Join(t.TempDir(), "server.json"),
		LogFile:   filepath.Join(t.TempDir(), "server.log"),
	}

	if err := saveManagedServerState(paths.StateFile, managedServerState{
		PID:  424242,
		Port: defaultPortValue,
		URL:  defaultServerURL(defaultPortValue),
	}); err != nil {
		t.Fatalf("saveManagedServerState() error = %v", err)
	}

	original := processRunningFunc
	processRunningFunc = func(pid int) bool { return false }
	defer func() {
		processRunningFunc = original
	}()

	_, running, err := loadRunningServerState(paths)
	if err != nil {
		t.Fatalf("loadRunningServerState() error = %v", err)
	}
	if running {
		t.Fatal("expected stale server state to be treated as not running")
	}
	if _, err := os.Stat(paths.StateFile); !os.IsNotExist(err) {
		t.Fatalf("expected stale state file to be removed, got err=%v", err)
	}
}

func TestLoadRunningServerStateReturnsNormalizedState(t *testing.T) {
	tempDir := t.TempDir()
	paths := appPaths{
		AppDir:    tempDir,
		DataFile:  filepath.Join(tempDir, "data.db"),
		StateFile: filepath.Join(tempDir, "server.json"),
		LogFile:   filepath.Join(tempDir, "server.log"),
	}

	if err := saveManagedServerState(paths.StateFile, managedServerState{
		PID:  1234,
		Port: defaultPortValue,
	}); err != nil {
		t.Fatalf("saveManagedServerState() error = %v", err)
	}

	original := processRunningFunc
	processRunningFunc = func(pid int) bool { return pid == 1234 }
	defer func() {
		processRunningFunc = original
	}()

	state, running, err := loadRunningServerState(paths)
	if err != nil {
		t.Fatalf("loadRunningServerState() error = %v", err)
	}
	if !running {
		t.Fatal("expected server state to be treated as running")
	}
	if state.URL != defaultServerURL(defaultPortValue) {
		t.Fatalf("expected URL %q, got %q", defaultServerURL(defaultPortValue), state.URL)
	}
	if state.DataFile != paths.DataFile {
		t.Fatalf("expected data file %q, got %q", paths.DataFile, state.DataFile)
	}
	if state.LogFile != paths.LogFile {
		t.Fatalf("expected log file %q, got %q", paths.LogFile, state.LogFile)
	}
}
