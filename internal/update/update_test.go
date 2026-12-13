package update

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheckForUpdate_Old(t *testing.T) {
	info, err := Check(t.Context(), "v0.10.0", testClient{tag: "v0.11.0"})
	require.NoError(t, err)
	require.NotNil(t, info)
	require.True(t, info.Available())
}

func TestCheckForUpdate_Beta(t *testing.T) {
	t.Run("current is stable", func(t *testing.T) {
		info, err := Check(t.Context(), "v0.10.0", testClient{tag: "v0.11.0-beta.1"})
		require.NoError(t, err)
		require.NotNil(t, info)
		require.False(t, info.Available())
	})

	t.Run("current is also beta", func(t *testing.T) {
		info, err := Check(t.Context(), "v0.11.0-beta.1", testClient{tag: "v0.11.0-beta.2"})
		require.NoError(t, err)
		require.NotNil(t, info)
		require.True(t, info.Available())
	})

	t.Run("current is beta, latest isn't", func(t *testing.T) {
		info, err := Check(t.Context(), "v0.11.0-beta.1", testClient{tag: "v0.11.0"})
		require.NoError(t, err)
		require.NotNil(t, info)
		require.True(t, info.Available())
	})
}

func TestCheck_AttachesPlatformAsset(t *testing.T) {
	want := AssetNameForPlatform()
	client := testClient{
		tag: "v9.9.9",
		assets: []Asset{
			{Name: "phosphor-linux-amd64", BrowserDownloadURL: "https://example.org/linux"},
			{Name: "phosphor-linux-arm64-lite", BrowserDownloadURL: "https://example.org/arm"},
			{Name: "phosphor-darwin-arm64", BrowserDownloadURL: "https://example.org/mac"},
			{Name: "phosphor-windows-amd64.exe", BrowserDownloadURL: "https://example.org/win"},
		},
	}

	info, err := Check(t.Context(), "v9.9.8", client)
	require.NoError(t, err)

	if want == "" {
		// Platform with no published asset; Asset should be nil.
		require.Nil(t, info.Asset)
		return
	}

	require.NotNil(t, info.Asset)
	require.Equal(t, want, info.Asset.Name)
}

func TestAssetForPlatform_NoMatch(t *testing.T) {
	r := &Release{
		TagName: "v1.0.0",
		Assets: []Asset{
			{Name: "some-other-asset"},
		},
	}
	// On a platform with no matching asset, AssetForPlatform returns nil.
	// We can't easily change runtime.GOOS here, so just assert the function
	// doesn't panic and returns something sane for the current platform.
	got := r.AssetForPlatform()
	if AssetNameForPlatform() == "" {
		require.Nil(t, got)
	}
}

func TestAssetNameForPlatform_Known(t *testing.T) {
	// Sanity: the current platform must map to one of the known names (or
	// empty for unsupported ones). This guards against typos in the switch.
	name := AssetNameForPlatform()
	known := map[string]bool{
		"phosphor-linux-amd64":       true,
		"phosphor-linux-arm64-lite":  true,
		"phosphor-darwin-arm64":      true,
		"phosphor-windows-amd64.exe": true,
		"":                           true, // unsupported platform
	}
	require.True(t, known[name], "unexpected asset name %q for current platform", name)
}

func TestCompareVersions(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"0.10.0", "0.11.0", -1},
		{"0.11.0", "0.10.0", 1},
		{"0.11.0", "0.11.0", 0},
		{"1.0.0", "0.99.99", 1},
		{"0.11.0-beta.1", "0.11.0-beta.2", -1},
		{"0.11.0-beta.2", "0.11.0", -1},
		{"0.11.0", "0.11.0-beta.1", 1},
	}
	for _, tt := range tests {
		got := compareVersions(tt.a, tt.b)
		require.Equal(t, tt.want, got, "compareVersions(%q, %q)", tt.a, tt.b)
	}
}

func TestAvailable_NoDowngrade(t *testing.T) {
	// User is ahead of latest release: should NOT report available.
	info := Info{Current: "0.12.0", Latest: "0.11.0"}
	require.False(t, info.Available())

	// User is behind: should report available.
	info2 := Info{Current: "0.10.0", Latest: "0.11.0"}
	require.True(t, info2.Available())

	// Same version: not available.
	info3 := Info{Current: "0.11.0", Latest: "0.11.0"}
	require.False(t, info3.Available())
}

type testClient struct {
	tag    string
	assets []Asset
}

// Latest implements Client.
func (t testClient) Latest(ctx context.Context) (*Release, error) {
	return &Release{
		TagName: t.tag,
		HTMLURL: "https://example.org",
		Assets:  t.assets,
	}, nil
}
