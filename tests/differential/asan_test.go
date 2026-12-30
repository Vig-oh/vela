//go:build velaasan

package differential

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNativeSanitizerClean(t *testing.T) {
	root := filepath.Join("..", "..", "examples")
	cases := []struct {
		name string
		file string
	}{
		{"json_tool_asan", "json_tool.vela"},
		{"todo_effects_asan", "todo_effects.vela"},
		{"concurrent_wordfreq_asan", "concurrent_wordfreq.vela"},
		{"contracts_bank_asan", "contracts_bank.vela"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runBoth(t, tc.name, filepath.Join(root, tc.file), true)
		})
	}
	for _, tc := range phase2ACases() {
		t.Run(tc.name+"_asan", func(t *testing.T) {
			tmp := filepath.Join(t.TempDir(), tc.name+".vela")
			if err := os.WriteFile(tmp, []byte(tc.src), 0644); err != nil {
				t.Fatal(err)
			}
			runBoth(t, tc.name+"_asan", tmp, true)
		})
	}
}
