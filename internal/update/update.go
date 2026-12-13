package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	// githubApiUrl is the GitHub API endpoint for the latest release of the
	// official phosphor repository. This is the single source of truth for
	// both the "is there a newer version" check and the install flow.
	githubApiUrl = "https://api.github.com/repos/hackafterdark/phosphor/releases/latest"
	userAgent    = "phosphor-updater/1.0"
)

// Default is the default [Client].
var Default Client = &github{}

// Info contains information about an available update.
type Info struct {
	Current string
	Latest  string
	URL     string
	// Asset is the release asset matching the current platform. It is nil
	// when the check only fetched release metadata (e.g. an older client or
	// a platform with no published asset).
	Asset *Asset
}

// Matches a version string like:
// v0.0.0-0.20251231235959-06c807842604
var goInstallRegexp = regexp.MustCompile(`^v?\d+\.\d+\.\d+-\d+\.\d{14}-[0-9a-f]{12}$`)

func (i Info) IsDevelopment() bool {
	return i.Current == "devel" || i.Current == "unknown" || strings.Contains(i.Current, "dirty") || goInstallRegexp.MatchString(i.Current)
}

// Available returns true if there's an update available.
//
// If both current and latest are stable versions, returns true only when
// latest is strictly newer than current (semantic ordering).
// If current is a pre-release and latest isn't, returns true.
// If latest is a pre-release and current isn't, returns false.
func (i Info) Available() bool {
	cpr := strings.Contains(i.Current, "-")
	lpr := strings.Contains(i.Latest, "-")
	// current is pre release && latest isn't a prerelease
	if cpr && !lpr {
		return true
	}
	// latest is pre release && current isn't a prerelease
	if lpr && !cpr {
		return false
	}
	// Both same type: only 'available' if latest is strictly newer.
	return compareVersions(i.Current, i.Latest) < 0
}

// compareVersions compares two version strings (e.g. "0.11.0",
// "1.2.3-beta.1"). Core parts are compared numerically; when cores are
// equal, pre-release suffixes are compared lexicographically (no suffix
// means release, which is newer than any pre-release).
// Returns -1 if a < b, 0 if equal, 1 if a > b.
func compareVersions(a, b string) int {
	aCore, aPre := splitVersion(a)
	bCore, bPre := splitVersion(b)
	aParts := strings.Split(aCore, ".")
	bParts := strings.Split(bCore, ".")
	n := max(len(aParts), len(bParts))
	for i := range n {
		var ai, bi int
		if i < len(aParts) {
			ai, _ = strconv.Atoi(aParts[i])
		}
		if i < len(bParts) {
			bi, _ = strconv.Atoi(bParts[i])
		}
		if ai < bi {
			return -1
		}
		if ai > bi {
			return 1
		}
	}
	// Cores equal: compare pre-release suffixes.
	if aPre == "" && bPre == "" {
		return 0
	}
	if aPre == "" {
		return 1
	}
	if bPre == "" {
		return -1
	}
	return strings.Compare(aPre, bPre)
}

// splitVersion splits a version string into its core and pre-release parts.
func splitVersion(v string) (core, pre string) {
	parts := strings.SplitN(v, "-", 2)
	if len(parts) == 2 {
		return parts[0], parts[1]
	}
	return parts[0], ""
}

// Check checks if a new version is available.
func Check(ctx context.Context, current string, client Client) (Info, error) {
	info := Info{
		Current: current,
		Latest:  current,
	}

	release, err := client.Latest(ctx)
	if err != nil {
		return info, fmt.Errorf("failed to fetch latest release: %w", err)
	}

	info.Latest = strings.TrimPrefix(release.TagName, "v")
	info.Current = strings.TrimPrefix(info.Current, "v")
	info.URL = release.HTMLURL
	info.Asset = release.AssetForPlatform()
	return info, nil
}

// Release represents a GitHub release.
type Release struct {
	TagName string  `json:"tag_name"`
	HTMLURL string  `json:"html_url"`
	Assets  []Asset `json:"assets"`
}

// Asset represents a single release asset (a downloadable file).
type Asset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	// Digest is the checksum GitHub computed for the asset, in the form
	// "sha256:<hex>". It lets us verify integrity without downloading the
	// separate .sha256 file.
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

// AssetForPlatform returns the release asset that matches the current
// GOOS/GOARCH, or nil when no asset matches. The naming scheme is defined by
// .github/workflows/release.yml:
//
//	phosphor-<goos>-<goarch>[-lite][.exe]
//
// The only "-lite" variant today is linux/arm64 (pure Go, no tree-sitter).
func (r *Release) AssetForPlatform() *Asset {
	want := AssetNameForPlatform()
	if want == "" {
		return nil
	}
	for i := range r.Assets {
		if r.Assets[i].Name == want {
			a := r.Assets[i]
			return &a
		}
	}
	return nil
}

// AssetNameForPlatform returns the expected release asset name for the current
// GOOS/GOARCH. Returns an empty string when the platform has no published
// asset.
func AssetNameForPlatform() string {
	goos := runtime.GOOS
	goarch := runtime.GOARCH

	switch {
	case goos == "linux" && goarch == "amd64":
		return "phosphor-linux-amd64"
	case goos == "linux" && goarch == "arm64":
		// linux/arm64 ships without cgo (tree-sitter), suffixed "-lite".
		return "phosphor-linux-arm64-lite"
	case goos == "darwin" && goarch == "arm64":
		return "phosphor-darwin-arm64"
	case goos == "windows" && goarch == "amd64":
		return "phosphor-windows-amd64.exe"
	default:
		return ""
	}
}

// Client is a client that can get the latest release.
type Client interface {
	Latest(ctx context.Context) (*Release, error)
}

type github struct{}

// Latest implements [Client].
func (c *github) Latest(ctx context.Context) (*Release, error) {
	client := &http.Client{
		Timeout: 30 * time.Second,
	}

	req, err := http.NewRequestWithContext(ctx, "GET", githubApiUrl, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/vnd.github.v3+json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("GitHub API returned status %d: %s", resp.StatusCode, string(body))
	}

	var release Release
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return nil, err
	}

	return &release, nil
}
