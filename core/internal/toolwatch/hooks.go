package toolwatch

import (
	"fmt"
	"strings"
)

// SupportedHookHarnesses lists the harnesses supported by `syntra watch hooks print`.
var SupportedHookHarnesses = []string{"claude-code", "codex", "opencode", "t3-code"}

// HookSnippet returns a ready-to-use, non-intrusive idle/turn-boundary hook
// configuration for the requested harness. The hook only reads local SQLite
// (<10ms, zero network) and never injects raw Syntra message bodies.
func HookSnippet(harness string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case "claude-code", "claude":
		return `{
  "hooks": {
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "syntra watch pending --cwd \"$PWD\""
          }
        ]
      }
    ],
    "UserPromptSubmit": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "syntra watch pending --cwd \"$PWD\" --consume"
          }
        ]
      }
    ]
  }
}
`, nil
	case "codex":
		return `# Codex (~/.codex/config.toml)
# Runs when a turn finishes without consuming pending notices (safe when stdout is hidden from the model).
# Clear notices explicitly with "syntra watch ack <thread-id>" or "--all".
notify = ["sh", "-c", "syntra watch pending --cwd \"$PWD\""]
`, nil
	case "opencode":
		return "// OpenCode (~/.config/opencode/plugins/syntra-watch.ts)\n" +
			"// Checks local watch.db on session.idle (zero network) and logs a short notice.\n" +
			"// Does not pass --consume so notices stay visible until acknowledged via \"syntra watch ack\".\n" +
			"export const SyntraWatchPlugin = async ({ $, directory }) => ({\n" +
			"  event: async ({ event }) => {\n" +
			"    if (event.type !== \"session.idle\") return;\n" +
			"    const out = await $`syntra watch pending --cwd ${directory}`.text();\n" +
			"    if (out.trim()) {\n" +
			"      console.log(out.trim());\n" +
			"    }\n" +
			"  },\n" +
			"});\n", nil
	case "t3-code", "t3":
		return `# T3 Code (turn-end / workspace hook)
# Run at turn completion or inside your T3 Code hook script:
syntra watch pending --cwd "$PWD" --session "${T3_THREAD_ID:-}"

# Notices stay pending until you run "syntra watch ack <thread-id>" (or pass --consume
# when wiring a hook whose stdout is guaranteed to reach the model).
# Run "syntra watch inbox" anytime to list pending Syntra replies with resume info.
`, nil
	default:
		return "", fmt.Errorf("unsupported harness %q; choose one of: %s", harness, strings.Join(SupportedHookHarnesses, ", "))
	}
}
