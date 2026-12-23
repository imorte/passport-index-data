package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const testCatalog = `<select id="qvc-pass"><option value="gb" data-slug="united-kingdom">United Kingdom</option>
<option value="cn" data-slug="china">China</option><option value="th" data-slug="thailand">Thailand</option></select>`

func scrapeDir(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	original := countryCodes
	countryCodes = []string{"gb", "cn", "th"}
	t.Cleanup(func() { countryCodes = original })
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestScrapeResumeAfterInterruption(t *testing.T) {
	scrapeDir(t)
	if err := os.Mkdir("history", 0o755); err != nil {
		t.Fatal(err)
	}
	const previous = `{"GB":{"CN":{"status":"visa required"}}}`
	if err := os.WriteFile("passport-index.json", []byte(previous), 0o644); err != nil {
		t.Fatal(err)
	}
	checks := []freshnessCheck{{"GB", "CN", visaInfo{"visa free", 30}}, {"GB", "TH", visaInfo{"visa free", 30}}}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		calls := map[string]int{}
		lookup := transportFunc(func(req *http.Request) (*http.Response, error) {
			calls[req.URL.Path]++
			switch req.URL.Path {
			case catalogPath:
				return reply(http.StatusOK, testCatalog), nil
			case "/passport/united-kingdom/":
				return reply(http.StatusOK, fixturePage("united-kingdom", fixtureRule("cn", "visa-free", "30")+fixtureRule("th", "Arrival Card", "30"))), nil
			case "/passport/china/":
				return reply(http.StatusOK, fixturePage("china", fixtureRule("gb", "visa required", "")+fixtureRule("th", "Arrival Card", "30"))), nil
			case "/passport/thailand/":
				if calls[req.URL.Path] == 1 {
					cancel()
					return nil, ctx.Err()
				}
				return reply(http.StatusOK, fixturePage("thailand", fixtureRule("gb", "eta", "90")+fixtureRule("cn", "visa-free", "30"))), nil
			default:
				return nil, fmt.Errorf("unexpected path %s", req.URL)
			}
		})
		if err := scrape(ctx, testSource(lookup), quietLog, checks); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
		if got := readFile(t, "passport-index.json"); got != previous {
			t.Fatalf("interrupted run changed the dataset: %s", got)
		}
		// Simulate a process dying midway through the next record.
		f, err := os.OpenFile(progressPath, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteString(`{"from":"TH","requirements":`)
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("writing incomplete record: %v, %v", err, closeErr)
		}
		if err := scrape(t.Context(), testSource(lookup), quietLog, checks); err != nil {
			t.Fatal(err)
		}
		if calls["/passport/united-kingdom/"] != 2 || calls["/passport/china/"] != 1 || calls["/passport/thailand/"] != 2 {
			t.Fatalf("expected only the reference and unfinished pages to be fetched again: %v", calls)
		}
	})
	var data map[string]map[string]visaInfo
	if err := json.Unmarshal([]byte(readFile(t, "passport-index.json")), &data); err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]visaInfo{
		"GB": {"CN": {"visa free", 30}, "TH": {"visa free", 30}},
		"CN": {"GB": {"visa required", 0}, "TH": {"visa free", 30}},
		"TH": {"GB": {"eta", 90}, "CN": {"visa free", 30}},
	}
	if !reflect.DeepEqual(data, want) {
		t.Fatalf("export = %+v, want %+v", data, want)
	}
	csvRows, err := csv.NewReader(strings.NewReader(readFile(t, "passport-index-tidy-iso2.csv"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range csvRows[1:] {
		from, to, got := row[0], row[1], row[2]
		wantVal := "-1"
		if from != to {
			vi := want[from][to]
			wantVal = vi.Status
			if vi.Status == "visa free" {
				wantVal = fmt.Sprint(vi.Days)
			}
		}
		if got != wantVal {
			t.Errorf("CSV %s → %s: got %q; want %q", from, to, got, wantVal)
		}
	}
	archives, err := filepath.Glob("history/*/passport-index.json")
	if err != nil || len(archives) != 1 || readFile(t, archives[0]) != previous {
		t.Fatalf("previous file not archived: %v (%v)", archives, err)
	}
	if _, err := os.Stat(progressPath); !os.IsNotExist(err) {
		t.Fatal("successful export left a checkpoint")
	}
}

func journalFixture(start time.Time, rows string) string {
	return fmt.Sprintf("{\"version\":%d,\"started_at\":%q}\n%s", progressVersion, start.UTC().Format(time.RFC3339Nano), rows)
}

func TestRejectsCorruptPassportProgress(t *testing.T) {
	const line = `{"from":"GB","requirements":{"FR":{"status":"visa free","days":90}}}` + "\n"
	for _, bad := range []string{
		line,
		`{"from":"ZZ","requirements":{"GB":{"status":"visa free"}}}` + "\n",
		`{"from":"FR","requirements":{"FR":{"status":"visa required"}}}` + "\n",
		`{"from":"FR","requirements":{}}` + "\n",
		`{"from":"FR","to":"GB","status":"visa required"}` + "\n",
		"{\n",
	} {
		path := filepath.Join(t.TempDir(), "checkpoint")
		if err := os.WriteFile(path, []byte(journalFixture(time.Now(), line+bad)), 0o644); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(path, os.O_RDWR, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		data := make(map[string]map[string]visaInfo)
		_, err = restore(f, data, map[string]struct{}{"GB": {}, "FR": {}})
		f.Close()
		if err == nil {
			t.Errorf("accepted corrupt or duplicate record: %q", bad)
		}
	}
}

func TestStalePageStopsBeforeBulkRequests(t *testing.T) {
	scrapeDir(t)
	synctest.Test(t, func(t *testing.T) {
		const rows = `{"from":"CN","requirements":{"GB":{"status":"visa required"},"TH":{"status":"visa free","days":30}}}` + "\n"
		saved := journalFixture(time.Now(), rows)
		if err := os.WriteFile(progressPath, []byte(saved), 0o644); err != nil {
			t.Fatal(err)
		}
		source := testSource(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case catalogPath:
				return reply(http.StatusOK, testCatalog), nil
			case "/passport/united-kingdom/":
				return reply(http.StatusOK, fixturePage("united-kingdom", fixtureRule("cn", "visa-free", "60")+fixtureRule("th", "Arrival Card", "30"))), nil
			default:
				t.Fatalf("requested bulk page after stale response: %s", req.URL)
				return nil, nil
			}
		})
		checks := []freshnessCheck{{"GB", "CN", visaInfo{"visa free", 30}}}
		err := scrape(t.Context(), source, quietLog, checks)
		if err == nil || !strings.Contains(err.Error(), "freshness check failed for GB → CN") {
			t.Fatalf("expected freshness check to fail, got %v", err)
		}
		if got := readFile(t, progressPath); got != saved {
			t.Fatalf("stale response changed the checkpoint: %q", got)
		}
	})
}

func TestScrapeRejectsUnusableCheckpointBeforeFetching(t *testing.T) {
	const rows = `{"from":"CN","requirements":{"GB":{"status":"visa required"},"TH":{"status":"visa free","days":30}}}` + "\n"
	for _, tc := range []struct {
		name, problem string
		age           time.Duration
	}{
		{"legacy", "no start time", 0},
		{"unversioned", "incompatible with this parser", 0},
		{"expired", "at least 24h0m0s old", maxProgressAge},
		{"future", "start time in the future", -time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scrapeDir(t)
			synctest.Test(t, func(t *testing.T) {
				var saved string
				switch tc.name {
				case "legacy":
					saved = rows
				case "unversioned":
					saved = fmt.Sprintf("{\"started_at\":%q}\n%s", time.Now().Format(time.RFC3339Nano), rows)
				default:
					saved = journalFixture(time.Now().Add(-tc.age), rows)
				}
				if err := os.WriteFile(progressPath, []byte(saved), 0o644); err != nil {
					t.Fatal(err)
				}
				source := testSource(func(req *http.Request) (*http.Response, error) {
					t.Fatalf("requested %s with an unusable checkpoint", req.URL)
					return nil, nil
				})
				err := scrape(t.Context(), source, quietLog, nil)
				if err == nil || !strings.Contains(err.Error(), tc.problem) {
					t.Fatalf("expected %q, got %v", tc.problem, err)
				}
				if got := readFile(t, progressPath); got != saved {
					t.Fatal("unusable checkpoint was modified")
				}
			})
		})
	}
}

