//go:build !unix

package index_test

import "os"

func scaleAllocatedBytes(info os.FileInfo) int64 { return info.Size() }

func scalePeakRSSBytes() int64 { return 0 }
