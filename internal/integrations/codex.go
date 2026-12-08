// Package integrations installs and removes the hooks that let Codex and
// OpenCode tell CueDex a turn finished. Nothing here reads a prompt or a
// response: an integration only has to point the host at this executable.
package integrations

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrInvalidHooks means the file is not the shape Codex reads. The app never
// rewrites such a file: a wrong guess would damage a working configuration.
var ErrInvalidHooks = errors.New("integrations: hooks.json structure is not what Codex expects")

// CodexIntegration is the Stop hook in <CODEX_HOME>\hooks.json.
type CodexIntegration struct {
	// Home is <CODEX_HOME>, the directory Codex reads its configuration from.
	Home string
	// Exe is the CueDex executable the hook runs.
	Exe string
}

// CodexHome is where Codex keeps its configuration: CODEX_HOME when it is set
// and non-empty, %USERPROFILE%\.codex otherwise (the rule codex-rs uses).
func CodexHome() (string, error) {
	if home := strings.TrimSpace(os.Getenv("CODEX_HOME")); home != "" {
		return home, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".codex"), nil
}

// HooksPath is the file the hook goes into.
func (c CodexIntegration) HooksPath() string {
	return filepath.Join(c.Home, "hooks.json")
}

// StopCommand is what one Stop handler carries. Codex runs commandWindows on
// Windows and command elsewhere, and the two shells read a path differently.
type StopCommand struct {
	// Exe is the executable both lines name, kept so a handler written by an
	// earlier build can be recognised and replaced.
	Exe string
	// Windows is the line Codex runs on Windows, through PowerShell. A bare
	// path is what is written whenever the path is plain, because rewriting a
	// line that already works would lose the trust Codex recorded for it and
	// leave the hook silently skipped. PowerShell reads a bare path with a
	// space as a command name, so such a path is called through the call
	// operator, with single quotes keeping $ and & literal.
	Windows string
	// POSIX is run by sh, where quoting the path is already the right form.
	POSIX string
}

// powerShellQuote quotes a path the way PowerShell reads it. Everything inside
// single quotes is literal, and a quote itself is escaped by doubling it.
func powerShellQuote(path string) string {
	return "'" + strings.ReplaceAll(path, "'", "''") + "'"
}

// posixQuote quotes a path for sh. Inside single quotes every character is
// literal; a quote itself is closed, escaped and reopened.
func posixQuote(path string) string {
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}

// Command is the Stop handler this build writes.
func (c CodexIntegration) Command() StopCommand {
	windows := c.Exe + " " + hookArguments
	if powerShellNeedsQuoting(c.Exe) {
		windows = "& " + powerShellQuote(c.Exe) + " " + hookArguments
	}
	return StopCommand{
		Exe:     c.Exe,
		Windows: windows,
		POSIX:   posixQuote(c.Exe) + " " + hookArguments,
	}
}

// powerShellNeedsQuoting reports whether PowerShell would misread a bare path.
// A path of letters, digits and the separators below is already a plain
// command name to the parser.
func powerShellNeedsQuoting(path string) bool {
	for _, r := range path {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '\\', r == '/', r == ':', r == '.', r == '_', r == '-':
		default:
			return true
		}
	}
	return false
}

// Detected reports whether Codex looks installed on this machine. Installing
// without it is allowed, so the answer only changes what the settings panel
// says.
func (c CodexIntegration) Detected() bool {
	info, err := os.Stat(c.Home)
	return err == nil && info.IsDir()
}

// Installed reports whether the Stop hook is present and will run.
func (c CodexIntegration) Installed() (bool, error) {
	data, err := os.ReadFile(c.HooksPath())
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return HasStopHook(data, c.Command())
}

// Install adds the Stop hook, keeping everything else in the file as it was.
func (c CodexIntegration) Install() error {
	original, err := os.ReadFile(c.HooksPath())
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	updated, err := AddStopHook(original, c.Command())
	if err != nil {
		return err
	}
	if bytes.Equal(updated, original) {
		return nil
	}
	if err := os.MkdirAll(c.Home, 0o700); err != nil {
		return err
	}
	if len(original) > 0 {
		if err := backupOnce(c.HooksPath(), original); err != nil {
			return err
		}
	}
	return writeAtomic(c.HooksPath(), updated)
}

// Uninstall removes only this app's Stop handler, leaving the user's own
// handlers and every other event type alone.
func (c CodexIntegration) Uninstall() error {
	original, err := os.ReadFile(c.HooksPath())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	updated, err := RemoveStopHook(original, c.Command())
	if err != nil {
		return err
	}
	if bytes.Equal(updated, original) {
		return nil
	}
	if updated == nil {
		return os.Remove(c.HooksPath())
	}
	return writeAtomic(c.HooksPath(), updated)
}

