package survey

import (
	"cmp"
	"encoding/hex"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TheHRP/trumpet/internal/catalog"
	"github.com/TheHRP/trumpet/internal/follow"
	"github.com/TheHRP/trumpet/internal/index"
)

// Count is one number of a report. Unknown and NotMeasured are not zero.
type Count int

const (
	// Unknown means the measurement was tried and gave no number.
	Unknown Count = -1
	// NotMeasured means nothing measured it: the piece check was off, or the
	// audit ledger does not cover the dataset.
	NotMeasured Count = -2
)

// The levels of evidence. They are never added together or put in place of each
// other, and none of them is a number of copies.
const (
	Peers = iota
	PeerGroups
	Full
	FullGroups
	PieceChecked
	PieceCheckedGroups
	VerifiedHolders
	levels
)

// Evidence is what a survey knows about one dataset or split file, by level.
type Evidence [levels]Count

var columns = [levels]struct{ text, tsv, meaning string }{
	Peers:              {"PEERS", "peers", "IP addresses the DHT returned; they may be offline or hold nothing"},
	PeerGroups:         {"PEER_GRP", "peer_groups", "network groups (IPv4 /24, IPv6 /32) among PEERS"},
	Full:               {"FULL", "full", "peers that claimed every piece; a claim by the peer, not proof"},
	FullGroups:         {"FULL_GRP", "full_groups", "network groups among FULL; the main estimate of availability"},
	PieceChecked:       {"CHECKED", "piece_checked", "FULL peers that served one correct piece; not proof of the rest"},
	PieceCheckedGroups: {"CHECKED_GRP", "piece_checked_groups", "network groups among CHECKED"},
	VerifiedHolders:    {"VERIFIED", "verified_holders", "network groups that passed an audit by this machine in the last 7 days; from its ledger, not from this survey"},
}

func unknownEvidence() (e Evidence) {
	for level := range e {
		e[level] = Unknown
	}
	return e
}

// set stores the number of peers at level, and of their network groups at the
// level after it.
func (e *Evidence) set(level int, peers []netip.AddrPort) {
	groups := make(map[netip.Prefix]bool)
	for _, peer := range peers {
		groups[group(peer.Addr())] = true
	}
	e[level], e[level+1] = Count(len(peers)), Count(len(groups))
}

// min returns the smaller number at each level. An unknown input makes the level
// unknown, and one that was not measured makes it not measured.
func (e Evidence) min(other Evidence) Evidence {
	for level, count := range other {
		switch {
		case e[level] == Unknown || count == Unknown:
			e[level] = Unknown
		default:
			e[level] = min(e[level], count) // NotMeasured is below zero
		}
	}
	return e
}

// Dataset is one row about a dataset.
type Dataset struct {
	ID, Name, Collection string
	Size                 int64
	Status               index.DatasetStatus
	Evidence             Evidence
}

// File is one row about a split file. Its evidence is the minimum over the
// datasets that hold its parts.
type File struct {
	Path, SHA256 string
	Parts        int
	Evidence     Evidence
}

// Collection holds the rows of one collection.
type Collection struct {
	Name     string
	Datasets []Dataset
	Files    []File
}

// Report is the result of one survey. Inactive holds retired datasets and then
// deleted ones; no summary counts them.
type Report struct {
	Feed, Index, Class string
	Scope              string
	Collections        []Collection
	Inactive           []Dataset
	PieceCheck         bool
	LocalLedger        string
	Started, Finished  time.Time
	// Complete is false when no readable catalog describes some dataset, so
	// split files may be missing.
	Complete bool
}

