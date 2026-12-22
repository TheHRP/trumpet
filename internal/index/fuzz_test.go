package index

import "testing"

// FuzzParseEntry checks that arbitrary input never panics the entry parser or
// the pure operations callers run on a parsed entry. Ordinary `go test` runs
// this target's seed corpus.
func FuzzParseEntry(f *testing.F) {
	f.Add([]byte(workedEntry1))
	f.Add([]byte(workedEntry9))
	f.Add([]byte(testBodyForLine("previous=" + workedRootID + " kind=delete dataset=0000000000000000000000000000000000000001")))
	f.Add([]byte(""))
	f.Add([]byte("trumpet-entry 2\nprevious=x kind=add\n"))
	f.Add([]byte("\x00\xff\n"))

	f.Fuzz(func(t *testing.T, data []byte) {
		entry, err := ParseEntry(data)
		if err == nil {
			_ = entry.Encode()
			_ = entry.EncodeBody()
			_ = entry.EncodeLine()
			_ = entry.Hash()
			_ = entry.Validate()
			_ = entry.UnknownFields()
			_ = entry.Signers()
			_ = entry.ValidSigners(nil)
		}

		line, lineErr := ParseBodyLine(data)
		if lineErr == nil {
			_ = line.Encode()
			_ = line.EncodeBody()
			_ = line.Hash()
			_ = line.Validate()
			_ = line.UnknownFields()
			_ = line.Signers()
		}
	})
}
