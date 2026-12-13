package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// InstallOptions configures an install operation.
type InstallOptions struct {
	// ExecPath is the absolute path to the currently running executable.
	// When empty, os.Executable() is used.
	ExecPath string
	// HTTPClient overrides the HTTP client used for downloads. When nil a
	// default client with a generous timeout is used.
	HTTPClient *http.Client
	// Logf is an optional progress logger. When nil, nothing is logged.
	Logf func(format string, args ...any)
	// SkipSmokeTest disables the post-download smoke test. Useful in tests
	// where the downloaded artifact is not a runnable binary.
	SkipSmokeTest bool
}

// InstallResult describes the outcome of a successful install.
type InstallResult struct {
	// InstalledPath is the path the new binary was written to.
	InstalledPath string
	// BackupPath is the path the previous binary was moved to (empty if no
	// previous binary existed).
	BackupPath string
	// Version is the version tag that was installed.
	Version string
}

// Install downloads the release asset for the current platform, verifies its
// checksum, smoke-tests it, and atomically swaps it in place of the current
// executable.
//
// The swap is done by renaming: the running binary is renamed to a .old
// backup, then the downloaded file is renamed into place. This works on
// Windows too (a running executable can be renamed, just not overwritten),
// and avoids the "text file busy" error you get when trying to write over a
// running binary on Linux.
func Install(ctx context.Context, info Info, opts InstallOptions) (*InstallResult, error) {
	if info.Asset == nil {
		return nil, fmt.Errorf("no release asset matches %s/%s", runtime.GOOS, runtime.GOARCH)
	}

	target := opts.ExecPath
	if target == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("failed to resolve executable path: %w", err)
		}
		target = exe
	}
	target = filepath.Clean(target)

	dir := filepath.Dir(target)
	if err := checkWritable(dir); err != nil {
		return nil, fmt.Errorf("install directory %s is not writable: %w", dir, err)
	}

	log := opts.Logf
	if log == nil {
		log = func(string, ...any) {}
	}

	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Minute}
	}

	// Download to a temporary file in the same directory so the final rename
	// stays within one filesystem (required for atomic rename).
	tmpPath := filepath.Join(dir, fmt.Sprintf(".%s.download-%d", filepath.Base(target), time.Now().UnixNano()))
	log("Downloading %s ...", info.Asset.Name)
	if err := downloadFile(ctx, client, info.Asset.BrowserDownloadURL, tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("download failed: %w", err)
	}
	defer os.Remove(tmpPath) // no-op once renamed away below

	// Verify checksum.
	log("Verifying checksum ...")
	if err := verifyChecksum(tmpPath, info.Asset.Digest); err != nil {
		return nil, fmt.Errorf("checksum verification failed: %w", err)
	}

	// Make executable on unix-like systems.
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmpPath, 0o755); err != nil {
			return nil, fmt.Errorf("failed to set executable bit: %w", err)
		}
	}

	// Smoke-test the candidate before swapping.
	if !opts.SkipSmokeTest {
		log("Smoke-testing candidate ...")
		if err := smokeTest(ctx, tmpPath); err != nil {
			return nil, fmt.Errorf("candidate failed smoke test: %w", err)
		}
	}

	// Swap: back up the current binary, then move the candidate into place.
	backupPath, err := swapIntoPlace(target, tmpPath, log)
	if err != nil {
		return nil, err
	}

	result := &InstallResult{
		InstalledPath: target,
		BackupPath:    backupPath,
		Version:       info.Latest,
	}
	return result, nil
}

// swapIntoPlace atomically replaces the binary at targetPath with the file at
// newPath. The current binary (if any) is first renamed to <target>.old as a
// backup; if the final rename fails, the backup is restored. Returns the
// backup path (empty if there was no previous binary).
func swapIntoPlace(targetPath, newPath string, log func(string, ...any)) (string, error) {
	backupPath := targetPath + ".old"
	_ = os.Remove(backupPath) // best-effort clean of any stale backup

	if _, err := os.Stat(targetPath); err == nil {
		log("Backing up current binary ...")
		if err := os.Rename(targetPath, backupPath); err != nil {
			return "", fmt.Errorf("failed to back up current binary: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("failed to stat current binary: %w", err)
	}

	log("Installing new binary ...")
	if err := os.Rename(newPath, targetPath); err != nil {
		// Roll back: restore the backup.
		if rbErr := os.Rename(backupPath, targetPath); rbErr != nil {
			return "", fmt.Errorf("failed to install new binary (%v) and rollback also failed (%v)", err, rbErr)
		}
		return "", fmt.Errorf("failed to install new binary: %w", err)
	}

	if _, err := os.Stat(backupPath); err != nil {
		return "", nil
	}
	return backupPath, nil
}

// checkWritable returns nil if dir exists and a test file can be created in
// it.
func checkWritable(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	probe := filepath.Join(dir, fmt.Sprintf(".writable-probe-%d", time.Now().UnixNano()))
	if err := os.WriteFile(probe, []byte{}, 0o644); err != nil {
		return err
	}
	return os.Remove(probe)
}

// downloadFile downloads url to dest, streaming to disk and reporting progress
// through the returned error only (progress UI is the caller's job).
func downloadFile(ctx context.Context, client *http.Client, url, dest string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("server returned status %d", resp.StatusCode)
	}

	tmp := dest + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}

	if _, err := io.Copy(f, resp.Body); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// verifyChecksum computes the sha256 of path and compares it against the
// digest string, which must be in "sha256:<hex>" form.
func verifyChecksum(path, digest string) error {
	algo, want, ok := strings.Cut(digest, ":")
	if !ok {
		return fmt.Errorf("malformed digest %q (expected sha256:<hex>)", digest)
	}
	if !strings.EqualFold(algo, "sha256") {
		return fmt.Errorf("unsupported digest algorithm %q (only sha256 supported)", algo)
	}

	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, want) {
		return fmt.Errorf("checksum mismatch: got %s, want %s", got, want)
	}
	return nil
}

// smokeTest runs the candidate binary with --version and verifies it exits 0.
// This catches corrupted or incompatible downloads before they replace the
// working binary.
func smokeTest(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, path, "--version")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w (output: %s)", err, strings.TrimSpace(string(out)))
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return fmt.Errorf("candidate produced no output for --version")
	}
	return nil
}
