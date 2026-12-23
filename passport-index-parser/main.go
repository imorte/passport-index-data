package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/schollz/progressbar/v3"
)

// visaInfo holds the normalized visa requirement for a country pair.
type visaInfo struct {
	Status string `json:"status"`
	Days   int    `json:"days,omitempty"`
}

// --- Status normalization ---------------------------------------------------

// statusSuffixes are stripped from source status values after lowercasing.
var statusSuffixes = []string{" (ease)", " (fast track)"}

// statusReplace maps normalized lowercase statuses to unified values.
var statusReplace = map[string]string{
	"exit-entry permit":        "visa required",
	"e-ticket":                 "visa free",
	"visa-free":                "visa free",
	"tourist card":             "visa free",
	"digital arrival card":     "visa free",
	"arrival card":             "visa free",
	"free visa on arrival":     "visa on arrival",
	"evisa":                    "e-visa",
	"evisa on arrival":         "e-visa", // Online approval is required before travel.
	"pre-enrollment":           "eta",
	"evisitors":                "eta",
	"tourist registration":     "eta",
	"visa waiver registration": "eta",
	"not admitted":             "no admission",
	"trump ban":                "no admission",
}

func normalizeStatus(status string) string {
	status = strings.ToLower(strings.TrimSpace(status))
	for _, suffix := range statusSuffixes {
		status = strings.TrimSuffix(status, suffix)
	}
	if first, second, ok := strings.Cut(status, "·"); ok {
		if strings.TrimSpace(first) == "evisa" {
			switch strings.TrimSpace(second) {
			case "visa on arrival", "free visa on arrival":
				return "visa on arrival"
			}
		}
		return status // Unknown combination; validate it as a whole.
	}
	if normalized, ok := statusReplace[status]; ok {
		return normalized
	}
	return status
}

func validStatus(status string) bool {
	switch status {
	case "visa free", "visa on arrival", "eta", "e-visa", "visa required", "no admission":
		return true
	}
	return false
}

// --- Sorting ----------------------------------------------------------------

func rowSortKey(iso2 string) string {
	if k, ok := sortKeyBase[iso2]; ok {
		return k
	}
	return iso2ToName[iso2]
}

func colSortKey(iso2 string) string {
	if k, ok := sortKeyCol[iso2]; ok {
		return k
	}
	return rowSortKey(iso2)
}

func sortCountries(keyFunc func(string) string) []string {
	sorted := make([]string, len(countryCodes))
	copy(sorted, countryCodes)
	sort.Slice(sorted, func(i, j int) bool {
		return keyFunc(sorted[i]) < keyFunc(sorted[j])
	})
	return sorted
}

func destinationOrder() []string {
	cols := sortCountries(colSortKey)
	first := cols[0]
	copy(cols, cols[1:])
	cols[len(cols)-1] = first
	return cols
}

// --- CSV output -------------------------------------------------------------

// visaValue returns the CSV display value for a visaInfo.
// For "visa free" entries returns the number of days; otherwise the status text.
func visaValue(vi visaInfo) string {
	if strings.HasPrefix(vi.Status, "visa free") && vi.Days > 0 {
		return strconv.Itoa(vi.Days)
	}
	return vi.Status
}

