package tools

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRedundantSearchRedirect(t *testing.T) {
	t.Parallel()

	redirected := []string{
		"grep -r foo .",
		"/usr/bin/grep foo file",
		"rg pattern",
		"find . -name '*.go'",
		"egrep -i foo f",
	}
	for _, cmd := range redirected {
		msg, ok := redundantSearchRedirect(cmd)
		require.True(t, ok, cmd)
		require.NotEmpty(t, msg)
	}

	passthrough := []string{
		"cat file | grep foo",
		"ps aux | grep nginx",
		"sed -n '1,10p' file",
		"go build ./...",
		"",
		"echo grep",
	}
	for _, cmd := range passthrough {
		_, ok := redundantSearchRedirect(cmd)
		require.False(t, ok, cmd)
	}
}
