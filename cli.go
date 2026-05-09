package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/InkShaStudio/go-command"
	"golang.org/x/term"
)

const (
	defaultPortValue      = 7860
	defaultPortText       = "7860"
	serverStartupTimeout  = 10 * time.Second
	serverShutdownTimeout = 5 * time.Second
)

var (
	appPathsFunc               = defaultAppPaths
	newStoreFunc               = NewStore
	newSecretStoreFunc         = newSystemSecretStore
	startDetachedProcessFunc   = startDetachedProcess
	processRunningFunc         = isProcessRunning
	terminateProcessFunc       = terminateProcess
	openBrowserFunc            = openBrowser
	waitForServerReadyFunc     = waitForManagedServerReady
	requestManagedShutdownFunc = requestManagedShutdown
)

func buildChatCommand() *command.SCommand {
	port := command.
		NewCommandArg[string]("port").
		ChangeDescription("local web server port").
		ChangeValue(defaultPortText)

	return command.
		NewCommand("chat").
		ChangeDescription("manage local AI chat web service").
		AddArgs(port).
		AddSubCommand(
			newStartCommand(),
			newOpenCommand(),
			newKeyCommand(),
			newExportCommand(),
			newImportCommand(),
			newStopCommand(),
			newServeCommand(),
		).
		RegisterHandler(func(cmd *command.SCommand) {
			exitIfError(runStartCommand(port.Value))
		})
}

func newStartCommand() *command.SCommand {
	port := command.
		NewCommandArg[string]("port").
		ChangeDescription("local web server port").
		ChangeValue(defaultPortText)

	return command.
		NewCommand("start").
		ChangeDescription("start local AI chat web service in the background").
		AddArgs(port).
		RegisterHandler(func(cmd *command.SCommand) {
			exitIfError(runStartCommand(port.Value))
		})
}

func newOpenCommand() *command.SCommand {
	return command.
		NewCommand("open").
		ChangeDescription("open the running chat web UI in the default browser").
		RegisterHandler(func(cmd *command.SCommand) {
			exitIfError(runOpenCommand())
		})
}

func newKeyCommand() *command.SCommand {
	return command.
		NewCommand("key").
		ChangeDescription("manage the saved API key").
		AddSubCommand(
			newKeySetCommand(),
			newKeyDeleteCommand(),
			newKeyStatusCommand(),
		).
		RegisterHandler(func(cmd *command.SCommand) {
			exitIfError(fmt.Errorf("use one of: set, delete, status"))
		})
}

func newKeySetCommand() *command.SCommand {
	value := command.
		NewCommandArg[string]("value").
		ChangeDescription("API key value").
		ChangeValue("")
	fromStdin := command.
		NewCommandFlag[bool]("stdin").
		ChangeShort("i").
		ChangeDescription("read the API key from standard input")

	return command.
		NewCommand("set").
		ChangeDescription("save the API key to the secure credential store").
		AddArgs(value).
		AddFlags(fromStdin).
		RegisterHandler(func(cmd *command.SCommand) {
			exitIfError(runKeySetCommand(value.Value, fromStdin.Value))
		})
}

func newKeyDeleteCommand() *command.SCommand {
	return command.
		NewCommand("delete").
		ChangeDescription("delete the saved API key from the secure credential store").
		RegisterHandler(func(cmd *command.SCommand) {
			exitIfError(runKeyDeleteCommand())
		})
}

func newKeyStatusCommand() *command.SCommand {
	return command.
		NewCommand("status").
		ChangeDescription("show whether an API key is currently configured").
		RegisterHandler(func(cmd *command.SCommand) {
			exitIfError(runKeyStatusCommand())
		})
}

func newExportCommand() *command.SCommand {
	path := command.
		NewCommandArg[string]("file").
		ChangeDescription("destination backup file path").
		ChangeValue("")

	return command.
		NewCommand("export").
		ChangeDescription("export chats and non-sensitive settings to a JSON file").
		AddArgs(path).
		RegisterHandler(func(cmd *command.SCommand) {
			exitIfError(runExportCommand(path.Value))
		})
}

func newImportCommand() *command.SCommand {
	path := command.
		NewCommandArg[string]("file").
		ChangeDescription("backup file path to import").
		ChangeValue("")

	return command.
		NewCommand("import").
		ChangeDescription("import chats and non-sensitive settings from a JSON file").
		AddArgs(path).
		RegisterHandler(func(cmd *command.SCommand) {
			exitIfError(runImportCommand(path.Value))
		})
}

