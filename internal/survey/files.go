package survey

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/TheHRP/trumpet/internal/catalog"
	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/index"
	"github.com/TheHRP/trumpet/internal/swarm"
)

var everyPath = regexp.MustCompile("")

// addSplitFiles lists every split file of the surveyed collections, each with
// the minimum of the evidence for the datasets that hold its parts. The catalogs
// say which those are. A file with no part in a listed dataset was withdrawn from
// the feed whole, so it gets no row, as its datasets get none.
func (c *crawl) addSplitFiles(ctx context.Context, report *Report) error {
	evidence := make(map[string]Evidence)
	position := make(map[string]int)
	selected := make(map[string]bool)
	for _, collection := range report.Collections {
		if collection.Name == catalog.Collection {
			continue
		}
		selected[collection.Name] = true
		for _, row := range collection.Datasets {
			evidence[row.ID] = row.Evidence
		}
	}
	var listed, catalogRows []index.Dataset
	for _, row := range c.state.Listed() {
		switch {
		case row.Collection == catalog.Collection:
			catalogRows = append(catalogRows, row)
		case selected[row.Collection]:
			listed = append(listed, row)
			position[row.DatasetID] = row.AddPosition
		}
	}
	if len(listed) == 0 {
		return nil // Search takes an empty order for "no order given".
	}

	read := make([]catalog.Catalog, len(catalogRows))
	var next atomic.Int64
	eachAtOnce(catalogRows, catalogsAtOnce, func(row index.Dataset) {
		at := slices.IndexFunc(catalogRows, func(other index.Dataset) bool { return other.DatasetID == row.DatasetID })
		found, err := c.readCatalog(ctx, row, selected)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			c.say("catalog %s (%s) could not be read: %s", row.Name, row.DatasetID, printable(err.Error()))
			return
		}
		read[at] = found
		c.say("read catalog %d of %d", next.Add(1), len(catalogRows))
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}

	covered := catalog.Covered(read)
	for i := range read {
		read[i].Datasets = slices.DeleteFunc(read[i].Datasets, func(d catalog.Dataset) bool { return !covered[d.DatasetID] })
	}
	// The last position in each collection that no catalog could show.
	hidden := make(map[string]int)
	for _, row := range listed {
		if !covered[row.DatasetID] {
			report.Complete = false
			hidden[row.Collection] = max(hidden[row.Collection], row.AddPosition)
			c.say("no readable catalog describes dataset %s (%s), so split files in it may be missing or unknown in the report", row.Name, row.DatasetID)
		}
	}
	found, err := catalog.SearchCatalogs(read, listed, everyPath)
	if err != nil {
		report.Complete = false
		c.say("the catalogs contradict each other, so the report has no split files: %s", printable(err.Error()))
		return nil
	}
	for _, match := range found {
		if !match.Split || len(match.Parts) == 0 {
			continue
		}
		file := File{Path: match.Path, SHA256: match.WholeHash, Parts: match.Parts[0].Total}
		first := position[match.Parts[0].Dataset]
		for i, part := range match.Parts {
			if i == 0 {
				file.Evidence = evidence[part.Dataset]
			}
			file.Evidence = file.Evidence.min(evidence[part.Dataset])
			first = min(first, position[part.Dataset])
		}
		last, some := hidden[match.Collection]
		switch {
		case some && (match.Missing || last > first):
			// The hidden dataset can hold the missing part or a later version.
			file.Evidence = unknownEvidence()
		case match.Missing:
			file.Evidence = Evidence{}
		}
		at := slices.IndexFunc(report.Collections, func(x Collection) bool { return x.Name == match.Collection })
		report.Collections[at].Files = append(report.Collections[at].Files, file)
	}
	return nil
}

