package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const usageText = `punch - track time on a punchcard server

Usage:
  punch <command> [options]

Commands:
  setup     Save server config (punch setup --url URL [--token-command CMD])
  start     Start a timer:  punch start "task description" [--date YYYY-MM-DD]
  stop      Stop the running timer
  status    Show the running timer and today's totals
  entries   List entries:   punch entries [--from YYYY-MM-DD] [--to YYYY-MM-DD]
  edit      Edit an entry:  punch edit ID [--description TEXT] [--duration 1:30]
            [--billable true|false] [--date YYYY-MM-DD]
  delete    Delete an entry: punch delete ID
  export    Export a month as Kimai JSON: punch export [--month YYYY-MM] [-o FILE]

Options accepted by every command:
  --json    Print the raw JSON response (stable output for scripts and LLMs)
  --help    Show command-specific help

Configuration:
  punch setup writes ~/.config/punchcard/config.json. API keys are created on
  the punchcard profile page and are never passed as command line arguments:
  use --token-command (e.g. "pass show punchcard") to fetch the key from a
  password manager, or export PUNCHCARD_TOKEN before running setup to store
  it in the config file. PUNCHCARD_URL and PUNCHCARD_TOKEN always override
  the config file.

Exit codes:
  0 success, 1 error (message on stderr), 2 usage error
`

// Exit codes returned by run.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

// File permissions: the config file holds the API key, exports are plain data.
const (
	configDirPerm  = 0o700
	configFilePerm = 0o600
	exportFilePerm = 0o644
)

// printf writes formatted output, ignoring write errors on stdout/stderr.
func printf(writer io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(writer, format, args...)
}

// printLine writes a line of output, ignoring write errors on stdout/stderr.
func printLine(writer io.Writer, args ...any) {
	_, _ = fmt.Fprintln(writer, args...)
}

// Static errors for configuration and usage problems.
var (
	errNotConfigured = errors.New(
		"no server configured: run 'punch setup --url <server-url> --token <api-key>' " +
			"or set PUNCHCARD_URL and PUNCHCARD_TOKEN (create an API key on the profile page)")
	errURLAndTokenRequired = errors.New(
		"--url plus an API key are required; pass the key via --token-command " +
			"(e.g. 'pass show punchcard') or the PUNCHCARD_TOKEN environment variable")
	errTokenCommandEmpty   = errors.New("token command produced no output")
	errUnknownCommand      = errors.New("unknown command")
	errDescriptionRequired = errors.New("a task description is required, e.g. punch start \"write report\"")
	errEntryIDRequired     = errors.New("an entry id is required; find it with 'punch entries'")
	errBillableInvalid     = errors.New("--billable must be 'true' or 'false'")
	errNoEditFields        = errors.New("nothing to change; pass --description, --duration, --billable, or --date")
)

// cliConfig is the on-disk configuration written by 'punch setup'. Token and
// TokenCommand are alternatives: TokenCommand is a shell command whose output
// is the API key, so the secret never has to live in the config file.
type cliConfig struct {
	URL          string `json:"url"`
	Token        string `json:"token,omitempty"`
	TokenCommand string `json:"token_command,omitempty"`
}

// configPath returns the path of the CLI configuration file, following the
// XDG base directory spec via os.UserConfigDir.
func configPath() (string, error) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("failed to locate config directory: %w", err)
	}

	return filepath.Join(configDir, "punchcard", "config.json"), nil
}

// loadConfig resolves the server URL and API key from the environment or the
// config file. Environment variables win so scripts can override the file.
func loadConfig() (cliConfig, error) {
	config := cliConfig{
		URL:          os.Getenv("PUNCHCARD_URL"),
		Token:        os.Getenv("PUNCHCARD_TOKEN"),
		TokenCommand: "",
	}

	if config.URL != "" && config.Token != "" {
		return config, nil
	}

	err := mergeFileConfig(&config)
	if err != nil {
		return cliConfig{}, err
	}

	err = resolveToken(&config)
	if err != nil {
		return cliConfig{}, err
	}

	if config.URL == "" || config.Token == "" {
		return cliConfig{}, errNotConfigured
	}

	return config, nil
}

// mergeFileConfig fills unset fields from the config file, if it exists.
func mergeFileConfig(config *cliConfig) error {
	path, err := configPath()
	if err != nil {
		return err
	}

	data, err := os.ReadFile(path) //nolint:gosec // Fixed, user-owned config path.
	if err != nil {
		return nil //nolint:nilerr // A missing config file is fine; env vars may be enough.
	}

	var fileConfig cliConfig

	err = json.Unmarshal(data, &fileConfig)
	if err != nil {
		return fmt.Errorf("failed to parse %s: %w", path, err)
	}

	if config.URL == "" {
		config.URL = fileConfig.URL
	}

	if config.Token == "" {
		config.Token = fileConfig.Token
		config.TokenCommand = fileConfig.TokenCommand
	}

	return nil
}