func writeMatrixCSV(out io.Writer, data map[string]map[string]visaInfo, codeFunc func(string) string) error {
	rows := sortCountries(rowSortKey)
	cols := destinationOrder()

	w := csv.NewWriter(out)

	header := make([]string, len(cols)+1)
	header[0] = "Passport"
	for i, c := range cols {
		header[i+1] = codeFunc(c)
	}
	if err := w.Write(header); err != nil {
		return err
	}

	for _, from := range rows {
		row := make([]string, len(cols)+1)
		row[0] = codeFunc(from)
		for i, to := range cols {
			if from == to {
				row[i+1] = "-1"
			} else if vi, ok := data[strings.ToUpper(from)][strings.ToUpper(to)]; ok {
				row[i+1] = visaValue(vi)
			}
		}
		if err := w.Write(row); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func writeTidyCSV(out io.Writer, data map[string]map[string]visaInfo, codeFunc func(string) string) error {
	rows := sortCountries(rowSortKey)
	cols := destinationOrder()

	w := csv.NewWriter(out)

	if err := w.Write([]string{"Passport", "Destination", "Requirement"}); err != nil {
		return err
	}

	for _, from := range rows {
		fromUpper := strings.ToUpper(from)
		for _, to := range cols {
			val := ""
			if from == to {
				val = "-1"
			} else if vi, ok := data[fromUpper][strings.ToUpper(to)]; ok {
				val = visaValue(vi)
			}
			if err := w.Write([]string{codeFunc(from), codeFunc(to), val}); err != nil {
				return err
			}
		}
	}
	w.Flush()
	return w.Error()
}

// --- Main -------------------------------------------------------------------

type freshnessCheck struct {
	from, to string
	want     visaInfo
}

// Verified against the public passport tables on 23 December 2026.
// A mismatch requires review: it can be a stale feed or a legitimate policy change.
var freshnessChecks = []freshnessCheck{
	{"GB", "CN", visaInfo{Status: "visa free", Days: 30}},
	{"GB", "TH", visaInfo{Status: "visa free", Days: 30}},
	{"JO", "AZ", visaInfo{Status: "visa free", Days: 90}},
	{"SA", "RU", visaInfo{Status: "visa free", Days: 90}},
}

func passportCodes() map[string]struct{} {
	codes := make(map[string]struct{}, len(countryCodes))
	for _, code := range countryCodes {
		codes[strings.ToUpper(code)] = struct{}{}
	}
	return codes
}

func main() {
	logFileName := fmt.Sprintf("passport-index-parser-%s.log", time.Now().Format("20060102-150405.000000000"))
	logFile, err := os.OpenFile(logFileName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		log.Fatalf("Creating log file: %v", err)
	}
	defer logFile.Close()
	log.SetOutput(io.MultiWriter(os.Stderr, logFile))
	parseLog := log.New(logFile, "", log.LstdFlags)
	log.Printf("Parsing log: %s", logFileName)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	source := &passportSource{client: &http.Client{Timeout: 15 * time.Second}}
	if len(os.Args) != 1 {
		if len(os.Args) != 3 {
			log.Fatal("usage: passport-index-parser [FROM TO]")
		}
		codes := passportCodes()
		from, to := strings.ToUpper(os.Args[1]), strings.ToUpper(os.Args[2])
		if _, ok := codes[from]; !ok {
			log.Fatalf("unknown passport code %q", from)
		}
		if _, ok := codes[to]; !ok || from == to {
			log.Fatalf("invalid destination %q for passport %s", to, from)
		}
		slugs, err := source.catalog(ctx, codes)
		if err != nil {
			log.Fatal(err)
		}
		row, err := source.passport(ctx, from, slugs[from], codes, parseLog)
		if err != nil {
			log.Fatal(err)
		}
		vi := row[to]
		fmt.Printf("From=%s To=%s Status=%q Days=%d\n", os.Args[1], os.Args[2], vi.Status, vi.Days)
		return
	}

	if err := scrape(ctx, source, parseLog, freshnessChecks); err != nil {
		log.Fatal(err)
	}
}

func scrape(ctx context.Context, source *passportSource, parseLog *log.Logger, checks []freshnessCheck) error {
	codes := passportCodes()
	data := make(map[string]map[string]visaInfo, len(codes))
	f, err := os.OpenFile(progressPath, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("locking %s (another scrape running?): %w", f.Name(), err)
	}
	if err := recoverPublication(); err != nil {
		return err
	}
	started, err := restore(f, data, codes)
	if err != nil {
		return err
	}
	log.Printf("Starting HTML scrape: %d passports, %d restored", len(codes), len(data))
	fresh := started.IsZero()
	if fresh {
		started = time.Now()
	}

	slugs, err := source.catalog(ctx, codes)
	if err != nil {
		return err
	}
	// Always reload the control pages, even on resume. They are not journaled.
	controls := make(map[string]map[string]visaInfo)
	for _, check := range checks {
		row := controls[check.from]
		if row == nil {
			row, err = source.passport(ctx, check.from, slugs[check.from], codes, parseLog)
			if err != nil {
				return fmt.Errorf("freshness check failed: %w", err)
			}
			controls[check.from] = row
		}
		if got := row[check.to]; got != check.want {
			return fmt.Errorf("freshness check failed for %s → %s: got %+v, expected %+v; verify the source and current policy before updating", check.from, check.to, got, check.want)
		}
	}
	for from, row := range controls {
		data[from] = row
	}

	bar := progressbar.NewOptions64(int64(len(codes)),
		progressbar.OptionSetDescription("Scraping"),
		progressbar.OptionSetWriter(os.Stderr),
		progressbar.OptionShowCount(),
		progressbar.OptionShowIts(),
		progressbar.OptionSetItsString("passports"),
		progressbar.OptionThrottle(200*time.Millisecond),
		progressbar.OptionShowElapsedTimeOnFinish(),
		progressbar.OptionSetPredictTime(true),
		progressbar.OptionFullWidth(),
		progressbar.OptionSetTheme(progressbar.Theme{
			Saucer:        "█",
			SaucerHead:    "█",
			SaucerPadding: "░",
			BarStart:      "",
			BarEnd:        "",
		}),
	)
	bar.Add(len(data))
	defer fmt.Fprintln(os.Stderr)

	encoder := json.NewEncoder(f)
	if fresh {
		if err := encoder.Encode(journalHeader{Version: progressVersion, StartedAt: started}); err != nil {
			return fmt.Errorf("saving progress header: %w", err)
		}
	}
	for _, code := range countryCodes {
		from := strings.ToUpper(code)
		if _, done := data[from]; done {
			continue
		}
		row, err := source.passport(ctx, from, slugs[from], codes, parseLog)
		if err != nil {
			return fmt.Errorf("scrape stopped at %d/%d passports; rerun to resume from %s: %w", len(data), len(codes), f.Name(), err)
		}
		if err := encoder.Encode(checkpoint{From: from, Requirements: row}); err != nil {
			return fmt.Errorf("saving progress: %w", err)
		}
		data[from] = row
		bar.Add(1)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := checkProgressAge(f.Name(), started, time.Now()); err != nil {
		return err
	}
	bar.Finish()
	if err := f.Sync(); err != nil {
		return err
	}
	if err := writeOutputs(data); err != nil {
		return err
	}
	if err := os.Remove(progressPath); err != nil {
		return err
	}
	log.Printf("Done! %d passports, %d pairs written", len(data), len(data)*(len(data)-1))
	return nil
}