func newStopCommand() *command.SCommand {
	return command.
		NewCommand("stop").
		ChangeDescription("stop the background chat server").
		RegisterHandler(func(cmd *command.SCommand) {
			exitIfError(runStopCommand())
		})
}

func newServeCommand() *command.SCommand {
	port := command.
		NewCommandArg[string]("port").
		ChangeDescription("local web server port").
		ChangeValue(defaultPortText)

	return command.
		NewCommand("serve").
		ChangeDescription("run the managed chat web service process").
		AddArgs(port).
		RegisterHandler(func(cmd *command.SCommand) {
			exitIfError(runServeCommand(port.Value))
		})
}

func exitIfError(err error) {
	if err == nil {
		return
	}

	fmt.Fprintf(os.Stderr, "%v\n", err)
	os.Exit(1)
}

func runStartCommand(portText string) error {
	port, err := parsePort(portText)
	if err != nil {
		return err
	}

	paths, err := appPathsFunc()
	if err != nil {
		return err
	}

	state, running, err := loadRunningServerState(paths)
	if err != nil {
		return err
	}
	if running {
		return fmt.Errorf("chat server is already running at %s (PID %d)", state.URL, state.PID)
	}

	logFile, err := os.OpenFile(paths.LogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer logFile.Close()

	executable, err := os.Executable()
	if err != nil {
		return err
	}

	stopToken := newID("stop")
	pid, err := startDetachedProcessFunc(
		executable,
		[]string{"chat", "serve", strconv.Itoa(port)},
		append(os.Environ(), stopTokenEnvName+"="+stopToken),
		logFile,
		logFile,
	)
	if err != nil {
		return err
	}

	state, err = waitForServerReadyFunc(paths, port, pid, serverStartupTimeout)
	if err != nil {
		return fmt.Errorf("%w (log: %s)", err, paths.LogFile)
	}

	fmt.Printf("AI chat server running at %s\n", state.URL)
	fmt.Printf("Background process PID: %d\n", state.PID)
	fmt.Printf("Log file: %s\n", state.LogFile)
	return nil
}

func runServeCommand(portText string) error {
	port, err := parsePort(portText)
	if err != nil {
		return err
	}

	return runServer(port)
}

func runOpenCommand() error {
	paths, err := appPathsFunc()
	if err != nil {
		return err
	}

	state, err := requireRunningServer(paths)
	if err != nil {
		return err
	}

	if err := openBrowserFunc(state.URL); err != nil {
		return err
	}

	fmt.Printf("Opened %s\n", state.URL)
	return nil
}

func runStopCommand() error {
	paths, err := appPathsFunc()
	if err != nil {
		return err
	}

	state, err := requireRunningServer(paths)
	if err != nil {
		return err
	}

	if err := requestManagedShutdownFunc(state); err == nil {
		if err := waitForProcessExit(state.PID, serverShutdownTimeout); err == nil {
			fmt.Println("AI chat server stopped.")
			return nil
		}
	}

	if err := terminateProcessFunc(state.PID); err != nil {
		return err
	}
	if err := waitForProcessExit(state.PID, serverShutdownTimeout); err != nil {
		return err
	}
	if err := removeManagedServerState(paths.StateFile, state.PID); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	fmt.Println("AI chat server stopped.")
	return nil
}

func runKeySetCommand(value string, fromStdin bool) error {
	secretStore, err := newSecretStoreFunc()
	if err != nil {
		return err
	}

	apiKey, err := readAPIKeyValue(value, fromStdin)
	if err != nil {
		return err
	}

	if err := secretStore.Set(apiKey); err != nil {
		return err
	}

	fmt.Println("API key saved.")
	return nil
}

func runKeyDeleteCommand() error {
	secretStore, err := newSecretStoreFunc()
	if err != nil {
		return err
	}

	if err := secretStore.Delete(); err != nil {
		return err
	}

	fmt.Println("API key deleted.")
	return nil
}

func runKeyStatusCommand() error {
	secretStore, err := newSecretStoreFunc()
	if err != nil {
		return err
	}

	hasAPIKey, err := secretStore.Has()
	if err != nil {
		return err
	}

	if hasAPIKey {
		fmt.Println("API key is configured.")
		return nil
	}

	fmt.Println("API key is not configured.")
	return nil
}

func runExportCommand(path string) error {
	paths, err := appPathsFunc()
	if err != nil {
		return err
	}

	store, err := newStoreFunc(paths.DataFile)
	if err != nil {
		return err
	}
	defer store.Close()

	exported, err := store.Export()
	if err != nil {
		return err
	}

	payload, err := json.MarshalIndent(exported, "", "  ")
	if err != nil {
		return err
	}

	outputPath, err := resolveExportPath(path)
	if err != nil {
		return err
	}
	if err := os.WriteFile(outputPath, payload, 0o644); err != nil {
		return err
	}

	fmt.Printf("Exported chat data to %s\n", outputPath)
	return nil
}

func runImportCommand(path string) error {
	inputPath := strings.TrimSpace(path)
	if inputPath == "" {
		return fmt.Errorf("import file is required")
	}

	paths, err := appPathsFunc()
	if err != nil {
		return err
	}

	payload, err := os.ReadFile(inputPath)
	if err != nil {
		return err
	}

	// If a managed server is running, delegate the import to the running server's /api/import
	if state, running, err := loadRunningServerState(paths); err != nil {
		return err
	} else if running {
		client := &http.Client{Timeout: 15 * time.Second}
		req, err := http.NewRequest(http.MethodPost, state.URL+"/api/import", bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")

		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			return fmt.Errorf("server import failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}

		absolutePath, _ := filepath.Abs(inputPath)
		fmt.Printf("Imported chat data via running server from %s\n", absolutePath)
		return nil
	}

	// No managed server running; apply import directly to the data file
	var imported AppState
	if err := json.Unmarshal(payload, &imported); err != nil {
		return err
	}

	store, err := newStoreFunc(paths.DataFile)
	if err != nil {
		return err
	}
	defer store.Close()

	if _, err := store.ReplaceState(imported); err != nil {
		return err
	}

	absolutePath, err := filepath.Abs(inputPath)
	if err != nil {
		return err
	}

	fmt.Printf("Imported chat data from %s\n", absolutePath)
	return nil
}

func parsePort(value string) (int, error) {
	parsed, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || parsed < 1 || parsed > 65535 {
		return 0, fmt.Errorf("invalid port: %q", value)
	}

	return parsed, nil
}

func loadRunningServerState(paths appPaths) (managedServerState, bool, error) {
	state, err := loadManagedServerState(paths.StateFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return managedServerState{}, false, nil
		}
		return managedServerState{}, false, err
	}

	if state.URL == "" {
		state.URL = defaultServerURL(state.Port)
	}
	if state.DataFile == "" {
		state.DataFile = paths.DataFile
	}
	if state.LogFile == "" {
		state.LogFile = paths.LogFile
	}

	if state.PID <= 0 || !processRunningFunc(state.PID) {
		if err := removeManagedServerState(paths.StateFile, state.PID); err != nil && !errors.Is(err, os.ErrNotExist) {
			return managedServerState{}, false, err
		}
		return managedServerState{}, false, nil
	}

	return state, true, nil
}

func requireRunningServer(paths appPaths) (managedServerState, error) {
	state, running, err := loadRunningServerState(paths)
	if err != nil {
		return managedServerState{}, err
	}
	if !running {
		return managedServerState{}, fmt.Errorf("chat server is not running")
	}

	return state, nil
}

func waitForProcessExit(pid int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !processRunningFunc(pid) {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}

	if !processRunningFunc(pid) {
		return nil
	}

	return fmt.Errorf("timed out waiting for process %d to exit", pid)
}

func resolveExportPath(path string) (string, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		trimmed = fmt.Sprintf("sumi-plugin-chat-backup-%d.json", time.Now().UTC().Unix())
	}

	return filepath.Abs(trimmed)
}

func readAPIKeyValue(value string, fromStdin bool) (string, error) {
	trimmed := strings.TrimSpace(value)
	if fromStdin {
		if trimmed != "" {
			return "", fmt.Errorf("pass the API key either as an argument or through --stdin, not both")
		}

		payload, err := io.ReadAll(os.Stdin)
		if err != nil {
			return "", err
		}

		trimmed = strings.TrimSpace(string(payload))
	} else if trimmed == "" && term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, "API key: ")
		payload, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}

		trimmed = strings.TrimSpace(string(payload))
	}

	if trimmed == "" {
		return "", fmt.Errorf("API key is required")
	}

	return trimmed, nil
}