// readCatalog fetches the parts of one catalog that describe the selected
// collections, piece by piece within the crawl's connection limits, and joins
// them to the log's dataset IDs. Its files stay in the work folder.
//
// ponytail: one piece at a time per catalog. A catalog holds about 100 bytes per
// file, so most are a few pieces. Ask several peers at once if that gets slow.
func (c *crawl) readCatalog(ctx context.Context, row index.Dataset, selected map[string]bool) (catalog.Catalog, error) {
	id, err := dataset.ParseDatasetID(row.DatasetID)
	if err != nil {
		return catalog.Catalog{}, err
	}
	c.mu.Lock()
	source, known := c.catalogs[row.DatasetID]
	c.mu.Unlock()
	if !known {
		// It is outside the filter, or an earlier run measured it.
		if source.peers, err = c.findPeers(ctx, id); err != nil {
			return catalog.Catalog{}, fmt.Errorf("DHT lookup: %w", err)
		}
		source.peers = source.peers[:min(len(source.peers), maxPeers)]
	}
	if !source.full {
		// Pieces come from full-claim peers only.
		source.peers = c.fullClaims(ctx, id, pieceCount(row.Size), source.peers)
	}
	if source.metadata == nil {
		if source.metadata, err = c.metadata(ctx, id, row.Size, source.peers); err != nil {
			return catalog.Catalog{}, err
		}
	}

	dir := filepath.Join(c.opts.WorkDir, "catalogs", row.DatasetID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return catalog.Catalog{}, err
	}
	fetch := c.pieceFetcher(ctx, source)
	if err := swarm.WriteFiles(source.metadata, dir, []string{"manifest"}, fetch); err != nil {
		return catalog.Catalog{}, err
	}
	manifest := filepath.Join(dir, "manifest")
	contents, err := os.ReadFile(manifest)
	if err != nil {
		return catalog.Catalog{}, err
	}
	lines, err := dataset.ReadManifest(bytes.NewReader(contents))
	if err != nil {
		return catalog.Catalog{}, err
	}
	// Keep only the lines <segment>/<torrent name>/<file> of selected
	// collections. The reader then asks for no other file.
	lines = slices.DeleteFunc(lines, func(line dataset.Entry) bool {
		name := strings.Split(line.Path, "/")
		if len(name) != 3 {
			return false // the reader refuses it
		}
		collection, _, err := catalog.SplitTorrentName(name[1])
		return err == nil && !selected[collection]
	})
	if len(lines) == 0 {
		return catalog.Catalog{}, nil
	}
	var files []string
	for _, line := range lines {
		files = append(files, line.Hash[:2]+"/"+line.Hash)
	}
	if err := swarm.WriteFiles(source.metadata, dir, files, fetch); err != nil {
		return catalog.Catalog{}, err
	}
	var kept bytes.Buffer
	if err := dataset.WriteManifest(&kept, lines); err != nil {
		return catalog.Catalog{}, err
	}
	if err := os.WriteFile(manifest, kept.Bytes(), 0o600); err != nil {
		return catalog.Catalog{}, err
	}
	return catalog.Read(dir, c.state)
}

// pieceFetcher returns a function that gets one verified piece from any of the
// catalog's peers. It asks the peer that answered last first, and remembers the
// last piece, because the manifest and the files beside it often share one.
func (c *crawl) pieceFetcher(ctx context.Context, source catalogSource) func(int) ([]byte, error) {
	peers := slices.Clone(source.peers)
	held, piece := -1, []byte(nil)
	return func(index int) ([]byte, error) {
		if index == held {
			return piece, nil
		}
		last := errors.New("no peer to ask")
		for i, peer := range peers {
			err := c.connect(ctx, peer, func() (err error) {
				data, err := c.client.RequestPiece(ctx, source.metadata, peer.String(), index)
				if err == nil {
					held, piece = index, data
				}
				return err
			})
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err == nil {
				peers = slices.Concat([]netip.AddrPort{peer}, peers[:i], peers[i+1:])
				return piece, nil
			}
			last = err
		}
		return nil, fmt.Errorf("piece %d: %w", index, last)
	}
}
