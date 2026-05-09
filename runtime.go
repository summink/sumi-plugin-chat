package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	serverStateFilename = "server.json"
	serverLogFilename   = "server.log"
	stopTokenEnvName    = "SUMI_PLUGIN_CHAT_STOP_TOKEN"
	stopTokenHeaderName = "X-Sumi-Chat-Stop-Token"
)

type appPaths struct {
	AppDir    string
	DataFile  string
	StateFile string
	LogFile   string
}

type managedServerState struct {
	PID       int       `json:"pid"`
	Port      int       `json:"port"`
	URL       string    `json:"url"`
	DataFile  string    `json:"dataFile"`
	LogFile   string    `json:"logFile"`
	StopToken string    `json:"stopToken"`
	StartedAt time.Time `json:"startedAt"`
}

func defaultAppPaths() (appPaths, error) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return appPaths{}, err
	}

	appDir := filepath.Join(configDir, "sumi-plugin-chat")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		return appPaths{}, err
	}

	return appPaths{
		AppDir:    appDir,
		DataFile:  filepath.Join(appDir, "data.db"),
		StateFile: filepath.Join(appDir, serverStateFilename),
		LogFile:   filepath.Join(appDir, serverLogFilename),
	}, nil
}

func defaultDataFile() (string, error) {
	paths, err := defaultAppPaths()
	if err != nil {
		return "", err
	}

	return paths.DataFile, nil
}

func defaultServerURL(port int) string {
	return fmt.Sprintf("http://%s:%d", defaultServerHost, port)
}

func loadManagedServerState(path string) (managedServerState, error) {
	payload, err := os.ReadFile(path)
	if err != nil {
		return managedServerState{}, err
	}

	var state managedServerState
	if err := json.Unmarshal(payload, &state); err != nil {
		return managedServerState{}, err
	}

	return state, nil
}

func saveManagedServerState(path string, state managedServerState) error {
	payload, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}

	tempPath := path + ".tmp"
	if err := os.WriteFile(tempPath, payload, 0o644); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	return os.Rename(tempPath, path)
}

func removeManagedServerState(path string, pid int) error {
	if pid == 0 {
		return os.Remove(path)
	}

	state, err := loadManagedServerState(path)
	if err != nil {
		return err
	}
	if state.PID != pid {
		return nil
	}

	return os.Remove(path)
}

func waitForManagedServerReady(paths appPaths, port int, pid int, timeout time.Duration) (managedServerState, error) {
	deadline := time.Now().Add(timeout)
	fallbackState := managedServerState{
		PID:      pid,
		Port:     port,
		URL:      defaultServerURL(port),
		DataFile: paths.DataFile,
		LogFile:  paths.LogFile,
	}

	for time.Now().Before(deadline) {
		if !processRunningFunc(pid) {
			break
		}

		state, err := loadManagedServerState(paths.StateFile)
		if err == nil {
			if state.URL == "" {
				state.URL = defaultServerURL(port)
			}
			if state.LogFile == "" {
				state.LogFile = paths.LogFile
			}
			if state.DataFile == "" {
				state.DataFile = paths.DataFile
			}
			if state.PID == pid && isServerResponsive(state.URL) {
				return state, nil
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return managedServerState{}, err
		}

		if isServerResponsive(fallbackState.URL) {
			return fallbackState, nil
		}

		time.Sleep(200 * time.Millisecond)
	}

	return managedServerState{}, fmt.Errorf("chat server did not become ready on port %d", port)
}

func requestManagedShutdown(state managedServerState) error {
	if strings.TrimSpace(state.StopToken) == "" {
		return fmt.Errorf("missing server stop token")
	}

	request, err := http.NewRequest(http.MethodPost, state.URL+"/api/shutdown", nil)
	if err != nil {
		return err
	}
	request.Header.Set(stopTokenHeaderName, state.StopToken)

	client := &http.Client{Timeout: 3 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusAccepted && response.StatusCode != http.StatusOK {
		return fmt.Errorf("chat server shutdown request failed with status %d", response.StatusCode)
	}

	return nil
}

func isServerResponsive(url string) bool {
	client := &http.Client{Timeout: 500 * time.Millisecond}
	response, err := client.Get(url + "/api/state")
	if err != nil {
		return false
	}
	defer response.Body.Close()

	return response.StatusCode == http.StatusOK
}
