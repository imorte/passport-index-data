package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"
)

const (
	progressPath    = ".passport-index-progress.jsonl"
	progressVersion = 1 // Bump when normalization changes: checkpoints store normalized rules.
	maxProgressAge  = 24 * time.Hour
)

type journalHeader struct {
	Version   int       `json:"version"`
	StartedAt time.Time `json:"started_at"`
}

type checkpoint struct {
	From         string              `json:"from"`
	Requirements map[string]visaInfo `json:"requirements"`
}

func checkProgressAge(name string, started, now time.Time) error {
	switch {
	case started.IsZero():
		return fmt.Errorf("%s has no start time; move the checkpoint aside while the parser is stopped", name)
	case started.After(now):
		return fmt.Errorf("%s has a start time in the future; check the clock or move the checkpoint aside", name)
	case now.Sub(started) >= maxProgressAge:
		return fmt.Errorf("%s is at least %s old; move the checkpoint aside while the parser is stopped", name, maxProgressAge)
	default:
		return nil
	}
}

// The append-only journal starts with a timestamp and stores one complete passport per subsequent line.
func restore(f *os.File, data map[string]map[string]visaInfo, known map[string]struct{}) (time.Time, error) {
	r := bufio.NewReaderSize(f, 32<<10)
	var offset int64
	var header journalHeader
	for count := 1; ; count++ {
		line, err := r.ReadSlice('\n')
		if err == io.EOF {
			// An interrupted write may have left an unterminated final record.
			if len(line) != 0 {
				err = f.Truncate(offset)
			} else {
				err = nil
			}
			return header.StartedAt, err
		}
		if err != nil {
			return time.Time{}, fmt.Errorf("%s line %d: %w", f.Name(), count, err)
		}
		offset += int64(len(line))
		if count == 1 {
			if err := json.Unmarshal(line, &header); err != nil {
				return time.Time{}, fmt.Errorf("%s line %d: %w", f.Name(), count, err)
			}
			if err := checkProgressAge(f.Name(), header.StartedAt, time.Now()); err != nil {
				return time.Time{}, err
			}
			if header.Version != progressVersion {
				return time.Time{}, fmt.Errorf("%s is incompatible with this parser; move the checkpoint aside while the parser is stopped", f.Name())
			}
			continue
		}
		var item checkpoint
		if err := json.Unmarshal(line, &item); err != nil {
			return time.Time{}, fmt.Errorf("%s line %d: %w", f.Name(), count, err)
		}
		if _, ok := known[item.From]; !ok || item.Requirements == nil || len(item.Requirements) != len(known)-1 {
			return time.Time{}, fmt.Errorf("%s line %d: unknown or incomplete passport %q", f.Name(), count, item.From)
		}
		if _, exists := data[item.From]; exists {
			return time.Time{}, fmt.Errorf("%s line %d: duplicate passport %s", f.Name(), count, item.From)
		}
		for to, req := range item.Requirements {
			if _, ok := known[to]; !ok || to == item.From || !validStatus(req.Status) || req.Days < 0 {
				return time.Time{}, fmt.Errorf("%s line %d: invalid requirement for %s → %s", f.Name(), count, item.From, to)
			}
		}
		data[item.From] = item.Requirements
	}
}
