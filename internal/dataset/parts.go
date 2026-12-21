package dataset

import (
	"errors"
	"fmt"
	"sort"
)

const partSuffixLength = len(".part0000of0000")

// PartPath returns the part path for part number of total. Both numbers are
// zero-padded to four digits, as required by the dataset format.
func PartPath(original string, number, total int) (string, error) {
	if original == "" {
		return "", errors.New("dataset: empty original path")
	}
	if number < 1 || total < 1 || number > total {
		return "", fmt.Errorf("dataset: invalid part number %d of %d", number, total)
	}
	if total > 9999 {
		return "", fmt.Errorf("dataset: part count %d exceeds 9999", total)
	}
	return fmt.Sprintf("%s.part%04dof%04d", original, number, total), nil
}

// ParsePartPath parses a path ending in .partNNNNofMMMM. It returns
// ok == false when the path is not a valid part path.
func ParsePartPath(path string) (original string, number, total int, ok bool) {
	if !HasPartSuffix(path) {
		return "", 0, 0, false
	}
	original = path[:len(path)-partSuffixLength]
	if original == "" {
		return "", 0, 0, false
	}

	suffix := path[len(path)-partSuffixLength:]
	number = fourDigits(suffix[5:9])
	total = fourDigits(suffix[11:15])
	if number < 1 || total < 1 || number > total {
		return "", 0, 0, false
	}
	return original, number, total, true
}

// HasPartSuffix reports whether path ends in .part followed by four digits,
// "of", and four more digits. Publish uses this to reserve the suffix,
// including for numbers that do not form a valid part (for example, part
// zero), so an ordinary file can never be mistaken for part of a split file.
func HasPartSuffix(path string) bool {
	if len(path) < partSuffixLength {
		return false
	}
	suffix := path[len(path)-partSuffixLength:]
	if suffix[:5] != ".part" || suffix[9:11] != "of" {
		return false
	}
	for _, i := range []int{5, 6, 7, 8, 11, 12, 13, 14} {
		if suffix[i] < '0' || suffix[i] > '9' {
			return false
		}
	}
	return true
}

func fourDigits(s string) int {
	return int(s[0]-'0')*1000 + int(s[1]-'0')*100 + int(s[2]-'0')*10 + int(s[3]-'0')
}

// DatasetFiles is the parsed contents of one dataset. ID is optional; when
// present, it is copied into each grouped Part.Dataset.
type DatasetFiles struct {
	ID       string
	Manifest []Entry
	Wholes   []Entry
}

// Part is one part of a split file. Path is the full part path and Hash is the
// hash of that part, as listed in the dataset's manifest.
type Part struct {
	Dataset string
	Hash    string
	Path    string
	Number  int
	Total   int
}

// SplitFile groups the available parts of one original file. Parts are sorted
// by part number. Missing is true when a part number is absent or when the
// input contains conflicting copies of a part number. WholeHash is empty when
// no matching wholes line was supplied.
type SplitFile struct {
	Path      string
	WholeHash string
	Parts     []Part
	Missing   bool
}

type groupKey struct {
	path  string
	total int
	whole string
}

type partIdentity struct {
	hash    string
	path    string
	dataset string
}

type partSet map[partIdentity]struct{}

type splitGroup struct {
	parts map[int]partSet
}

// GroupParts groups the part lines from several datasets by original path,
// part count and whole-file hash. Each dataset's own wholes line identifies
// the version; a unique wholes line elsewhere in the input is a fallback.
// Ordinary, non-part manifest lines are ignored.
func GroupParts(datasets []DatasetFiles) []SplitFile {
	localWholes := make([]map[string]string, len(datasets))
	globalWholes := make(map[string]map[string]struct{})
	for i, dataset := range datasets {
		localWholes[i] = make(map[string]string)
		for _, whole := range dataset.Wholes {
			if previous, ok := localWholes[i][whole.Path]; ok && previous != whole.Hash {
				localWholes[i][whole.Path] = ""
			} else if !ok {
				localWholes[i][whole.Path] = whole.Hash
			}
			if globalWholes[whole.Path] == nil {
				globalWholes[whole.Path] = make(map[string]struct{})
			}
			globalWholes[whole.Path][whole.Hash] = struct{}{}
		}
	}

	groups := make(map[groupKey]*splitGroup)
	for i, dataset := range datasets {
		for _, entry := range dataset.Manifest {
			original, number, total, ok := ParsePartPath(entry.Path)
			if !ok {
				continue
			}

			whole := localWholes[i][original]
			if whole == "" && len(globalWholes[original]) == 1 {
				for only := range globalWholes[original] {
					whole = only
				}
			}

			key := groupKey{path: original, total: total, whole: whole}
			group := groups[key]
			if group == nil {
				group = &splitGroup{parts: make(map[int]partSet)}
				groups[key] = group
			}
			if group.parts[number] == nil {
				group.parts[number] = make(partSet)
			}
			identity := partIdentity{hash: entry.Hash, path: entry.Path, dataset: dataset.ID}
			group.parts[number][identity] = struct{}{}
		}
	}

	keys := make([]groupKey, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].path != keys[j].path {
			return keys[i].path < keys[j].path
		}
		if keys[i].total != keys[j].total {
			return keys[i].total < keys[j].total
		}
		return keys[i].whole < keys[j].whole
	})

	result := make([]SplitFile, 0, len(keys))
	for _, key := range keys {
		group := groups[key]
		split := SplitFile{Path: key.path, WholeHash: key.whole}
		for number := 1; number <= key.total; number++ {
			identities := group.parts[number]
			if len(identities) == 0 {
				split.Missing = true
				continue
			}

			candidates := make([]partIdentity, 0, len(identities))
			for identity := range identities {
				candidates = append(candidates, identity)
			}
			sort.Slice(candidates, func(i, j int) bool {
				if candidates[i].hash != candidates[j].hash {
					return candidates[i].hash < candidates[j].hash
				}
				if candidates[i].path != candidates[j].path {
					return candidates[i].path < candidates[j].path
				}
				return candidates[i].dataset < candidates[j].dataset
			})
			if len(candidates) > 1 {
				for _, candidate := range candidates[1:] {
					if candidate.hash != candidates[0].hash || candidate.path != candidates[0].path {
						split.Missing = true
						break
					}
				}
			}
			chosen := candidates[0]
			split.Parts = append(split.Parts, Part{
				Dataset: chosen.dataset,
				Hash:    chosen.hash,
				Path:    chosen.path,
				Number:  number,
				Total:   key.total,
			})
		}
		result = append(result, split)
	}
	return result
}

// GroupEntries is the one-dataset form of GroupParts. It is useful when all
// manifest and wholes lines have already been collected into two slices.
func GroupEntries(manifest, wholes []Entry) []SplitFile {
	return GroupParts([]DatasetFiles{{Manifest: manifest, Wholes: wholes}})
}
