package files

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/goilza121/AI-remote/internal/protocol"
)

const maxTransferBytes = 32 * 1024 * 1024 // 32 MB per instant WebSocket file transfer

// DefaultRoot returns the user's home directory or working directory.
func DefaultRoot() string {
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return h
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}

// ListDir returns sorted entries (directories first) for a remote folder.
func ListDir(target string) protocol.FileListResponse {
	if target == "" {
		target = DefaultRoot()
	}
	absPath, err := filepath.Abs(target)
	if err != nil {
		return protocol.FileListResponse{Path: target, Error: err.Error()}
	}

	dirEntries, err := os.ReadDir(absPath)
	if err != nil {
		return protocol.FileListResponse{Path: absPath, Error: err.Error()}
	}

	entries := make([]protocol.FileEntry, 0, len(dirEntries))
	for _, de := range dirEntries {
		info, err := de.Info()
		if err != nil {
			continue
		}
		entries = append(entries, protocol.FileEntry{
			Name:    de.Name(),
			Path:    filepath.Join(absPath, de.Name()),
			Size:    info.Size(),
			IsDir:   de.IsDir(),
			ModTime: info.ModTime().UnixMilli(),
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return entries[i].Name < entries[j].Name
	})

	return protocol.FileListResponse{
		Path:    absPath,
		Entries: entries,
	}
}

// SaveUpload writes an uploaded file safely into targetDir and verifies its SHA-256 checksum if provided.
func SaveUpload(p protocol.FileTransferPayload) (string, error) {
	dir := p.TargetDir
	if dir == "" {
		dir = DefaultRoot()
	}
	safeName := filepath.Base(p.FileName)
	if safeName == "." || safeName == "/" || safeName == "" {
		return "", fmt.Errorf("invalid filename")
	}

	raw, err := base64.StdEncoding.DecodeString(p.DataBase64)
	if err != nil {
		return "", fmt.Errorf("decode base64: %w", err)
	}
	if len(raw) > maxTransferBytes {
		return "", fmt.Errorf("file exceeds 32MB transfer limit")
	}

	if p.SHA256 != "" {
		sum := sha256.Sum256(raw)
		if hex.EncodeToString(sum[:]) != p.SHA256 {
			return "", fmt.Errorf("SHA-256 checksum mismatch")
		}
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, safeName)
	if err := os.WriteFile(dest, raw, 0o644); err != nil {
		return "", err
	}
	return dest, nil
}

// ReadDownload reads a file from disk and encodes it with SHA-256 integrity metadata for download.
func ReadDownload(filePath string) protocol.FileTransferPayload {
	abs, err := filepath.Abs(filePath)
	if err != nil {
		return protocol.FileTransferPayload{FilePath: filePath, Error: err.Error()}
	}
	info, err := os.Stat(abs)
	if err != nil {
		return protocol.FileTransferPayload{FilePath: abs, Error: err.Error()}
	}
	if info.IsDir() {
		return protocol.FileTransferPayload{FilePath: abs, Error: "cannot download a directory directly"}
	}
	if info.Size() > maxTransferBytes {
		return protocol.FileTransferPayload{FilePath: abs, Error: "file larger than 32MB limit"}
	}

	raw, err := os.ReadFile(abs)
	if err != nil {
		return protocol.FileTransferPayload{FilePath: abs, Error: err.Error()}
	}
	sum := sha256.Sum256(raw)
	return protocol.FileTransferPayload{
		FilePath:   abs,
		FileName:   filepath.Base(abs),
		Size:       info.Size(),
		SHA256:     hex.EncodeToString(sum[:]),
		DataBase64: base64.StdEncoding.EncodeToString(raw),
	}
}
