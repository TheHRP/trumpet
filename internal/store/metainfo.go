package store

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/TheHRP/trumpet/internal/dataset"
)

// torrentMetadata is the small, read-only part of a public BitTorrent v1
// metainfo file that a rescan needs. The BitTorrent library itself stays
// behind internal/swarm; this parser only reads the standard bencode data
// already cached in the data directory.
type torrentMetadata struct {
	InfoHash string
	Files    map[string]int64
}

type bencodeKind uint8

const (
	bencodeString bencodeKind = iota
	bencodeInt
	bencodeList
	bencodeDict
)

type bencodeValue struct {
	kind    bencodeKind
	raw     []byte
	str     []byte
	integer int64
	list    []*bencodeValue
	dict    map[string]*bencodeValue
}

type bencodeDecoder struct {
	data []byte
	off  int
}

func parseTorrentMetadata(data []byte) (torrentMetadata, error) {
	decoder := &bencodeDecoder{data: data}
	top, err := decoder.value(0)
	if err != nil {
		return torrentMetadata{}, err
	}
	if decoder.off != len(data) {
		return torrentMetadata{}, errors.New("trailing data after metainfo")
	}
	if top.kind != bencodeDict {
		return torrentMetadata{}, errors.New("metainfo is not a dictionary")
	}
	info := top.dict["info"]
	if info == nil || info.kind != bencodeDict {
		return torrentMetadata{}, errors.New("metainfo has no info dictionary")
	}
	metadata, err := metadataFromInfo(info)
	if err != nil {
		return torrentMetadata{}, err
	}
	digest := sha1.Sum(info.raw)
	metadata.InfoHash = hex.EncodeToString(digest[:])
	return metadata, nil
}

func metadataFromInfo(info *bencodeValue) (torrentMetadata, error) {
	if version := info.dict["meta version"]; version != nil {
		if version.kind != bencodeInt || version.integer > 1 {
			return torrentMetadata{}, errors.New("not a version-1 torrent")
		}
	}
	metadata := torrentMetadata{Files: make(map[string]int64)}
	name := infoString(info, "name.utf-8")
	if name == "" {
		name = infoString(info, "name")
	}

	files := info.dict["files"]
	length := info.dict["length"]
	if files != nil && length != nil {
		return torrentMetadata{}, errors.New("info has both length and files")
	}
	if files == nil {
		if length == nil || length.kind != bencodeInt || length.integer < 0 {
			return torrentMetadata{}, errors.New("single-file info lacks a valid length")
		}
		if name == "" {
			return torrentMetadata{}, errors.New("single-file info lacks a name")
		}
		if err := addTorrentFile(metadata.Files, name, length.integer); err != nil {
			return torrentMetadata{}, err
		}
		return metadata, nil
	}
	if files.kind != bencodeList {
		return torrentMetadata{}, errors.New("files is not a list")
	}
	for _, file := range files.list {
		if file.kind != bencodeDict {
			return torrentMetadata{}, errors.New("file entry is not a dictionary")
		}
		fileLength := file.dict["length"]
		if fileLength == nil || fileLength.kind != bencodeInt || fileLength.integer < 0 {
			return torrentMetadata{}, errors.New("file entry lacks a valid length")
		}
		path := infoStringList(file, "path.utf-8")
		if len(path) == 0 {
			path = infoStringList(file, "path")
		}
		if len(path) == 0 {
			return torrentMetadata{}, errors.New("file entry lacks a path")
		}
		if err := addTorrentFile(metadata.Files, strings.Join(path, "/"), fileLength.integer); err != nil {
			return torrentMetadata{}, err
		}
	}
	if len(metadata.Files) == 0 {
		return torrentMetadata{}, errors.New("torrent has no files")
	}
	return metadata, nil
}

func infoString(dict *bencodeValue, key string) string {
	value := dict.dict[key]
	if value == nil || value.kind != bencodeString {
		return ""
	}
	return string(value.str)
}

func infoStringList(dict *bencodeValue, key string) []string {
	value := dict.dict[key]
	if value == nil || value.kind != bencodeList {
		return nil
	}
	parts := make([]string, 0, len(value.list))
	for _, part := range value.list {
		if part.kind != bencodeString {
			return nil
		}
		parts = append(parts, string(part.str))
	}
	return parts
}