// HasStopHook reports whether data already carries the exact lines this build
// writes. A handler left by an earlier build does not count: Install replaces
// it, and reporting it as installed here is what would keep it in place.
func HasStopHook(data []byte, command StopCommand) (bool, error) {
	root, err := parseHooks(data)
	if err != nil {
		return false, err
	}
	table, err := hooksTable(root)
	if err != nil {
		return false, err
	}
	groups, err := stopGroups(table)
	if err != nil {
		return false, err
	}
	for _, group := range groups {
		handlers, err := groupHandlers(group)
		if err != nil {
			return false, err
		}
		for _, handler := range handlers {
			if isCurrentHandler(handler, command) {
				return true, nil
			}
		}
	}
	return false, nil
}

// AddStopHook returns data with one Stop handler for command. The handler is
// put where an earlier build's handler already sits, so an upgrade repairs the
// line in place instead of leaving the old one beside it. When the current
// handler is already there, data is returned unchanged, so a second install
// leaves the file byte for byte as it was.
func AddStopHook(data []byte, command StopCommand) ([]byte, error) {
	root, err := parseHooks(data)
	if err != nil {
		return nil, err
	}
	table, err := hooksTable(root)
	if err != nil {
		return nil, err
	}
	groups, err := stopGroups(table)
	if err != nil {
		return nil, err
	}
	handler := map[string]any{
		"type":           "command",
		"command":        command.POSIX,
		"commandWindows": command.Windows,
		"timeout":        json.Number("3"),
	}
	placed := false
	var out []any
	for _, group := range groups {
		handlers, err := groupHandlers(group)
		if err != nil {
			return nil, err
		}
		var kept []any
		for _, existing := range handlers {
			if !isManagedHandler(existing, command) {
				kept = append(kept, existing)
				continue
			}
			if placed {
				// A second line of ours is redundant once one is installed.
				continue
			}
			if isCurrentHandler(existing, command) {
				// The line already runs. Keep it exactly as it is, spelling
				// included: Codex tied its trust to these bytes, and a rewrite
				// the two spellings do not require would drop the hook.
				kept = append(kept, existing)
			} else {
				kept = append(kept, handler)
			}
			placed = true
		}
		if len(kept) > 0 {
			group["hooks"] = kept
			out = append(out, group)
		}
	}
	if !placed {
		out = append(out, map[string]any{"hooks": []any{handler}})
	}
	table["Stop"] = out
	root["hooks"] = table
	updated, err := marshalHooks(root)
	if err != nil {
		return nil, err
	}
	if placed && bytes.Equal(updated, data) {
		return data, nil
	}
	return updated, nil
}

// RemoveStopHook returns data without this app's Stop handler, or nil when
// nothing else is left in the file.
func RemoveStopHook(data []byte, command StopCommand) ([]byte, error) {
	root, err := parseHooks(data)
	if err != nil {
		return nil, err
	}
	table, err := hooksTable(root)
	if err != nil {
		return nil, err
	}
	groups, err := stopGroups(table)
	if err != nil {
		return nil, err
	}
	var kept []any
	for _, group := range groups {
		handlers, err := groupHandlers(group)
		if err != nil {
			return nil, err
		}
		var keptHandlers []any
		for _, handler := range handlers {
			if !isManagedHandler(handler, command) {
				keptHandlers = append(keptHandlers, handler)
			}
		}
		if len(keptHandlers) > 0 {
			group["hooks"] = keptHandlers
			kept = append(kept, group)
		}
	}
	if len(kept) == 0 {
		delete(table, "Stop")
	} else {
		table["Stop"] = kept
	}
	if len(table) == 0 {
		delete(root, "hooks")
	} else {
		root["hooks"] = table
	}
	if len(root) == 0 {
		return nil, nil
	}
	return marshalHooks(root)
}

// parseHooks decodes the file without losing anything it does not understand:
// numbers keep their text and unknown keys keep their values.
func parseHooks(data []byte) (map[string]any, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]any{}, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var root map[string]any
	if err := decoder.Decode(&root); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidHooks, err)
	}
	if root == nil {
		return nil, ErrInvalidHooks
	}
	return root, nil
}

func hooksTable(root map[string]any) (map[string]any, error) {
	raw, ok := root["hooks"]
	if !ok {
		return map[string]any{}, nil
	}
	table, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: hooks is not an object", ErrInvalidHooks)
	}
	return table, nil
}

