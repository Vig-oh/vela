//go:build velaasan

package differential

import (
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
		{"contracts_bank_asan", "contracts_bank.vela"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runBoth(t, tc.name, filepath.Join(root, tc.file), true)
		})
	}
}
