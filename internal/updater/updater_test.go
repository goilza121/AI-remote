package updater_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	"github.com/goilza121/AI-remote/internal/updater"
)

func TestUpdaterCheckDetectsNewCommitAndReleaseAsset(t *testing.T) {
	wantAsset := updater.ExpectedAssetName(runtime.GOOS, runtime.GOARCH)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/goilza121/AI-remote/commits/main":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sha": "9f8e7d6c5b4a3210",
				"commit": map[string]any{
					"message": "feat: add in-app GitHub auto-update button",
					"author":  map[string]any{"date": "2026-12-12T05:35:00Z"},
				},
			})
		case "/repos/goilza121/AI-remote/releases":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"tag_name":         "latest-build",
					"name":             "AI-Remote Latest Build (9f8e7d6)",
					"body":             "Automated build from commit: 9f8e7d6",
					"html_url":         "https://github.com/goilza121/AI-remote/releases/tag/latest-build",
					"published_at":     "2026-12-12T05:35:30Z",
					"target_commitish": "9f8e7d6",
					"assets": []map[string]any{
						{
							"name":                 wantAsset,
							"browser_download_url": srv.URL + "/download/" + wantAsset,
							"size":                 7500000,
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Running an older commit ("4d072b4") -> should report UpdateAvailable = true & CanSelfUpdate = true
	svcOld := updater.NewService(updater.BuildMeta{
		Version: "0.1.0",
		Commit:  "4d072b4",
		Repo:    "goilza121/AI-remote",
	})
	svcOld.SetAPIBaseURL(srv.URL)

	res, err := svcOld.Check()
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if !res.UpdateAvailable {
		t.Fatalf("expected UpdateAvailable=true when running older commit, got false")
	}
	if !res.CanSelfUpdate {
		t.Fatalf("expected CanSelfUpdate=true when matching platform asset exists")
	}
	if res.LatestCommit != "9f8e7d6" {
		t.Fatalf("expected LatestCommit=9f8e7d6, got %q", res.LatestCommit)
	}

	// 2. Running the exact latest commit ("9f8e7d6") -> should report UpdateAvailable = false
	svcLatest := updater.NewService(updater.BuildMeta{
		Version: "0.1.0",
		Commit:  "9f8e7d6",
		Repo:    "goilza121/AI-remote",
	})
	svcLatest.SetAPIBaseURL(srv.URL)

	res2, err := svcLatest.Check()
	if err != nil {
		t.Fatalf("Check latest failed: %v", err)
	}
	if res2.UpdateAvailable {
		t.Fatalf("expected UpdateAvailable=false when commit matches latest, got true")
	}

	// 3. Apply must fail-closed if SHA256SUMS.txt is missing (404) on the release server
	if _, err := svcOld.Apply(false); err == nil {
		t.Fatalf("expected Apply to fail-closed when SHA256SUMS.txt is missing, but it succeeded")
	}
}