// newReport lists the datasets in scope. The collections are in name order, with
// the reserved catalog collection last.
func newReport(feed follow.Result, state index.LogState, opts Options) (*Report, error) {
	report := &Report{
		Feed: feed.Address.String(), Index: hex.EncodeToString(feed.IndexInfoHash[:]), Class: feed.Root.Class,
		Scope: "active listed datasets", PieceCheck: opts.PieceCheck, LocalLedger: opts.LedgerDir, Complete: true,
	}
	byName := make(map[string][]Dataset)
	for _, row := range state.Datasets {
		if len(opts.Collections) != 0 && !slices.Contains(opts.Collections, row.Collection) {
			continue
		}
		found := Dataset{ID: row.DatasetID, Name: row.Name, Collection: row.Collection, Size: row.Size, Status: row.Status}
		switch {
		case row.Status == index.StatusListed:
			byName[row.Collection] = append(byName[row.Collection], found)
		case opts.All && (row.Status == index.StatusRetired || row.Status == index.StatusDeleted):
			report.Inactive = append(report.Inactive, found)
		}
	}
	for name, datasets := range byName {
		slices.SortFunc(datasets, compareDatasets)
		report.Collections = append(report.Collections, Collection{Name: name, Datasets: datasets})
	}
	slices.SortFunc(report.Collections, func(a, b Collection) int { return compareCollections(a.Name, b.Name) })
	slices.SortFunc(report.Inactive, func(a, b Dataset) int {
		// "retired" sorts after "deleted".
		return cmp.Or(-cmp.Compare(a.Status, b.Status), compareCollections(a.Collection, b.Collection), compareDatasets(a, b))
	})
	for _, name := range opts.Collections {
		if byName[name] == nil && !slices.ContainsFunc(report.Inactive, func(d Dataset) bool { return d.Collection == name }) {
			return nil, fmt.Errorf("%w %q", ErrNoCollection, name)
		}
	}
	if len(opts.Collections) != 0 {
		names := slices.Compact(slices.SortedFunc(slices.Values(opts.Collections), compareCollections))
		report.Scope += " of these collections only: " + strings.Join(names, ", ")
	}
	if opts.All {
		report.Scope += "; retired and deleted datasets apart"
	}
	return report, nil
}

func compareDatasets(a, b Dataset) int {
	return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
}

func compareCollections(a, b string) int {
	if (a == catalog.Collection) != (b == catalog.Collection) {
		if a == catalog.Collection {
			return 1
		}
		return -1
	}
	return cmp.Compare(a, b)
}

// rows returns every dataset to measure, in report order.
func (r *Report) rows() []Dataset {
	var rows []Dataset
	for _, collection := range r.Collections {
		rows = append(rows, collection.Datasets...)
	}
	return append(rows, r.Inactive...)
}

// shows reports whether the report has a column for level.
func (r *Report) shows(level int) bool {
	switch level {
	case PieceChecked, PieceCheckedGroups:
		return r.PieceCheck
	case VerifiedHolders:
		return r.LocalLedger != ""
	}
	return true
}

// summary counts the rows whose number at one level is below 3 and below 5. An
// unknown number is below neither.
type summary struct{ total, below3, below5, unknown int }

func (s summary) String() string {
	return fmt.Sprintf("below 3: %d, below 5: %d, unknown: %d", s.below3, s.below5, s.unknown)
}

// summarize counts rows at level. Datasets that the ledger does not cover are
// unknown at VerifiedHolders and outside its total.
func summarize(level int, rows []Evidence) (s summary) {
	for _, row := range rows {
		count := row[level]
		if count < 0 {
			s.unknown++
			if level == VerifiedHolders {
				continue
			}
		}
		s.total++
		if count >= 0 && count < 3 {
			s.below3++
		}
		if count >= 0 && count < 5 {
			s.below5++
		}
	}
	return s
}

func (c Collection) datasetEvidence() (rows []Evidence) {
	for _, row := range c.Datasets {
		rows = append(rows, row.Evidence)
	}
	return rows
}

func (c Collection) fileEvidence() (rows []Evidence) {
	for _, row := range c.Files {
		rows = append(rows, row.Evidence)
	}
	return rows
}

// all joins one kind of row over the collections.
func (r *Report) all(rows func(Collection) []Evidence) (joined []Evidence) {
	for _, collection := range r.Collections {
		joined = append(joined, rows(collection)...)
	}
	return joined
}

