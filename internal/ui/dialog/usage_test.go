package dialog

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExtractPrograms(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		command string
		want    []string
	}{
		{"simple", "go build ./...", []string{"go"}},
		{"compound", "cd src && npm test | tee log", []string{"npm", "tee"}},
		{"paths", "/usr/bin/go vet; ./scripts/x.sh", []string{"go", "x.sh"}},
		{"skips builtins", "cd src; export FOO=1; go test", []string{"go"}},
		{"wrapper passthrough", "sudo go test", []string{"go"}},
		{"wrapper with options", "sudo -n time -p go build", []string{"go"}},
		{"empty", "", nil},
		{"only wrappers", "cd foo", nil},
		{"wrapper alone", "sudo", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, extractPrograms(tt.command))
		})
	}
}