func addTorrentFile(files map[string]int64, path string, length int64) error {
	if err := dataset.ValidatePath(path); err != nil {
		return fmt.Errorf("unsafe torrent path %q: %w", path, err)
	}
	if _, exists := files[path]; exists {
		return fmt.Errorf("duplicate torrent path %q", path)
	}
	files[path] = length
	return nil
}

func (d *bencodeDecoder) value(depth int) (*bencodeValue, error) {
	if depth > 64 {
		return nil, errors.New("bencode nesting is too deep")
	}
	if d.off >= len(d.data) {
		return nil, io.ErrUnexpectedEOF
	}
	start := d.off
	value := &bencodeValue{}
	switch c := d.data[d.off]; {
	case c == 'i':
		d.off++
		end := indexByte(d.data, d.off, 'e')
		if end < 0 {
			return nil, io.ErrUnexpectedEOF
		}
		text := string(d.data[d.off:end])
		integer, err := parseBencodeInt(text)
		if err != nil {
			return nil, err
		}
		value.kind = bencodeInt
		value.integer = integer
		d.off = end + 1
	case c == 'l':
		d.off++
		value.kind = bencodeList
		for {
			if d.off >= len(d.data) {
				return nil, io.ErrUnexpectedEOF
			}
			if d.data[d.off] == 'e' {
				d.off++
				break
			}
			item, err := d.value(depth + 1)
			if err != nil {
				return nil, err
			}
			value.list = append(value.list, item)
		}
	case c == 'd':
		d.off++
		value.kind = bencodeDict
		value.dict = make(map[string]*bencodeValue)
		for {
			if d.off >= len(d.data) {
				return nil, io.ErrUnexpectedEOF
			}
			if d.data[d.off] == 'e' {
				d.off++
				break
			}
			key, err := d.stringValue()
			if err != nil {
				return nil, err
			}
			if _, exists := value.dict[string(key)]; exists {
				return nil, fmt.Errorf("duplicate bencode key %q", key)
			}
			item, err := d.value(depth + 1)
			if err != nil {
				return nil, err
			}
			value.dict[string(key)] = item
		}
	case c >= '0' && c <= '9':
		value.kind = bencodeString
		text, err := d.stringValue()
		if err != nil {
			return nil, err
		}
		value.str = text
	default:
		return nil, fmt.Errorf("invalid bencode byte %q", c)
	}
	value.raw = d.data[start:d.off]
	return value, nil
}

func (d *bencodeDecoder) stringValue() ([]byte, error) {
	start := d.off
	for d.off < len(d.data) && d.data[d.off] >= '0' && d.data[d.off] <= '9' {
		d.off++
	}
	if start == d.off || d.off >= len(d.data) || d.data[d.off] != ':' {
		return nil, errors.New("invalid bencode string length")
	}
	digits := string(d.data[start:d.off])
	if len(digits) > 1 && digits[0] == '0' {
		return nil, errors.New("non-canonical bencode string length")
	}
	length, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || length < 0 {
		return nil, errors.New("invalid bencode string length")
	}
	d.off++
	if length > int64(len(d.data)-d.off) {
		return nil, io.ErrUnexpectedEOF
	}
	text := d.data[d.off : d.off+int(length)]
	d.off += int(length)
	return text, nil
}

func parseBencodeInt(text string) (int64, error) {
	if text == "" {
		return 0, errors.New("empty bencode integer")
	}
	digits := text
	if digits[0] == '-' {
		digits = digits[1:]
		if digits == "" || digits == "0" {
			return 0, errors.New("invalid bencode integer")
		}
	}
	if len(digits) > 1 && digits[0] == '0' {
		return 0, errors.New("non-canonical bencode integer")
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, errors.New("invalid bencode integer")
		}
	}
	return strconv.ParseInt(text, 10, 64)
}

func indexByte(data []byte, from int, wanted byte) int {
	for i := from; i < len(data); i++ {
		if data[i] == wanted {
			return i
		}
	}
	return -1
}
