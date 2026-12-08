package integrations

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestUpgradeKeepsTheBareLineThisMachineAlreadyTrusts checks the file this
// machine actually carried: commandWindows was the bare path, which PowerShell
// runs and Codex had therefore trusted. Installing must leave that line byte for
// byte alone, and a second run must not change anything either. Rewriting a line
// that already works would lose Codex's recorded trust and the hook would be
// skipped without a word.
func TestUpgradeKeepsTheBareLineThisMachineAlreadyTrusts(t *testing.T) {
	exe := `D:\APP\CueDex\CueDex.exe`
	installed := map[string]any{
		"hooks": map[string]any{
			"Stop": []any{
				map[string]any{
					"hooks": []any{
						map[string]any{
							"type":           "command",
							"command":        "'" + exe + "' --hook codex",
							"commandWindows": exe + " --hook codex",
							"timeout":        json.Number("3"),
						},
					},
				},
			},
		},
	}
	original, err := json.MarshalIndent(installed, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	original = append(original, '\n')

	home := t.TempDir()
	path := filepath.Join(home, "hooks.json")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	integration := CodexIntegration{Home: home, Exe: exe}

	if present, err := integration.Installed(); err != nil || !present {
		t.Fatalf("the installed line was not recognised: present %v, err %v", present, err)
	}
	if err := integration.Install(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, original) {
		t.Fatalf("the trusted line was rewritten:\n%s\nwant\n%s", after, original)
	}

	if err := integration.Install(); err != nil {
		t.Fatal(err)
	}
	again, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, after) {
		t.Fatalf("the second install changed the file:\n%s\nthen\n%s", after, again)
	}
}

// TestUpgradeRepairsTheDoubleQuotedLine checks a file written by the first
// build, whose Windows line held the path in double quotes and never ran.
func TestUpgradeRepairsTheDoubleQuotedLine(t *testing.T) {
	exe := `D:\APP\CueDex\CueDex.exe`
	quoted := `"` + exe + `" --hook codex`
	legacy := map[string]any{
		"hooks": map[string]any{
			"Stop": []any{
				map[string]any{
					"hooks": []any{
						map[string]any{
							"type":           "command",
							"command":        quoted,
							"commandWindows": quoted,
							"timeout":        json.Number("3"),
						},
					},
				},
			},
		},
	}
	original, err := json.MarshalIndent(legacy, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	path := filepath.Join(home, "hooks.json")
	if err := os.WriteFile(path, append(original, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	integration := CodexIntegration{Home: home, Exe: exe}

	if present, err := integration.Installed(); err != nil || present {
		t.Fatalf("the broken line counted as installed: %v, %v", present, err)
	}
	if err := integration.Install(); err != nil {
		t.Fatal(err)
	}
	if present, err := integration.Installed(); err != nil || !present {
		t.Fatalf("after the upgrade: installed %v, err %v", present, err)
	}

	repaired, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The file holds the path with JSON escapes, so the assertion is made on
	// what Codex will read back, not on the raw bytes.
	var onDisk map[string]any
	if err := json.Unmarshal(repaired, &onDisk); err != nil {
		t.Fatal(err)
	}
	handlers := onDisk["hooks"].(map[string]any)["Stop"].([]any)[0].(map[string]any)["hooks"].([]any)
	if len(handlers) != 1 {
		t.Fatalf("the repair left %d handlers, want one:\n%s", len(handlers), repaired)
	}
	got := handlers[0].(map[string]any)
	if want := exe + " --hook codex"; got["commandWindows"] != want {
		t.Fatalf("commandWindows = %q, want %q", got["commandWindows"], want)
	}
	if got["command"] == quoted {
		t.Fatalf("the quoted line survived:\n%s", repaired)
	}
}
