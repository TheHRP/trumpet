// Package store owns a volunteer's data directory.
//
// It creates and recognises the directory, holds its exclusive lock, builds
// every path in the approved layout, and confines reads, writes and deletes
// to that directory. Dataset folders are removed only through DeleteDataset.
// Later quarantine, local-drop, eviction and emergency-erase work uses this
// package rather than deleting files itself.
package store
