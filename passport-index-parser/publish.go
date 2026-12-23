package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	stageDir  = ".passport-index-publish"
	newDir    = stageDir + "/new"
	backupDir = stageDir + "/backup"
)

type outputFile struct {
	name  string
	write func(io.Writer, map[string]map[string]visaInfo) error
}

var outputFiles = [...]outputFile{
	{"passport-index.json", func(w io.Writer, data map[string]map[string]visaInfo) error {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(data)
	}},
	csvFile("passport-index-matrix.csv", writeMatrixCSV, countryName),
	csvFile("passport-index-matrix-iso2.csv", writeMatrixCSV, strings.ToUpper),
	csvFile("passport-index-matrix-iso3.csv", writeMatrixCSV, countryISO3),
	csvFile("passport-index-tidy.csv", writeTidyCSV, countryName),
	csvFile("passport-index-tidy-iso2.csv", writeTidyCSV, strings.ToUpper),
	csvFile("passport-index-tidy-iso3.csv", writeTidyCSV, countryISO3),
}

func countryName(iso2 string) string { return iso2ToName[iso2] }
func countryISO3(iso2 string) string { return iso2ToISO3[iso2] }

func csvFile(name string, write func(io.Writer, map[string]map[string]visaInfo, func(string) string) error, code func(string) string) outputFile {
	return outputFile{name, func(w io.Writer, data map[string]map[string]visaInfo) error {
		return write(w, data, code)
	}}
}

func writeOutputs(data map[string]map[string]visaInfo) error {
	if err := stageOutputs(data); err != nil {
		return fmt.Errorf("staging dataset: %w", err)
	}
	return publishOutputs()
}

func stageOutputs(data map[string]map[string]visaInfo) (err error) {
	if err := os.Mkdir(stageDir, 0o700); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(stageDir))
		}
	}()
	const preparing = stageDir + "/previous"
	if err := os.Mkdir(newDir, 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(preparing, 0o755); err != nil {
		return err
	}
	for _, spec := range outputFiles {
		if err := spec.stage(data); err != nil {
			return fmt.Errorf("writing %s: %w", spec.name, err)
		}
		info, err := os.Lstat(spec.name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", spec.name)
		}
		if err := os.Link(spec.name, filepath.Join(preparing, spec.name)); err != nil {
			return err
		}
	}
	// The backup directory is the transaction marker. No live file can change
	// until the entire backup is visible under this name.
	return os.Rename(preparing, backupDir)
}

func (spec outputFile) stage(data map[string]map[string]visaInfo) error {
	f, err := os.Create(filepath.Join(newDir, spec.name))
	if err != nil {
		return err
	}
	err = spec.write(f, data)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

func publishOutputs() (err error) {
	defer func() { err = errors.Join(err, recoverPublication()) }()

	previous, err := os.ReadDir(backupDir)
	if err != nil {
		return err
	}
	var archive string
	if len(previous) != 0 {
		archive, err = nextArchive(time.Now())
		if err != nil {
			return err
		}
	}
	for _, spec := range outputFiles {
		if err := os.Rename(filepath.Join(newDir, spec.name), spec.name); err != nil {
			return fmt.Errorf("installing %s: %w", spec.name, err)
		}
	}

	// Retire the marker only after every new file is installed. Moving it to
	// history publishes the complete archive at once.
	if archive == "" {
		return os.Remove(backupDir)
	}
	if err := os.Rename(backupDir, archive); err != nil {
		return fmt.Errorf("archiving previous dataset to %s: %w", archive, err)
	}
	log.Printf("Archived previous dataset in %s", archive)
	return nil
}

func nextArchive(now time.Time) (string, error) {
	const history = "history"
	if err := os.MkdirAll(history, 0o755); err != nil {
		return "", err
	}
	base := filepath.Join(history, now.Format("2006-01-02"))
	for archive, n := base, 1; ; {
		if _, err := os.Lstat(archive); errors.Is(err, os.ErrNotExist) {
			return archive, nil
		} else if err != nil {
			return "", err
		}
		n++
		archive = fmt.Sprintf("%s-%02d", base, n)
	}
}

// Called with the scrape lock held, both on publish errors and on the next
// invocation after a crash. Keep every backup until the entire rollback succeeds.
func recoverPublication() error {
	if _, err := os.Stat(backupDir); err == nil {
		if err := rollbackPublication(); err != nil {
			return fmt.Errorf("restoring previous dataset from %s: %w", backupDir, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.RemoveAll(stageDir)
}

func rollbackPublication() error {
	const temp = stageDir + "/restore"
	for _, spec := range outputFiles {
		// A prior rollback may have been interrupted between Link and Rename.
		if err := os.Remove(temp); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		err := os.Link(filepath.Join(backupDir, spec.name), temp)
		if errors.Is(err, os.ErrNotExist) {
			// The file did not exist before this publication.
			if err := os.Remove(spec.name); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if err := os.Rename(temp, spec.name); err != nil {
			return err
		}
	}
	// Don't leave the marker in place while deleting its contents: cleanup can
	// also be interrupted, and a partial backup must not be used for recovery.
	return os.Rename(backupDir, stageDir+"/restored")
}