// Legend says in words what each column of the text form proves.
func (r *Report) Legend() string {
	var b strings.Builder
	b.WriteString("columns:\n")
	for level, column := range columns {
		if r.shows(level) {
			fmt.Fprintf(&b, "  %-11s  %s\n", column.text, column.meaning)
		}
	}
	b.WriteString("  ? is unknown and - is not measured; neither is zero. This is one snapshot. It starts no rescue and permits no eviction.\n")
	return b.String()
}

// WriteText writes the report as tables for a person.
func (r *Report) WriteText(w io.Writer) error {
	var b strings.Builder
	fmt.Fprintf(&b, "feed: %s\nclass: %s\nindex: %s\nscope: %s\n", r.Feed, r.Class, r.Index, r.Scope)
	if r.LocalLedger != "" {
		fmt.Fprintf(&b, "local ledger: %s (read-only)\n", printable(r.LocalLedger))
	}
	for _, collection := range r.Collections {
		fmt.Fprintf(&b, "\nCOLLECTION %s\n", collection.Name)
		r.datasetTable(&b, collection.Datasets)
		if len(collection.Files) == 0 {
			continue
		}
		b.WriteString("\nSPLIT FILES (availability is the minimum over the part datasets)\n")
		table := [][]string{r.header("FILE", "PARTS")}
		for _, file := range collection.Files {
			table = append(table, r.cells(file.Evidence, printable(file.Path), strconv.Itoa(file.Parts)))
		}
		writeTable(&b, table)
	}

	datasets := r.all(Collection.datasetEvidence)
	b.WriteString("\nSUMMARY (full-claim network groups)\n")
	for _, collection := range r.Collections {
		s := summarize(FullGroups, collection.datasetEvidence())
		fmt.Fprintf(&b, "collection %s: total %d, %s\n", collection.Name, s.total, s)
	}
	s := summarize(FullGroups, datasets)
	fmt.Fprintf(&b, "feed: total %d, %s\n", s.total, s)
	s = summarize(FullGroups, r.all(Collection.fileEvidence))
	fmt.Fprintf(&b, "split files: total %d, %s\n", s.total, s)
	if !r.Complete {
		b.WriteString("split files: not every catalog could be read, so split files may be missing here\n")
	}
	if r.PieceCheck {
		s = summarize(PieceCheckedGroups, datasets)
		fmt.Fprintf(&b, "piece-checked: feed total %d, %s\n", s.total, s)
	}
	if r.LocalLedger != "" {
		s = summarize(VerifiedHolders, datasets)
		fmt.Fprintf(&b, "verified holders: total %d (ledger-covered), %s\n", s.total, s)
	}

	for _, status := range []index.DatasetStatus{index.StatusRetired, index.StatusDeleted} {
		var rows []Dataset
		for _, row := range r.Inactive {
			if row.Status == status {
				rows = append(rows, row)
			}
		}
		if len(rows) != 0 {
			fmt.Fprintf(&b, "\n%s (in no summary)\n", strings.ToUpper(string(status)))
			r.datasetTable(&b, rows)
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func (r *Report) datasetTable(b *strings.Builder, rows []Dataset) {
	table := [][]string{r.header("DATASET")}
	for _, row := range rows {
		table = append(table, r.cells(row.Evidence, row.Name))
	}
	writeTable(b, table)
}

func (r *Report) header(first ...string) []string {
	for level, column := range columns {
		if r.shows(level) {
			first = append(first, column.text)
		}
	}
	return first
}

func (r *Report) cells(evidence Evidence, first ...string) []string {
	for level, count := range evidence {
		if !r.shows(level) {
			continue
		}
		switch count {
		case Unknown:
			first = append(first, "?")
		case NotMeasured:
			first = append(first, "-")
		default:
			first = append(first, strconv.Itoa(int(count)))
		}
	}
	return first
}

// writeTable writes rows of equal length, the first column to the left and the
// numbers to the right.
func writeTable(b *strings.Builder, table [][]string) {
	widths := make([]int, len(table[0]))
	for _, row := range table {
		for i, cell := range row {
			widths[i] = max(widths[i], len([]rune(cell)))
		}
	}
	for _, row := range table {
		fmt.Fprintf(b, "%-*s ", widths[0], row[0])
		for i, cell := range row[1:] {
			fmt.Fprintf(b, "  %*s", widths[i+1], cell)
		}
		b.WriteByte('\n')
	}
}

var tsvColumns = func() []string {
	names := []string{"record", "collection", "dataset", "dataset_id", "status", "path", "file_sha256", "parts"}
	for _, column := range columns {
		names = append(names, column.tsv)
	}
	return append(names, "below_3", "below_5", "total", "unknown")
}()

// WriteTSV writes the report as version 1 of the tab-separated form that
// ARCHITECTURE.md specifies.
func (r *Report) WriteTSV(w io.Writer) error {
	var b strings.Builder
	line := func(fields ...string) {
		for len(fields) > 0 && fields[len(fields)-1] == "" {
			fields = fields[:len(fields)-1]
		}
		b.WriteString(strings.Join(fields, "\t") + "\n")
	}
	var names []string
	for _, collection := range r.Collections {
		names = append(names, collection.Name)
	}
	line("trumpet-survey", "1")
	for _, meta := range [][2]string{
		{"feed", r.Feed}, {"index", r.Index}, {"class", r.Class}, {"scope", r.Scope},
		{"started", strconv.FormatInt(r.Started.Unix(), 10)}, {"finished", strconv.FormatInt(r.Finished.Unix(), 10)},
		{"complete", yesNo(r.Complete)}, {"piece_check", yesNo(r.PieceCheck)},
		{"local_ledger", escapeField(r.LocalLedger)}, {"collections", strings.Join(names, ",")},
	} {
		line("meta", meta[0], meta[1])
	}
	line(tsvColumns...)

	numbers := func(evidence Evidence) (fields []string) {
		for level, count := range evidence {
			field := ""
			if count >= 0 && r.shows(level) {
				field = strconv.Itoa(int(count))
			}
			fields = append(fields, field)
		}
		return fields
	}
	datasetLine := func(record string, row Dataset, status string) {
		line(append([]string{record, row.Collection, row.Name, row.ID, status, "", "", ""}, numbers(row.Evidence)...)...)
	}
	for _, collection := range r.Collections {
		for _, row := range collection.Datasets {
			datasetLine("dataset", row, "active")
		}
		for _, file := range collection.Files {
			line(append([]string{"file", collection.Name, "", "", "active", escapeField(file.Path), file.SHA256, strconv.Itoa(file.Parts)}, numbers(file.Evidence)...)...)
		}
	}
	for _, row := range r.Inactive {
		datasetLine("inactive", row, string(row.Status))
	}

	summaries := func(suffix string, level int, rows func(Collection) []Evidence) {
		summaryLine := func(record, collection string, s summary) {
			fields := make([]string, len(tsvColumns)-4)
			fields[0], fields[1], fields[4] = record+suffix, collection, "active"
			for _, n := range []int{s.below3, s.below5, s.total, s.unknown} {
				fields = append(fields, strconv.Itoa(n))
			}
			line(fields...)
		}
		for _, collection := range r.Collections {
			summaryLine("collection", collection.Name, summarize(level, rows(collection)))
		}
		summaryLine("feed", "", summarize(level, r.all(rows)))
	}
	summaries("", FullGroups, Collection.datasetEvidence)
	summaries("_files", FullGroups, Collection.fileEvidence)
	if r.PieceCheck {
		summaries("_checked", PieceCheckedGroups, Collection.datasetEvidence)
	}
	if r.LocalLedger != "" {
		summaries("_verified", VerifiedHolders, Collection.datasetEvidence)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func yesNo(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}

// escapeField writes backslash as \\ and every ASCII control byte as \xHH, so a
// path cannot end a field or a line.
func escapeField(text string) string {
	var b strings.Builder
	for i := range len(text) {
		switch c := text[i]; {
		case c == '\\':
			b.WriteString(`\\`)
		case c < 0x20 || c == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}
