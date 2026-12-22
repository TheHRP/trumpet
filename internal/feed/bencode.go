package feed

import "errors"

// errBencode marks malformed or non-canonical bencoding. The record and
// statement parsers wrap it in their own rejection reasons.
var errBencode = errors.New("feed: malformed bencode")

const maxBencodeDepth = 32

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

// bencodeByteString parses a bencoded byte string at start and returns its
// bytes and the first index after it. Lengths are canonical: no leading zero.
func bencodeByteString(data []byte, start int) ([]byte, int, error) {
	if start >= len(data) || !isDigit(data[start]) {
		return nil, 0, errBencode
	}
	i := start
	if data[i] == '0' {
		i++
		if i < len(data) && isDigit(data[i]) {
			return nil, 0, errBencode
		}
	} else {
		for i < len(data) && isDigit(data[i]) {
			i++
		}
	}
	if i >= len(data) || data[i] != ':' {
		return nil, 0, errBencode
	}
	length := 0
	for j := start; j < i; j++ {
		length = length*10 + int(data[j]-'0')
		if length > len(data) {
			return nil, 0, errBencode
		}
	}
	i++
	if i+length > len(data) {
		return nil, 0, errBencode
	}
	return data[i : i+length], i + length, nil
}

// bencodeIntEnd returns the first index after the bencoded integer at start.
func bencodeIntEnd(data []byte, start int) (int, error) {
	i := start + 1
	if i >= len(data) {
		return 0, errBencode
	}
	negative := false
	if data[i] == '-' {
		negative = true
		i++
		if i >= len(data) {
			return 0, errBencode
		}
	}
	switch {
	case data[i] == '0':
		if negative {
			return 0, errBencode
		}
		i++
		if i < len(data) && isDigit(data[i]) {
			return 0, errBencode
		}
	case data[i] >= '1' && data[i] <= '9':
		for i < len(data) && isDigit(data[i]) {
			i++
		}
	default:
		return 0, errBencode
	}
	if i >= len(data) || data[i] != 'e' {
		return 0, errBencode
	}
	return i + 1, nil
}

// bencodeValueEnd returns the first index after the bencoded value at start.
// It skips unknown values so a reader can ignore fields it does not know.
func bencodeValueEnd(data []byte, start, depth int) (int, error) {
	if depth > maxBencodeDepth || start >= len(data) {
		return 0, errBencode
	}
	switch c := data[start]; {
	case c == 'i':
		return bencodeIntEnd(data, start)
	case c == 'l':
		i := start + 1
		for {
			if i >= len(data) {
				return 0, errBencode
			}
			if data[i] == 'e' {
				return i + 1, nil
			}
			end, err := bencodeValueEnd(data, i, depth+1)
			if err != nil {
				return 0, err
			}
			i = end
		}
	case c == 'd':
		i := start + 1
		for {
			if i >= len(data) {
				return 0, errBencode
			}
			if data[i] == 'e' {
				return i + 1, nil
			}
			_, end, err := bencodeByteString(data, i)
			if err != nil {
				return 0, err
			}
			end, err = bencodeValueEnd(data, end, depth+1)
			if err != nil {
				return 0, err
			}
			i = end
		}
	case isDigit(c):
		_, end, err := bencodeByteString(data, start)
		return end, err
	default:
		return 0, errBencode
	}
}
