package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func publishFixture(vi visaInfo) map[string]map[string]visaInfo {
	return map[string]map[string]visaInfo{
		"GB": {"CN": vi, "TH": {"visa free", 30}},
		"CN": {"GB": {"visa required", 0}, "TH": {"visa free", 30}},
		"TH": {"GB": {"eta", 90}, "CN": {"visa free", 30}},
	}
}

var publishedNames = [...]string{
	"passport-index.json",
	"passport-index-matrix.csv",
	"passport-index-matrix-iso2.csv",
	"passport-index-matrix-iso3.csv",
	"passport-index-tidy.csv",
	"passport-index-tidy-iso2.csv",
	"passport-index-tidy-iso3.csv",
}

func readOutputs(t *testing.T, dir string) []string {
	t.Helper()
	contents := make([]string, len(publishedNames))
	for i, name := range publishedNames {
		contents[i] = readFile(t, filepath.Join(dir, name))
	}
	return contents
}

func assertOutputs(t *testing.T, dir string, want []string) {
	t.Helper()
	for i, name := range publishedNames {
		path := filepath.Join(dir, name)
		if readFile(t, path) != want[i] {
			t.Errorf("unexpected contents of %s", path)
		}
	}
}

func TestPublishPreservesBothSameDayArchives(t *testing.T) {
	scrapeDir(t)
	synctest.Test(t, func(t *testing.T) {
		base := filepath.Join("history", time.Now().Format("2006-01-02"))
		if err := writeOutputs(publishFixture(visaInfo{"visa required", 0})); err != nil {
			t.Fatal(err)
		}
		first := readOutputs(t, ".")
		if err := writeOutputs(publishFixture(visaInfo{"visa free", 30})); err != nil {
			t.Fatal(err)
		}
		second := readOutputs(t, ".")
		if err := writeOutputs(publishFixture(visaInfo{"eta", 90})); err != nil {
			t.Fatal(err)
		}
		assertOutputs(t, base, first)
		assertOutputs(t, base+"-02", second)
		if !strings.Contains(readFile(t, "passport-index-tidy-iso2.csv"), "GB,CN,eta\n") {
			t.Fatal("root does not contain the latest snapshot")
		}
	})
}

func TestPublishRollsBackOnInstallFailure(t *testing.T) {
	scrapeDir(t)
	if err := writeOutputs(publishFixture(visaInfo{"visa required", 0})); err != nil {
		t.Fatal(err)
	}
	first := readOutputs(t, ".")
	const missing = "passport-index.json"
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	if err := stageOutputs(publishFixture(visaInfo{"visa free", 30})); err != nil {
		t.Fatal(err)
	}
	const last = "passport-index-tidy-iso3.csv"
	if err := os.Remove(filepath.Join(newDir, last)); err != nil {
		t.Fatal(err)
	}
	if err := publishOutputs(); err == nil || !strings.Contains(err.Error(), "installing "+last) {
		t.Fatalf("expected late installation failure, got %v", err)
	}
	for i, name := range publishedNames {
		if name == missing {
			if _, err := os.Stat(missing); !os.IsNotExist(err) {
				t.Fatalf("file absent before publish was not rolled back: %v", err)
			}
		} else if readFile(t, name) != first[i] {
			t.Errorf("failed publish changed %s", name)
		}
	}
	if archives, err := os.ReadDir("history"); err != nil || len(archives) != 0 {
		t.Fatalf("failed publish archived a dataset: %v (%v)", archives, err)
	}
}

func TestPublishRecoversInterruptedInstallBeforeReadingCheckpoint(t *testing.T) {
	scrapeDir(t)
	if err := writeOutputs(publishFixture(visaInfo{"visa required", 0})); err != nil {
		t.Fatal(err)
	}
	first := readOutputs(t, ".")
	if err := stageOutputs(publishFixture(visaInfo{"visa free", 30})); err != nil {
		t.Fatal(err)
	}
	for _, name := range publishedNames[:2] {
		if err := os.Rename(filepath.Join(newDir, name), name); err != nil {
			t.Fatal(err)
		}
	}
	// The process may also have been interrupted while rolling back.
	if err := os.Link(filepath.Join(backupDir, "passport-index.json"), filepath.Join(stageDir, "restore")); err != nil {
		t.Fatal(err)
	}
	stale := journalFixture(time.Now().Add(-25*time.Hour), "")
	if err := os.WriteFile(progressPath, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	source := testSource(func(req *http.Request) (*http.Response, error) {
		t.Fatalf("requested %s with an expired checkpoint", req.URL)
		return nil, nil
	})
	if err := scrape(t.Context(), source, quietLog, nil); err == nil || !strings.Contains(err.Error(), "24h0m0s old") {
		t.Fatalf("expected expiry after recovering the previous dataset, got %v", err)
	}
	assertOutputs(t, ".", first)
	if _, err := os.Stat(stageDir); !os.IsNotExist(err) {
		t.Fatalf("interrupted publication was not closed: %v", err)
	}
}
