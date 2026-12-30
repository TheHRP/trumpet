package survey

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TheHRP/trumpet/internal/dataset"
)

// ErrCheckpoint means a checkpoint cannot be used for this survey.
var ErrCheckpoint = errors.New("the checkpoint cannot be used")

const checkpointHeader = "trumpet-survey-checkpoint\t1"

// checkpointColumns are the measured levels. The verified holders are not among
// them: they are read from the ledger when the report is made.
var checkpointColumns = append([]string{"record", "dataset_id"}, tsvColumns[8:8+VerifiedHolders]...)

// checkpoint is the file finished datasets are recorded in. A nil one records
// nothing.
type checkpoint struct{ file *os.File }

func (k *checkpoint) close() {
	if k != nil {
		k.file.Close()
	}
}

// record adds one finished dataset. The line is on disk when it returns. A line
// that a crash cut short has no line break, and a resume drops it.
func (k *checkpoint) record(id string, evidence Evidence) error {
	if k == nil {
		return nil
	}
	fields := []string{"dataset", id}
	for _, count := range evidence[:VerifiedHolders] {
		field := ""
		if count >= 0 {
			field = strconv.Itoa(int(count))
		}
		fields = append(fields, field)
	}
	if _, err := io.WriteString(k.file, strings.Join(fields, "\t")+"\n"); err != nil {
		return err
	}
	return k.file.Sync()
}

// checkpointMeta is what a resumed survey must match, by key.
func (c *crawl) checkpointMeta(report *Report) [][2]string {
	return [][2]string{
		{"feed", report.Feed}, {"index", report.Index}, {"class", report.Class},
		{"scope", report.Scope}, {"piece_check", yesNo(report.PieceCheck)},
	}
}

// openCheckpoint starts the checkpoint the options name, or loads the one to
// resume: its finished datasets, its seed and its start time.
func (c *crawl) openCheckpoint(report *Report) (*checkpoint, error) {
	switch {
	case c.opts.Checkpoint != "":
		file, err := os.OpenFile(c.opts.Checkpoint, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("%w: %s exists; use --resume to continue it, or name a new file", ErrCheckpoint, c.opts.Checkpoint)
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrCheckpoint, err)
		}
		var b strings.Builder
		b.WriteString(checkpointHeader + "\n")
		for _, meta := range append(c.checkpointMeta(report),
			[2]string{"seed", c.seedText()}, [2]string{"started", strconv.FormatInt(report.Started.Unix(), 10)}) {
			fmt.Fprintf(&b, "meta\t%s\t%s\n", meta[0], meta[1])
		}
		b.WriteString(strings.Join(checkpointColumns, "\t") + "\n")
		if _, err = file.WriteString(b.String()); err == nil {
			err = file.Sync()
		}
		if err != nil {
			file.Close()
			return nil, fmt.Errorf("%w: %w", ErrCheckpoint, err)
		}
		return &checkpoint{file}, nil

	case c.opts.Resume != "":
		file, err := os.OpenFile(c.opts.Resume, os.O_RDWR, 0)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrCheckpoint, err)
		}
		if err := c.resume(file, report); err != nil {
			file.Close()
			return nil, fmt.Errorf("%w: %s: %w", ErrCheckpoint, c.opts.Resume, err)
		}
		return &checkpoint{file}, nil
	}
	return nil, nil
}

// resume reads a checkpoint and leaves the file ready for the next line. It
// changes the file only after every check has passed.
func (c *crawl) resume(file *os.File, report *Report) error {
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return errors.Join(err, errors.New("it is not a regular file"))
	}
	contents, err := io.ReadAll(file)
	if err != nil {
		return err
	}
	whole := int64(bytes.LastIndexByte(contents, '\n') + 1)
	lines := strings.Split(string(contents[:whole]), "\n")
	lines = lines[:len(lines)-1]
	if len(lines) == 0 || lines[0] != checkpointHeader {
		return errors.New("it is not a version 1 survey checkpoint")
	}

	known := make(map[string]bool)
	for _, row := range report.rows() {
		known[row.ID] = true
	}
	meta := make(map[string]string)
	var header []string
	measured := make(map[string]Evidence)
	for i, line := range lines[1:] {
		fields := strings.Split(line, "\t")
		switch {
		case fields[0] == "meta" && len(fields) == 3:
			meta[fields[1]] = fields[2]
		case fields[0] == "record":
			header = fields
		case fields[0] == "dataset":
			id, evidence, err := c.parseRow(header, fields)
			if err != nil {
				return fmt.Errorf("line %d: %w", i+2, err)
			}
			if !known[id] {
				return fmt.Errorf("line %d: dataset %s is not in this survey", i+2, id)
			}
			measured[id] = evidence
		}
	}
	for _, want := range c.checkpointMeta(report) {
		if got := meta[want[0]]; got != want[1] {
			return fmt.Errorf("its %s is %q, and this survey's is %q; start a new survey", want[0], printable(got), want[1])
		}
	}
	// Without its header, the lines this run appends could not be read again.
	if len(header) < len(checkpointColumns) || !slices.Equal(header[:len(checkpointColumns)], checkpointColumns) {
		return errors.New("its column header is missing or not the one of version 1")
	}
	seed, err := hex.DecodeString(meta["seed"])
	if err != nil || len(seed) != len(c.seed) {
		return errors.New("it has no valid seed")
	}
	started, err := strconv.ParseInt(meta["started"], 10, 64)
	if err != nil {
		return errors.New("it has no valid start time")
	}
	if err := file.Truncate(whole); err != nil {
		return err
	}
	if _, err := file.Seek(whole, io.SeekStart); err != nil {
		return err
	}
	copy(c.seed[:], seed)
	report.Started = time.Unix(started, 0)
	c.measured = measured
	return nil
}

// parseRow reads one dataset line by its column names. Columns it does not know
// are ignored.
func (c *crawl) parseRow(header, fields []string) (string, Evidence, error) {
	evidence := unknownEvidence()
	idAt := slices.Index(header, "dataset_id")
	if idAt < 0 || idAt >= len(fields) {
		return "", evidence, errors.New("it has no dataset ID")
	}
	if _, err := dataset.ParseDatasetID(fields[idAt]); err != nil {
		return "", evidence, err
	}
	for level := range VerifiedHolders {
		if level >= PieceChecked && !c.opts.PieceCheck {
			evidence[level] = NotMeasured
			continue
		}
		at := slices.Index(header, columns[level].tsv)
		if at < 0 {
			return "", evidence, fmt.Errorf("it has no column %s", columns[level].tsv)
		}
		if at >= len(fields) || fields[at] == "" {
			continue
		}
		count, err := strconv.ParseUint(fields[at], 10, 31)
		if err != nil {
			return "", evidence, fmt.Errorf("invalid %s %q", columns[level].tsv, printable(fields[at]))
		}
		evidence[level] = Count(count)
	}
	return fields[idAt], evidence, nil
}
