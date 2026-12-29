package audit

// VerifiedHolderCount is the number of other verified holders of one
// dataset, as established by this client's own audit ledger in the last
// window. Its count is unexported and it has no exported constructor: only
// the verified-holder ledger in this package can mint one. A raw integer,
// DHT holder estimate, peer count, or peer's piece claim is not a
// VerifiedHolderCount and cannot be passed to the eviction gate by mistake.
type VerifiedHolderCount struct{ n int }

// newVerifiedHolderCount is the ledger's only mint. It is deliberately
// unexported; CountVerifiedHolders calls it with the groups in the ledger.
func newVerifiedHolderCount(n int) VerifiedHolderCount {
	if n < 0 {
		n = 0
	}
	return VerifiedHolderCount{n: n}
}

// Int returns the number of other verified holders.
func (c VerifiedHolderCount) Int() int { return c.n }

// Count returns the number of other verified holders.
func (c VerifiedHolderCount) Count() int { return c.n }