// resolveToken runs the configured token command (if any) to obtain the API key.
func resolveToken(config *cliConfig) error {
	if config.Token != "" || config.TokenCommand == "" {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()

	// The user configured this command themselves, so executing it is intended.
	output, err := exec.CommandContext(ctx, "sh", "-c", config.TokenCommand).Output() //nolint:gosec // G204
	if err != nil {
		return fmt.Errorf("token command %q failed: %w", config.TokenCommand, err)
	}

	config.Token = strings.TrimSpace(string(output))
	if config.Token == "" {
		return fmt.Errorf("%w: %q", errTokenCommandEmpty, config.TokenCommand)
	}

	return nil
}

// saveConfig writes the configuration file with owner-only permissions since
// it contains the API key.
func saveConfig(config cliConfig) (string, error) {
	path, err := configPath()
	if err != nil {
		return "", err
	}

	err = os.MkdirAll(filepath.Dir(path), configDirPerm)
	if err != nil {
		return "", fmt.Errorf("failed to create config directory: %w", err)
	}

	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to encode config: %w", err)
	}

	err = os.WriteFile(path, append(data, '\n'), configFilePerm)
	if err != nil {
		return "", fmt.Errorf("failed to write config: %w", err)
	}

	return path, nil
}

// run dispatches the subcommand and returns the process exit code.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		printf(stdout, "%s", usageText)

		return exitOK
	}

	command, commandArgs := args[0], args[1:]

	handler, known := commandHandlers()[command]
	if !known {
		printf(stderr, "error: %v: %q\n\n%s", errUnknownCommand, command, usageText)

		return exitUsage
	}

	err := handler(commandArgs, stdout)
	if errors.Is(err, flag.ErrHelp) {
		return exitOK
	}

	if err != nil {
		printf(stderr, "error: %v\n", err)

		return exitCodeFor(err)
	}

	return exitOK
}

// commandHandler executes one subcommand.
type commandHandler func(args []string, stdout io.Writer) error

// commandHandlers maps subcommand names to their implementations.
func commandHandlers() map[string]commandHandler {
	return map[string]commandHandler{
		"setup":   cmdSetup,
		"start":   cmdStart,
		"stop":    cmdStop,
		"status":  cmdStatus,
		"entries": cmdEntries,
		"edit":    cmdEdit,
		"delete":  cmdDelete,
		"export":  cmdExport,
	}
}

// exitCodeFor distinguishes usage errors from runtime errors.
func exitCodeFor(err error) int {
	if errors.Is(err, errURLAndTokenRequired) || errors.Is(err, errDescriptionRequired) ||
		errors.Is(err, errEntryIDRequired) || errors.Is(err, errBillableInvalid) || errors.Is(err, errNoEditFields) {
		return exitUsage
	}

	return exitError
}

// parseWithPositional parses flags that may be preceded by one positional
// argument (e.g. 'punch edit 42 --duration 1:30'), which the standard flag
// package would otherwise treat as the end of flag parsing.
func parseWithPositional(flags *flag.FlagSet, args []string) (string, error) {
	positional := ""

	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		positional = args[0]
		args = args[1:]
	}

	err := flags.Parse(args)
	if err != nil {
		return "", fmt.Errorf("failed to parse flags: %w", err)
	}

	if positional == "" {
		positional = flags.Arg(0)
	}

	return positional, nil
}

// newFlagSet creates a flag set with a --json flag shared by all commands.
func newFlagSet(name string, stdout io.Writer, jsonOut *bool) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stdout)
	flags.BoolVar(jsonOut, "json", false, "print the raw JSON response")

	return flags
}

// cmdSetup validates the credentials against the server and saves them.
// The API key is never accepted as a command line argument (it would end up
// in shell history and process listings): it comes from --token-command or
// from the PUNCHCARD_TOKEN environment variable.
func cmdSetup(args []string, stdout io.Writer) error {
	var (
		jsonOut      bool
		serverURL    string
		tokenCommand string
	)

	flags := newFlagSet("setup", stdout, &jsonOut)
	flags.StringVar(&serverURL, "url", "", "punchcard server URL, e.g. https://punchcard.example.com")
	flags.StringVar(&tokenCommand, "token-command", "",
		"shell command that prints the API key, e.g. 'pass show punchcard'")

	err := flags.Parse(args)
	if err != nil {
		return fmt.Errorf("failed to parse flags: %w", err)
	}

	// Prefer the token command; fall back to the environment for one-off setup.
	apiKey := ""
	if tokenCommand == "" {
		apiKey = os.Getenv("PUNCHCARD_TOKEN")
	}

	if serverURL == "" || (apiKey == "" && tokenCommand == "") {
		return errURLAndTokenRequired
	}

	config := cliConfig{
		URL:          strings.TrimRight(serverURL, "/"),
		Token:        apiKey,
		TokenCommand: tokenCommand,
	}

	// Fail early with a clear message when the URL, key, or command is wrong.
	resolved := config

	err = resolveToken(&resolved)
	if err != nil {
		return err
	}

	err = newClient(resolved, jsonOut).ping()
	if err != nil {
		return fmt.Errorf("could not reach the server with these credentials: %w", err)
	}

	path, err := saveConfig(config)
	if err != nil {
		return err
	}

	if jsonOut {
		printf(stdout, "{\"saved\": %q}\n", path)

		return nil
	}

	printf(stdout, "Saved configuration to %s\n", path)
	printLine(stdout, "Try: punch status")

	return nil
}
