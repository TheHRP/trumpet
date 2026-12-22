// Package store owns a volunteer's data directory.
//
// It creates and recognises the directory, holds its exclusive lock, builds
// every path in the approved layout, and confines reads, writes and deletes
// to that directory. Dataset folders are removed only through DeleteDataset.
// The package also keeps the rebuildable state caches and the small durable
// files that a rescan cannot recover: the client ID, first-seen times, the
// local drop list and the eviction ledger. Later quarantine, local-drop,
// eviction and emergency-erase work uses this package rather than deleting
// files itself.
package store
