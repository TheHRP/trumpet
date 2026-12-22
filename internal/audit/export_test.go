package audit

// NewVerifiedHolderCountForTest exposes the ledger's mint to the audit
// package's external tests only. It is compiled only for tests, so the
// production API still has no exported constructor.
var NewVerifiedHolderCountForTest = newVerifiedHolderCount