func stopGroups(table map[string]any) ([]map[string]any, error) {
	raw, ok := table["Stop"]
	if !ok {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%w: hooks.Stop is not a list", ErrInvalidHooks)
	}
	groups := make([]map[string]any, 0, len(list))
	for _, item := range list {
		group, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: a Stop entry is not an object", ErrInvalidHooks)
		}
		if _, err := groupHandlers(group); err != nil {
			return nil, err
		}
		groups = append(groups, group)
	}
	return groups, nil
}

func groupHandlers(group map[string]any) ([]map[string]any, error) {
	raw, ok := group["hooks"]
	if !ok {
		return nil, fmt.Errorf("%w: a Stop entry has no hooks", ErrInvalidHooks)
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%w: a Stop entry's hooks is not a list", ErrInvalidHooks)
	}
	handlers := make([]map[string]any, 0, len(list))
	for _, item := range list {
		handler, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: a handler is not an object", ErrInvalidHooks)
		}
		handlers = append(handlers, handler)
	}
	return handlers, nil
}

// isCurrentHandler says a handler already runs through the line this build
// writes. The comparison ignores case on Windows: the same file has two legal
// spellings, and the app is launched through a registry entry that does not
// have to repeat the spelling the hook recorded. Rewriting the line for that
// alone would lose the trust Codex tied to it.
func isCurrentHandler(handler map[string]any, command StopCommand) bool {
	return sameLine(effectiveWindowsLine(handler), command.Windows)
}

// sameLine compares two command lines the way the platform does: Windows
// spells a path case-insensitively, so the letter case of a path is not part of
// the line Codex runs.
func sameLine(a, b string) bool {
	if a == b {
		return true
	}
	return strings.EqualFold(a, b)
}

// effectiveWindowsLine is the line Codex runs on Windows: commandWindows when
// the handler carries one, and command otherwise, which is the fallback
// discovery applies.
func effectiveWindowsLine(handler map[string]any) string {
	if windows, ok := handler["commandWindows"].(string); ok && windows != "" {
		return windows
	}
	command, _ := handler["command"].(string)
	return command
}

// isManagedHandler says a handler is this app's. Besides the two lines this
// build writes, it accepts the forms earlier builds left behind: a bare path,
// the single-quoted call the first PowerShell-safe build wrote, and the double
// quoted path the first build wrote, which PowerShell cannot run. Recognising
// all of them is what lets an upgrade replace a line instead of adding a second
// one beside it, and lets an uninstall remove what an older install left.
func isManagedHandler(handler map[string]any, command StopCommand) bool {
	for _, field := range []string{"command", "commandWindows"} {
		value, ok := handler[field].(string)
		if !ok {
			continue
		}
		if sameLine(value, command.Windows) || sameLine(value, command.POSIX) {
			return true
		}
		if namesExe(value, command.Exe) {
			return true
		}
	}
	return false
}

// namesExe reports whether a Stop line runs exe. The line must end with this
// app's argument, and what precedes it must be that path in one of the three
// spellings a shell accepts: bare, double quoted or single quoted, optionally
// behind PowerShell's call operator.
func namesExe(value, exe string) bool {
	if exe == "" {
		return false
	}
	trimmed := strings.TrimSpace(value)
	if !strings.HasSuffix(trimmed, hookArguments) {
		return false
	}
	head := strings.TrimSpace(strings.TrimSuffix(trimmed, hookArguments))
	head = strings.TrimSpace(strings.TrimPrefix(head, "&"))
	if len(head) < 2 {
		return false
	}
	switch head[0] {
	case '"':
		if head[len(head)-1] != '"' {
			return false
		}
		head = strings.ReplaceAll(head[1:len(head)-1], `""`, `"`)
	case '\'':
		if head[len(head)-1] != '\'' {
			return false
		}
		head = strings.ReplaceAll(head[1:len(head)-1], "''", "'")
	}
	return strings.EqualFold(head, exe)
}

// hookArguments is the argument the Stop handler passes this executable.
const hookArguments = "--hook codex"

// marshalHooks renders the file the way Codex reads it. HTML escaping is
// turned off: a Stop command holds & when it uses PowerShell's call operator,
// and \u0026 in the file would be unreadable to the person who opens it.
func marshalHooks(root map[string]any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(root); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidHooks, err)
	}
	return buffer.Bytes(), nil
}

// backupOnce keeps the user's file as it was before the first install. It is
// written once and never overwritten, so a later install cannot bury the
// original.
func backupOnce(path string, original []byte) error {
	backup := path + ".cuedex-backup"
	if _, err := os.Stat(backup); err == nil {
		return nil
	}
	return writeAtomic(backup, original)
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".cuedex-*.tmp")
	if err != nil {
		return err
	}
	name := file.Name()
	if _, err := file.Write(data); err != nil {
		file.Close()
		os.Remove(name)
		return err
	}
	if err := file.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}
