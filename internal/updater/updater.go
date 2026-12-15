package updater

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const DefaultRepo = "goilza121/AI-remote"

// BuildMeta holds the running binary's version and commit SHA embedded at compile time.
type BuildMeta struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Repo    string `json:"repo"`
}

// CheckResult describes whether an update is available on GitHub (goilza121/AI-remote).
type CheckResult struct {
	CurrentVersion  string `json:"current_version"`
	CurrentCommit   string `json:"current_commit"`
	LatestVersion   string `json:"latest_version"`
	LatestCommit    string `json:"latest_commit"`
	CommitMessage   string `json:"commit_message,omitempty"`
	PublishedAt     string `json:"published_at,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	CanSelfUpdate   bool   `json:"can_self_update"`
	AssetName       string `json:"asset_name,omitempty"`
	DownloadURL     string `json:"download_url,omitempty"`
	ReleasePageURL  string `json:"release_page_url"`
	CheckedAt       int64  `json:"checked_at"`
	Message         string `json:"message"`
}

// ApplyResult describes the outcome of downloading and installing an update.
type ApplyResult struct {
	Success        bool   `json:"success"`
	NewVersion     string `json:"new_version"`
	NewCommit      string `json:"new_commit"`
	Restarting     bool   `json:"restarting"`
	ExecutablePath string `json:"executable_path,omitempty"`
	Message        string `json:"message"`
}

type githubRelease struct {
	TagName     string        `json:"tag_name"`
	Name        string        `json:"name"`
	Body        string        `json:"body"`
	HTMLURL     string        `json:"html_url"`
	PublishedAt string        `json:"published_at"`
	Target      string        `json:"target_commitish"`
	Assets      []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

type githubCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
		Author  struct {
			Date string `json:"date"`
		} `json:"author"`
	} `json:"commit"`
}

// Service manages checking GitHub for updates, verifying SHA-256 checksums, replacing the binary, and restarting.
type Service struct {
	mu         sync.Mutex
	meta       BuildMeta
	apiBaseURL string // defaults to https://api.github.com (overridable in unit tests)
	httpClient *http.Client
	lastCheck  *CheckResult
}

// NewService constructs an auto-updater bound to goilza121/AI-remote.
func NewService(meta BuildMeta) *Service {
	if meta.Repo == "" {
		meta.Repo = DefaultRepo
	}
	if meta.Version == "" {
		meta.Version = "0.1.0"
	}
	// Clean leftover .old backup from previous Windows self-update if present
	cleanOldExecutableBackup()

	return &Service{
		meta:       meta,
		apiBaseURL: "https://api.github.com",
		httpClient: &http.Client{Timeout: 20 * time.Second},
	}
}

// SetAPIBaseURL overrides the GitHub API endpoint (used for automated tests).
func (s *Service) SetAPIBaseURL(base string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.apiBaseURL = strings.TrimRight(base, "/")
}

// Meta returns the running binary's version and commit metadata.
func (s *Service) Meta() BuildMeta {
	return s.meta
}

// ExpectedAssetName returns the standalone binary asset filename for the current OS and CPU architecture.
func ExpectedAssetName(goos, goarch string) string {
	switch goos {
	case "windows":
		return fmt.Sprintf("ai-remote-windows-%s.exe", goarch)
	case "darwin":
		return fmt.Sprintf("ai-remote-macos-%s", goarch)
	default:
		return fmt.Sprintf("ai-remote-linux-%s", goarch)
	}
}

// Check queries GitHub Releases and the main branch commit of goilza121/AI-remote.
func (s *Service) Check() (CheckResult, error) {
	s.mu.Lock()
	apiBase := s.apiBaseURL
	meta := s.meta
	s.mu.Unlock()

	repoPage := "https://github.com/" + meta.Repo
	res := CheckResult{
		CurrentVersion: meta.Version,
		CurrentCommit:  shortSHA(meta.Commit),
		ReleasePageURL: repoPage + "/releases",
		CheckedAt:      time.Now().UnixMilli(),
	}

	// 1. Fetch latest commit on main branch so any code change pushed to GitHub is detected immediately
	var latestCommit githubCommit
	commitURL := fmt.Sprintf("%s/repos/%s/commits/main", apiBase, meta.Repo)
	hasCommit := s.fetchJSON(commitURL, &latestCommit) == nil && latestCommit.SHA != ""
	if hasCommit {
		res.LatestCommit = shortSHA(latestCommit.SHA)
		firstLine := strings.SplitN(strings.TrimSpace(latestCommit.Commit.Message), "\n", 2)[0]
		res.CommitMessage = firstLine
		res.PublishedAt = latestCommit.Commit.Author.Date
	}

	// 2. Fetch releases (latest semantic release or rolling 'latest-build' release built by GitHub Actions)
	var releases []githubRelease
	releasesURL := fmt.Sprintf("%s/repos/%s/releases?per_page=5", apiBase, meta.Repo)
	_ = s.fetchJSON(releasesURL, &releases)

	wantAsset := ExpectedAssetName(runtime.GOOS, runtime.GOARCH)
	var chosenRelease *githubRelease
	var chosenAsset *githubAsset

	for i := range releases {
		rel := &releases[i]
		for j := range rel.Assets {
			if rel.Assets[j].Name == wantAsset {
				chosenRelease = rel
				chosenAsset = &rel.Assets[j]
				break
			}
		}
		if chosenRelease != nil {
			break
		}
	}

	if chosenRelease != nil {
		res.LatestVersion = strings.TrimPrefix(chosenRelease.TagName, "v")
		if chosenRelease.HTMLURL != "" {
			res.ReleasePageURL = chosenRelease.HTMLURL
		}
		if chosenRelease.PublishedAt != "" {
			res.PublishedAt = chosenRelease.PublishedAt
		}
		// Extract commit SHA embedded in release body/name if present (e.g. "commit: 4d072b4")
		if relCommit := parseCommitFromRelease(*chosenRelease); relCommit != "" {
			res.LatestCommit = shortSHA(relCommit)
		}
	}

	if chosenAsset != nil {
		res.AssetName = chosenAsset.Name
		res.DownloadURL = chosenAsset.BrowserDownloadURL
		res.CanSelfUpdate = true
	}

	// Determine whether an update is available:
	// Case A: Both running binary and GitHub have commit SHAs, and they differ
	// Case B: Running binary has no embedded commit SHA ("dev"/"") or version string differs from release tag
	curCommit := shortSHA(meta.Commit)
	latCommit := shortSHA(res.LatestCommit)

	if curCommit != "" && curCommit != "dev" && latCommit != "" {
		if !strings.EqualFold(curCommit, latCommit) {
			res.UpdateAvailable = true
		}
	} else if chosenRelease != nil {
		normCur := strings.TrimPrefix(strings.TrimSpace(meta.Version), "v")
		normLat := strings.TrimPrefix(strings.TrimSpace(chosenRelease.TagName), "v")
		if normLat != "" && normLat != "latest-build" && normLat != normCur {
			res.UpdateAvailable = true
		} else if (curCommit == "" || curCommit == "dev") && chosenAsset != nil {
			// Local dev build without embedded commit SHA can update to latest GitHub release build
			res.UpdateAvailable = true
		}
	} else if hasCommit && (curCommit == "" || curCommit == "dev") {
		res.UpdateAvailable = true
	}

	if res.LatestVersion == "" {
		if res.LatestCommit != "" {
			res.LatestVersion = meta.Version + " (" + res.LatestCommit + ")"
		} else {
			res.LatestVersion = meta.Version
		}
	}

	if !hasCommit && chosenRelease == nil {
		return res, fmt.Errorf("ไม่สามารถติดต่อ GitHub (%s) เพื่อตรวจสอบอัปเดตได้ กรุณาเช็กอินเทอร์เน็ต", meta.Repo)
	}

	if res.UpdateAvailable {
		if res.CanSelfUpdate {
			res.Message = fmt.Sprintf("พบเวอร์ชันอัปเดตใหม่บน GitHub (%s) พร้อมดาวน์โหลดและติดตั้งอัตโนมัติ", res.LatestVersion)
		} else {
			res.Message = fmt.Sprintf("พบโค้ดอัปเดตใหม่บน GitHub (%s) — ระบบ GitHub Actions กำลังเตรียมไฟล์ติดตั้ง หรือเปิดหน้า GitHub เพื่อดูรายละเอียด", res.LatestCommit)
		}
	} else {
		res.Message = "โปรแกรมของคุณเป็นเวอร์ชันล่าสุดตรงกับโปรเจกต์บน GitHub แล้ว"
	}

	s.mu.Lock()
	s.lastCheck = &res
	s.mu.Unlock()

	return res, nil
}

// Apply downloads the matching platform binary from GitHub Release, verifies SHA256SUMS.txt if published,
// atomically swaps the current executable on Linux/Windows/macOS, and spawns a clean restart.
func (s *Service) Apply(autoRestart bool) (ApplyResult, error) {
	check, err := s.Check()
	if err != nil {
		return ApplyResult{}, err
	}
	if !check.CanSelfUpdate || check.DownloadURL == "" {
		return ApplyResult{
			Success: false,
			Message: "ยังไม่มีไฟล์ Binary สำเร็จรูปของเวอร์ชันล่าสุดใน GitHub Releases (รอ GitHub Actions Build สักครู่ หรือเปิดลิงก์ GitHub)",
		}, fmt.Errorf("no release binary asset found for %s/%s", runtime.GOOS, runtime.GOARCH)
	}

	exePath, err := os.Executable()
	if err != nil {
		return ApplyResult{}, fmt.Errorf("locate current executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}

	// Enforce HTTPS downloads in production (allow http://127.0.0.1 only for unit test mock servers)
	if !strings.HasPrefix(check.DownloadURL, "https://") && !strings.HasPrefix(s.apiBaseURL, "http://127.0.0.1") && !strings.HasPrefix(s.apiBaseURL, "http://localhost") {
		return ApplyResult{}, fmt.Errorf("ยกเลิกการอัปเดต: ลิงก์ดาวน์โหลดไม่ได้ใช้ HTTPS (%s)", check.DownloadURL)
	}

	// Mandatory (fail-closed) SHA-256 verification via SHA256SUMS.txt published in the same GitHub Release
	expectedHash := s.fetchExpectedSHA256(check.DownloadURL, check.AssetName)
	if expectedHash == "" {
		return ApplyResult{}, fmt.Errorf("ไม่พบไฟล์ตรวจสอบความปลอดภัย SHA256SUMS.txt ของ %s บน GitHub Release — ยกเลิกการอัปเดตเพื่อความปลอดภัย", check.AssetName)
	}

	tmpFile := exePath + ".update.tmp"
	_ = os.Remove(tmpFile)

	actualHash, err := s.downloadToFile(check.DownloadURL, tmpFile)
	if err != nil {
		_ = os.Remove(tmpFile)
		return ApplyResult{}, fmt.Errorf("ดาวน์โหลดไฟล์อัปเดตไม่สำเร็จ: %w", err)
	}

	if !strings.EqualFold(expectedHash, actualHash) {
		_ = os.Remove(tmpFile)
		return ApplyResult{}, fmt.Errorf("ตรวจสอบความปลอดภัย SHA-256 ไม่ตรงกัน (คาดหวัง %s แต่ได้ %s)", expectedHash, actualHash)
	}

	if err := os.Chmod(tmpFile, 0o755); err != nil && runtime.GOOS != "windows" {
		_ = os.Remove(tmpFile)
		return ApplyResult{}, fmt.Errorf("chmod new binary: %w", err)
	}

	// Atomic executable replacement (Windows locks running .exe against overwrite, but allows renaming running .exe!)
	backupPath := exePath + ".old"
	if err := os.Remove(backupPath); err != nil && os.IsExist(err) {
		backupPath = fmt.Sprintf("%s.%d.old", exePath, time.Now().Unix())
	} else if _, statErr := os.Stat(backupPath); statErr == nil {
		// Still present (e.g. locked by an old background instance on Windows) -> use unique backup name!
		backupPath = fmt.Sprintf("%s.%d.old", exePath, time.Now().Unix())
	}

	if err := os.Rename(exePath, backupPath); err != nil {
		_ = os.Remove(tmpFile)
		return ApplyResult{}, fmt.Errorf("ไม่มีสิทธิ์เขียนทับไฟล์โปรแกรม (%s) — กรุณาคลิกขวาเลือก Run as administrator: %w", exePath, err)
	}

	if err := os.Rename(tmpFile, exePath); err != nil {
		// Rollback if moving new file failed
		_ = os.Rename(backupPath, exePath)
		_ = os.Remove(tmpFile)
		return ApplyResult{}, fmt.Errorf("สลับไฟล์อัปเดตไม่สำเร็จ: %w", err)
	}

	if runtime.GOOS != "windows" {
		_ = os.Remove(backupPath)
	}

	result := ApplyResult{
		Success:        true,
		NewVersion:     check.LatestVersion,
		NewCommit:      check.LatestCommit,
		Restarting:     autoRestart,
		ExecutablePath: exePath,
		Message:        fmt.Sprintf("อัปเดตเป็นเวอร์ชัน %s สำเร็จ! ระบบกำลังรีสตาร์ทโปรแกรมใหม่...", check.LatestVersion),
	}

	if autoRestart {
		go func() {
			time.Sleep(900 * time.Millisecond)
			restartSelf(exePath)
		}()
	}

	return result, nil
}

func (s *Service) fetchJSON(url string, dest any) error {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "AI-Remote-Updater/1.0")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("github api HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(dest)
}

func (s *Service) fetchExpectedSHA256(assetDownloadURL string, assetName string) string {
	idx := strings.LastIndex(assetDownloadURL, "/")
	if idx <= 0 {
		return ""
	}
	sumsURL := assetDownloadURL[:idx+1] + "SHA256SUMS.txt"
	req, err := http.NewRequest(http.MethodGet, sumsURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "AI-Remote-Updater/1.0")
	resp, err := s.httpClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return ""
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(body), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 2 && strings.TrimPrefix(fields[1], "*") == assetName {
			return fields[0]
		}
	}
	return ""
}

func (s *Service) downloadToFile(downloadURL string, destPath string) (string, error) {
	client := &http.Client{Timeout: 3 * time.Minute}
	req, err := http.NewRequest(http.MethodGet, downloadURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "AI-Remote-Updater/1.0")

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("download HTTP %d", resp.StatusCode)
	}

	out, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return "", err
	}
	defer out.Close()

	hasher := sha256.New()
	writer := io.MultiWriter(out, hasher)
	n, err := io.Copy(writer, resp.Body)
	if err != nil {
		return "", err
	}
	if n < 1024 {
		return "", fmt.Errorf("downloaded file too small (%d bytes)", n)
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func parseCommitFromRelease(rel githubRelease) string {
	for _, text := range []string{rel.Body, rel.Name} {
		lower := strings.ToLower(text)
		if idx := strings.Index(lower, "commit:"); idx >= 0 {
			rest := strings.TrimSpace(text[idx+len("commit:"):])
			fields := strings.Fields(rest)
			if len(fields) > 0 && isHexHash(fields[0]) {
				return fields[0]
			}
		}
	}
	if isHexHash(rel.Target) {
		return rel.Target
	}
	return ""
}

func isHexHash(s string) bool {
	s = strings.Trim(s, "`()[]")
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func shortSHA(sha string) string {
	sha = strings.Trim(strings.TrimSpace(sha), "`")
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func cleanOldExecutableBackup() {
	if exe, err := os.Executable(); err == nil {
		_ = os.Remove(exe + ".old")
	}
}

func restartSelf(exePath string) {
	args := append([]string{}, os.Args[1:]...)
	hasWait := false
	for _, a := range args {
		if a == "--wait-restart" || a == "-wait-restart" {
			hasWait = true
			break
		}
	}
	if !hasWait {
		args = append(args, "--wait-restart")
	}
	cmd := exec.Command(exePath, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	_ = cmd.Start()
	os.Exit(0)
}
