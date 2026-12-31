package feed

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/TheHRP/trumpet/internal/keys"
	"github.com/TheHRP/trumpet/internal/swarm"
)

const (
	// RecordMessageName is the BEP 10 extension name of the message that
	// passes the DHT record between peers of the index swarm. The name is the
	// version: an incompatible payload gets a new name.
	RecordMessageName = "tr_dht_record"
	// StatementMessageName is the BEP 10 extension name of the message that
	// passes one key-statement item between peers of the index swarm. Its payload
	// has the same form and the same size limit as a record message.
	StatementMessageName = "tr_key_statement"
	// MaxRecordMessageSize is the largest payload of either message. A larger one
	// is dropped before parsing.
	MaxRecordMessageSize = 1280
)

// ErrInvalidMessage means a message payload is too large or is not one
// canonical bencoded BEP 44 item.
var ErrInvalidMessage = errors.New("feed: malformed index-swarm message")

// EncodeRecordMessage returns the message payload for a complete signed item:
// one bencoded dictionary with the keys k, salt, seq, sig and v.
func EncodeRecordMessage(item Item) ([]byte, error) {
	payload := fmt.Appendf(nil, "d1:k%d:%s4:salt%d:%s3:seqi%de3:sig%d:%s1:v%se",
		len(item.Key), item.Key[:], len(item.Salt), item.Salt, item.Sequence,
		len(item.Signature), item.Signature[:], item.Value)
	if len(payload) > MaxRecordMessageSize {
		return nil, fmt.Errorf("%w: %d bytes", ErrInvalidMessage, len(payload))
	}
	return payload, nil
}

// DecodeRecordMessage reads the item in a message payload. Unknown fields are
// ignored. It checks the form only: nothing in the item may be used until
// AcceptRecord or AcceptStatementItem has accepted it.
func DecodeRecordMessage(payload []byte) (Item, error) {
	if len(payload) > MaxRecordMessageSize {
		return Item{}, fmt.Errorf("%w: %d bytes", ErrInvalidMessage, len(payload))
	}
	if len(payload) == 0 || payload[0] != 'd' {
		return Item{}, fmt.Errorf("%w: not a dictionary", ErrInvalidMessage)
	}
	fields := make(map[string][]byte)
	previous := ""
	i := 1
	for i < len(payload) && payload[i] != 'e' {
		name, start, err := bencodeByteString(payload, i)
		if err != nil {
			return Item{}, fmt.Errorf("%w: %v", ErrInvalidMessage, err)
		}
		end, err := bencodeValueEnd(payload, start, 0)
		if err != nil {
			return Item{}, fmt.Errorf("%w: %v", ErrInvalidMessage, err)
		}
		if len(fields) > 0 && string(name) <= previous {
			return Item{}, fmt.Errorf("%w: keys are not in order", ErrInvalidMessage)
		}
		previous = string(name)
		fields[previous] = payload[start:end]
		i = end
	}
	if i != len(payload)-1 {
		return Item{}, fmt.Errorf("%w: unterminated dictionary or trailing bytes", ErrInvalidMessage)
	}

	key, keyErr := messageBytes(fields, "k", keys.PublicKeySize, keys.PublicKeySize)
	salt, saltErr := messageBytes(fields, "salt", 0, swarm.MaxSaltSize)
	signature, signatureErr := messageBytes(fields, "sig", keys.SignatureSize, keys.SignatureSize)
	if err := errors.Join(keyErr, saltErr, signatureErr); err != nil {
		return Item{}, err
	}
	seq := fields["seq"]
	if len(seq) < 3 || seq[0] != 'i' {
		return Item{}, fmt.Errorf("%w: seq is not an integer", ErrInvalidMessage)
	}
	sequence, err := strconv.ParseInt(string(seq[1:len(seq)-1]), 10, 64)
	if err != nil || sequence < 1 {
		return Item{}, fmt.Errorf("%w: seq is outside 1..%d", ErrInvalidMessage, maxSequence)
	}
	value := fields["v"]
	if len(value) == 0 || len(value) > swarm.MaxValueSize {
		return Item{}, fmt.Errorf("%w: v is %d bytes", ErrInvalidMessage, len(value))
	}
	item := Item{Salt: salt, Sequence: sequence, Value: value}
	copy(item.Key[:], key)
	copy(item.Signature[:], signature)
	return item.Clone(), nil
}

// messageBytes returns a field that must be a byte string of smallest to
// largest bytes.
func messageBytes(fields map[string][]byte, name string, smallest, largest int) ([]byte, error) {
	data, _, err := bencodeByteString(fields[name], 0)
	if err != nil || len(data) < smallest || len(data) > largest {
		return nil, fmt.Errorf("%w: %s is missing or has the wrong type or length", ErrInvalidMessage, name)
	}
	return data, nil
}
