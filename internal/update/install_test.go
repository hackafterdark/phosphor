package update

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestVerifyChecksum(t *testing.T) {
	t.Run("matching digest", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "file")
		content := []byte("hello world")
		require.NoError(t, os.WriteFile(path, content, 0o644))

		sum := sha256.Sum256(content)
		digest := "sha256:" + hex.EncodeToString(sum[:])

		require.NoError(t, verifyChecksum(path, digest))
	})

	t.Run("mismatched digest", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "file")
		require.NoError(t, os.WriteFile(path, []byte("hello world"), 0o644))

		err := verifyChecksum(path, "sha256:deadbeef")
		require.Error(t, err)
		require.Contains(t, err.Error(), "checksum mismatch")
	})

	t.Run("malformed digest", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "file")
		require.NoError(t, os.WriteFile(path, []byte("x"), 0o644))

		err := verifyChecksum(path, "notadigest")
		require.Error(t, err)
		require.Contains(t, err.Error(), "malformed digest")
	})

	t.Run("unsupported algorithm", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "file")
		require.NoError(t, os.WriteFile(path, []byte("x"), 0o644))

		err := verifyChecksum(path, "sha512:abc")
		require.Error(t, err)
		require.Contains(t, err.Error(), "unsupported digest algorithm")
	})
}

func TestInstall_HappyPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("rename-over-running-exe semantics differ on Windows")
	}

	// Serve a fake "binary" whose content we know, plus its correct digest.
	payload := []byte("#!/bin/sh\nexit 0\n") // not really run; smoke test skipped
	sum := sha256.Sum256(payload)
	digest := "sha256:" + hex.EncodeToString(sum[:])

	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/download/phosphor-test", func(w http.ResponseWriter, r *http.Request) {
		w.Write(payload)
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	// Create a fake "current executable" in a temp dir.
	dir := t.TempDir()
	target := filepath.Join(dir, "phosphor-test")
	require.NoError(t, os.WriteFile(target, []byte("old binary"), 0o755))

	info := Info{
		Current: "v0.1.0",
		Latest:  "v0.2.0",
		Asset: &Asset{
			Name:               "phosphor-test",
			BrowserDownloadURL: srv.URL + "/download/phosphor-test",
			Digest:             digest,
		},
	}

	opts := InstallOptions{
		ExecPath:      target,
		SkipSmokeTest: true, // payload is not a runnable binary
	}

	result, err := Install(t.Context(), info, opts)
	require.NoError(t, err)
	require.NotNil(t, result)

	// The new binary should be in place.
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, payload, got)

	// The backup should exist with the old content.
	backup, err := os.ReadFile(result.BackupPath)
	require.NoError(t, err)
	require.Equal(t, []byte("old binary"), backup)

	require.Equal(t, "v0.2.0", result.Version)
}

func TestInstall_NoAsset(t *testing.T) {
	info := Info{Current: "v0.1.0", Latest: "v0.2.0", Asset: nil}
	_, err := Install(t.Context(), info, InstallOptions{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "no release asset")
}

func TestInstall_BadChecksum(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("rename-over-running-exe semantics differ on Windows")
	}

	payload := []byte("some content")
	// Wrong digest.
	digest := "sha256:0000000000000000000000000000000000000000000000000000000000000000"

	mux := http.NewServeMux()
	mux.HandleFunc("/download/bin", func(w http.ResponseWriter, r *http.Request) {
		w.Write(payload)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	dir := t.TempDir()
	target := filepath.Join(dir, "bin")
	require.NoError(t, os.WriteFile(target, []byte("old"), 0o755))

	info := Info{
		Latest: "v0.2.0",
		Asset: &Asset{
			Name:               "bin",
			BrowserDownloadURL: srv.URL + "/download/bin",
			Digest:             digest,
		},
	}

	_, err := Install(t.Context(), info, InstallOptions{
		ExecPath:      target,
		SkipSmokeTest: true,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "checksum verification failed")

	// Target should be untouched (still the old binary).
	got, rerr := os.ReadFile(target)
	require.NoError(t, rerr)
	require.Equal(t, []byte("old"), got)
}

func TestCheckWritable(t *testing.T) {
	t.Run("writable dir", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, checkWritable(dir))
	})

	t.Run("nonexistent dir", func(t *testing.T) {
		err := checkWritable(filepath.Join(t.TempDir(), "nope"))
		require.Error(t, err)
	})
}