func TestScrapeDoesNotPublishIfCheckpointExpiresDuringFetch(t *testing.T) {
	scrapeDir(t)
	const previous = `{"GB":{"CN":{"status":"visa required"}}}`
	if err := os.WriteFile("passport-index.json", []byte(previous), 0o644); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		const rows = `{"from":"CN","requirements":{"GB":{"status":"visa required"},"TH":{"status":"visa free","days":30}}}` + "\n" +
			`{"from":"TH","requirements":{"GB":{"status":"eta","days":90},"CN":{"status":"visa free","days":30}}}` + "\n"
		saved := journalFixture(time.Now().Add(-maxProgressAge+time.Second), rows)
		if err := os.WriteFile(progressPath, []byte(saved), 0o644); err != nil {
			t.Fatal(err)
		}
		source := testSource(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case catalogPath:
				return reply(http.StatusOK, testCatalog), nil
			case "/passport/united-kingdom/":
				return reply(http.StatusOK, fixturePage("united-kingdom", fixtureRule("cn", "visa-free", "30")+fixtureRule("th", "Arrival Card", "30"))), nil
			default:
				t.Fatalf("unexpected page: %s", req.URL)
				return nil, nil
			}
		})
		err := scrape(t.Context(), source, quietLog, nil)
		if err == nil || !strings.Contains(err.Error(), "at least 24h0m0s old") {
			t.Fatalf("expected an expired snapshot, got %v", err)
		}
	})
	if got := readFile(t, "passport-index.json"); got != previous {
		t.Fatal("expired snapshot replaced the dataset")
	}
}

func TestExhaustedRetriesDoNotPublish(t *testing.T) {
	scrapeDir(t)
	if err := os.Mkdir("history", 0o755); err != nil {
		t.Fatal(err)
	}
	const previous = `{"GB":{"CN":{"status":"visa required"}}}`
	if err := os.WriteFile("passport-index.json", []byte(previous), 0o644); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		failures := 0
		source := testSource(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == catalogPath {
				return reply(http.StatusOK, testCatalog), nil
			}
			failures++
			return nil, context.DeadlineExceeded
		})
		if err := scrape(t.Context(), source, quietLog, nil); !errors.Is(err, context.DeadlineExceeded) || failures != 4 {
			t.Fatalf("failed attempts=%d err=%v; expected failure after three retries", failures, err)
		}
	})
	if got := readFile(t, "passport-index.json"); got != previous {
		t.Fatalf("previous data not preserved: %s", got)
	}
	if entries, err := os.ReadDir("history"); err != nil || len(entries) != 0 {
		t.Fatalf("unexpected archive: %v (%v)", entries, err)
	}
}
