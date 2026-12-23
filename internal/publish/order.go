package publish

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
)

const (
	// IndexOrderFile records the exact historical file order of
	// index.torrent. It is a work-directory cache, not part of the index
	// payload, so a lost torrent does not force an order guess.
	IndexOrderFile   = "index-order"
	indexOrderHeader = "trumpet-index-order 1"
)

func encodeIndexOrder(order []string) []byte {
	var b strings.Builder
	b.WriteString(indexOrderHeader)
	b.WriteByte('\n')
	for _, name := range order {
		b.WriteString(name)
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

func parseIndexOrder(data []byte) ([]string, error) {
	if len(data) == 0 || data[len(data)-1] != '\n' {
		return nil, errors.New("publish: index order has no final newline")
	}
	lines := strings.Split(string(data[:len(data)-1]), "\n")
	if len(lines) < 2 || lines[0] != indexOrderHeader {
		return nil, errors.New("publish: unsupported index order format")
	}
	order := make([]string, 0, len(lines)-1)
	seen := make(map[string]bool, len(lines)-1)
	for _, name := range lines[1:] {
		if name == "" || strings.ContainsRune(name, '\r') {
			return nil, errors.New("publish: malformed index order path")
		}
		if seen[name] {
			return nil, fmt.Errorf("publish: index order names %q twice", name)
		}
		seen[name] = true
		order = append(order, name)
	}
	if len(order) == 0 {
		return nil, errors.New("publish: index order has no files")
	}
	return order, nil
}

func readIndexOrder(work *WorkDir) ([]string, bool, error) {
	path, err := work.Resolve(IndexOrderFile)
	if err != nil {
		return nil, false, nil
	}
	data, err := readFileIfRegular(path)
	if err != nil {
		// The order log is a repair cache. An unreadable one must not
		// stop a publish that the torrent and publish-state can serve.
		return nil, false, nil
	}
	order, err := parseIndexOrder(data)
	if err != nil {
		return nil, false, nil
	}
	return order, true, nil
}

func writeIndexOrder(work *WorkDir, order []string) error {
	if len(order) == 0 {
		return nil
	}
	data := encodeIndexOrder(order)
	path, err := work.Resolve(IndexOrderFile)
	if err != nil {
		return err
	}
	current, _ := readFileIfRegular(path)
	if bytes.Equal(current, data) {
		return nil
	}
	return atomicWriteFile(work, IndexOrderFile, data, 0o644)
}
