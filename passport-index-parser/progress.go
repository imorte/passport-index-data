package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"syscall"
)

const progressPath = ".passport-index-progress.jsonl"

type checkpoint struct {
	From         string              `json:"from"`
	Requirements map[string]visaInfo `json:"requirements"`
}

// The append-only journal stores one fully validated passport per line.
func restore(f *os.File, data map[string]map[string]visaInfo, known map[string]struct{}) error {
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("locking %s (another scrape running?): %w", f.Name(), err)
	}
	r := bufio.NewReaderSize(f, 32<<10)
	var offset int64
	for count := 1; ; count++ {
		line, err := r.ReadSlice('\n')
		if err == io.EOF {
			// An interrupted write may have left an unterminated final record.
			if len(line) != 0 {
				return f.Truncate(offset)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s line %d: %w", f.Name(), count, err)
		}
		var item checkpoint
		if err := json.Unmarshal(line, &item); err != nil {
			return fmt.Errorf("%s line %d: %w", f.Name(), count, err)
		}
		if item.Requirements == nil {
			return fmt.Errorf("%s line %d: no passport requirements; move the checkpoint aside if it came from the old pair-by-pair parser", f.Name(), count)
		}
		if _, ok := known[item.From]; !ok || len(item.Requirements) != len(known)-1 {
			return fmt.Errorf("%s line %d: unknown or incomplete passport %q", f.Name(), count, item.From)
		}
		if _, exists := data[item.From]; exists {
			return fmt.Errorf("%s line %d: duplicate passport %s", f.Name(), count, item.From)
		}
		for to, req := range item.Requirements {
			if _, ok := known[to]; !ok || to == item.From || !validStatus(req.Status) || req.Days < 0 {
				return fmt.Errorf("%s line %d: invalid requirement for %s → %s", f.Name(), count, item.From, to)
			}
		}
		data[item.From] = item.Requirements
		offset += int64(len(line))
	}
}
