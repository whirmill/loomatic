package memory

// The pinned Engram binary (the Python's engram_app/binary.py).

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// Version is the pinned Engram core.
const Version = "3.4.0"

type archive struct{ name, sha string }

// archives are the release archives of the pinned core, by GOOS/GOARCH.
var archives = map[string]archive{
	"darwin/arm64": {"darwin_arm64", "d0aa59c9a83d17ae3fc7f5dd31fdab6a26fd8c00fc5e692195753cd0719294f7"},
	"darwin/amd64": {"darwin_amd64", "3c5bdc73d226af5629cf4f4a781e223142e37c1ebb443c4b596f2e284352e381"},
	"linux/arm64":  {"linux_arm64", "3309e9c0bbb539d183fd5aa9f9a13cd7aa0e81ec2512b5bedefb8b2bdd35b3e5"},
	"linux/amd64":  {"linux_amd64", "715fda625556e46d65ddb4526bb7f88a3fee5339ca3c44ce44cc652f17fa57f1"},
}

// archiveSpec is this platform's archive name and SHA-256.
func (a *app) archiveSpec() (string, string, error) {
	if a.seams.archiveSpec != nil {
		name, sha := a.seams.archiveSpec()
		return name, sha, nil
	}
	spec, ok := archives[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		return "", "", valueError("Only macOS/Linux arm64/x64 are supported; no platform fallback")
	}
	return spec.name, spec.sha, nil
}

// runtimeDir is root/runtime/<version>/<platform>.
func (a *app) runtimeDir(root string) (string, error) {
	name, _, err := a.archiveSpec()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "runtime", Version, name), nil
}

// verifiedBinary is the installed core and its receipt, checked against the pin and the binary's own hash.
func (a *app) verifiedBinary(root string) (string, object, error) {
	directory, err := a.runtimeDir(root)
	if err != nil {
		return "", nil, err
	}
	binary, receipt := filepath.Join(directory, "engram"), filepath.Join(directory, "receipt.json")
	if err := plain(binary); err != nil {
		return "", nil, err
	}
	if !isFile(binary) || !isFile(receipt) {
		return "", nil, valueError("Engram core not installed; run install explicitly")
	}
	data, err := readJSON(receipt)
	if err != nil {
		return "", nil, err
	}
	name, sha, err := a.archiveSpec()
	if err != nil {
		return "", nil, err
	}
	info, ok := data.(object)
	mismatch := !ok || !isStr(get(info, "version"), Version) || !isStr(get(info, "platform"), name) ||
		!isStr(get(info, "archive_sha256"), sha)
	if !mismatch {
		content, err := os.ReadFile(binary)
		if err != nil {
			return "", nil, err
		}
		mismatch = !isStr(get(info, "binary_sha256"), digest(content))
	}
	if mismatch {
		return "", nil, valueError("Binary/receipt mismatch; refusing execution or automatic replacement")
	}
	return binary, info, nil
}

// download is the release archive over HTTPS (60 s), at most limit bytes read.
func download(url string, limit int64) ([]byte, error) {
	client := &http.Client{Timeout: 60 * time.Second}
	response, err := client.Get(url)
	if err != nil {
		return nil, pyError("URLError", err)
	}
	defer response.Body.Close()
	if response.StatusCode >= 400 {
		return nil, pyErrorf("HTTPError", "HTTP Error %d", response.StatusCode)
	}
	return io.ReadAll(io.LimitReader(response.Body, limit))
}

const (
	archiveLimit    = 100_000_000
	executableLimit = 150_000_000
)

// install downloads, checks and installs the pinned core once; an installed one is only verified.
func (a *app) install(root string) (object, error) {
	target, err := a.runtimeDir(root)
	if err != nil {
		return nil, err
	}
	if err := plain(target); err != nil {
		return nil, err
	}
	if exists(target) {
		_, info, err := a.verifiedBinary(root)
		return info, err
	}
	name, sha, err := a.archiveSpec()
	if err != nil {
		return nil, err
	}
	url := fmt.Sprintf("https://github.com/Gentleman-Programming/engram/releases/download/v%s/engram_%s_%s.tar.gz",
		Version, Version, name)
	data, err := a.download(url, archiveLimit+1)
	if err != nil {
		return nil, err
	}
	if len(data) > archiveLimit || digest(data) != sha {
		return nil, valueError("Release archive size/hash mismatch")
	}
	executable, err := extractEngram(data)
	if err != nil {
		return nil, err
	}
	if err := mkdirParents(filepath.Dir(target), 0o700); err != nil {
		return nil, err
	}
	staging, err := os.MkdirTemp(filepath.Dir(target), ".install-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(staging)
	if err := os.WriteFile(filepath.Join(staging, "engram"), executable, 0o600); err != nil {
		return nil, err
	}
	if err := os.Chmod(filepath.Join(staging, "engram"), 0o700); err != nil {
		return nil, err
	}
	receipt := newObject("version", Version, "platform", name, "archive_sha256", sha, "binary_sha256",
		digest(executable), "url", url)
	if err := atomicJSON(filepath.Join(staging, "receipt.json"), receipt); err != nil {
		return nil, err
	}
	if err := os.Rename(staging, target); err != nil {
		return nil, err
	}
	_, info, err := a.verifiedBinary(root)
	return info, err
}

// extractEngram is the one regular member named "engram" of a .tar.gz, read selectively (no other member is
// written anywhere).
func extractEngram(data []byte) ([]byte, error) {
	stream, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, pyError("ReadError", err)
	}
	defer stream.Close()
	reader := tar.NewReader(stream)
	var matches []*tar.Header
	var body []byte
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, pyError("ReadError", err)
		}
		if header.Name != "engram" {
			continue
		}
		matches = append(matches, header)
		if len(matches) == 1 && regular(header) && header.Size <= executableLimit {
			if body, err = io.ReadAll(reader); err != nil {
				return nil, pyError("ReadError", err)
			}
		}
	}
	if len(matches) != 1 || !regular(matches[0]) || matches[0].Size > executableLimit {
		return nil, valueError("Archive must contain one regular engram executable")
	}
	return body, nil
}

// regular is tarfile's isfile(): a regular file member.
func regular(header *tar.Header) bool {
	return header.Typeflag == tar.TypeReg || header.Typeflag == tar.TypeRegA || header.Typeflag == tar.TypeCont
}

// Pin is the pinned core's version and this platform's archive name and SHA-256 (what a receipt records).
func Pin() (version, platform, sha string, err error) {
	platform, sha, err = newApp(Deps{Environ: []string{}}).archiveSpec()
	return Version, platform, sha, err
}
