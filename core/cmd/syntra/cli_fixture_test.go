package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func buildCLI(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "syntra")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+root)
	if out, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("CLI build failed: %v %s", e, out)
	}
	return bin
}

// Omit inherited HOME rather than reassigning a system variable. All app
// profiles and Go caches/configuration are explicitly owned fixture paths.
func fixtureEnvironment() []string {
	var env []string
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "HOME=") && !strings.HasPrefix(value, "XDG_CONFIG_HOME=") {
			env = append(env, value)
		}
	}
	return env
}
