package survey

import (
	"os"
	"path/filepath"

	"github.com/TheHRP/trumpet/internal/audit"
	"github.com/TheHRP/trumpet/internal/auditround"
	"github.com/TheHRP/trumpet/internal/dataset"
	"github.com/TheHRP/trumpet/internal/publish"
	"github.com/TheHRP/trumpet/internal/store"
)

// readLedger reads the audit ledger of a volunteer's data directory or an
// archive's work directory. It takes no lock and writes nothing.
func readLedger(dir string) (*audit.Ledger, error) {
	if _, err := os.Lstat(filepath.Join(dir, publish.WorkMarker)); err == nil {
		return publish.ReadAuditLedger(dir)
	}
	return store.ReadAuditLedger(dir)
}

// addVerifiedHolders fills the verified-holder column from the ledger alone. This
// computer's own network group does not count, as in an audit.
func (c *crawl) addVerifiedHolders(report *Report) {
	ledger, err := readLedger(c.opts.LedgerDir)
	if err == nil {
		own, ownErr := auditround.LocalAddresses()
		for _, address := range own {
			ledger.AddOwn(address)
		}
		err = ownErr
	}
	if err != nil {
		c.say("the verified holders are unknown: %s", printable(err.Error()))
	}
	counts := make(map[[20]byte]audit.VerifiedHolderCount)
	if err == nil {
		counts = ledger.AllVerifiedHolders(c.clock.Now())
	}
	verified := func(row *Dataset) {
		row.Evidence[VerifiedHolders] = NotMeasured
		if err != nil {
			row.Evidence[VerifiedHolders] = Unknown
		} else if id, err := dataset.ParseDatasetID(row.ID); err == nil {
			if count, covered := counts[id.InfoHash()]; covered {
				row.Evidence[VerifiedHolders] = Count(count.Int())
			}
		}
	}
	for i := range report.Collections {
		for j := range report.Collections[i].Datasets {
			verified(&report.Collections[i].Datasets[j])
		}
	}
	for i := range report.Inactive {
		verified(&report.Inactive[i])
	}
}
