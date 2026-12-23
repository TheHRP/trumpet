package publish

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/TheHRP/trumpet/internal/keys"
)

const feedAddressHeader = "trumpet-feed-address 1"

// feedAddressParseError marks a feed-address file whose contents do not
// parse. A usable publish-state can repair it; when neither copy is usable,
// publish refuses to guess a feed key hint.
type feedAddressParseError struct {
	err error
}

func (e *feedAddressParseError) Error() string { return e.err.Error() }
func (e *feedAddressParseError) Unwrap() error { return e.err }

func readFeedAddress(work *WorkDir) (string, bool, error) {
	path, err := work.Resolve(FeedAddressFile)
	if err != nil {
		return "", false, err
	}
	data, err := readFileIfRegular(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("publish: read %s: %w", FeedAddressFile, err)
	}
	address, err := parseFeedAddress(data)
	if err != nil {
		return "", false, &feedAddressParseError{
			err: fmt.Errorf("publish: %s: %w", FeedAddressFile, err),
		}
	}
	return address, true, nil
}

func parseFeedAddress(data []byte) (string, error) {
	lines := bytes.Split(data, []byte{'\n'})
	if len(lines) < 2 || string(lines[0]) != feedAddressHeader {
		return "", errors.New("unsupported feed address format")
	}
	var address string
	for _, line := range lines[1:] {
		if len(line) == 0 {
			continue
		}
		name, value, ok := bytes.Cut(line, []byte{'='})
		if !ok {
			return "", fmt.Errorf("malformed line %q", line)
		}
		switch string(name) {
		case "address":
			address = string(value)
		default:
			// Version 1 readers ignore fields they do not know.
		}
	}
	if address == "" {
		return "", errors.New("no feed address")
	}
	if _, err := keys.ParseFeedAddress(address); err != nil {
		return "", fmt.Errorf("invalid feed address: %w", err)
	}
	return address, nil
}

func encodeFeedAddress(address string) []byte {
	var buffer bytes.Buffer
	buffer.WriteString(feedAddressHeader)
	buffer.WriteByte('\n')
	buffer.WriteString("address=")
	buffer.WriteString(address)
	buffer.WriteByte('\n')
	return buffer.Bytes()
}

func writeFeedAddress(work *WorkDir, address string) error {
	parsed, err := keys.ParseFeedAddress(address)
	if err != nil {
		return fmt.Errorf("publish: invalid feed address for %s: %w", FeedAddressFile, err)
	}
	canonical, err := parsed.Text()
	if err != nil {
		return fmt.Errorf("publish: encode feed address for %s: %w", FeedAddressFile, err)
	}
	return atomicWriteFile(work, FeedAddressFile, encodeFeedAddress(canonical), 0o644)
}

// stageFeedAddress writes the first-publish address copy into the managed
// temporary directory before the index swap. Recovery installs it only when
// the matching index is present, so a crash cannot leave an index without a
// recoverable hint.
func stageFeedAddress(work *WorkDir, address string) (string, error) {
	parsed, err := keys.ParseFeedAddress(address)
	if err != nil {
		return "", fmt.Errorf("publish: invalid feed address for %s: %w", FeedAddressFile, err)
	}
	canonical, err := parsed.Text()
	if err != nil {
		return "", fmt.Errorf("publish: encode feed address for %s: %w", FeedAddressFile, err)
	}
	managed, err := work.ManagedTempDir()
	if err != nil {
		return "", err
	}
	temporary, err := os.CreateTemp(managed, ".feed-address-stage-*")
	if err != nil {
		return "", err
	}
	temporaryName := temporary.Name()
	stagedName := filepath.Join(managed, stagedFeedAddressName)
	committed := false
	defer func() {
		_ = temporary.Close()
		if !committed {
			_ = os.Remove(temporaryName)
		}
	}()
	if err := temporary.Chmod(0o644); err != nil {
		return "", err
	}
	if err := writeAll(temporary, encodeFeedAddress(canonical)); err != nil {
		return "", err
	}
	if err := temporary.Sync(); err != nil {
		return "", err
	}
	if err := temporary.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(temporaryName, stagedName); err != nil {
		return "", err
	}
	committed = true
	return stagedName, nil
}

// recoverStagedFeedAddress installs a staged first-publish address copy.
// The caller has already established that the index is present or restored.
func recoverStagedFeedAddress(root string, tempDirs []string) error {
	var staged []string
	for _, dir := range tempDirs {
		path := filepath.Join(dir, stagedFeedAddressName)
		data, err := readFileIfRegular(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("publish: read staged feed address: %w", err)
		}
		if _, err := parseFeedAddress(data); err != nil {
			return fmt.Errorf("publish: staged feed address: %w", err)
		}
		staged = append(staged, path)
	}
	if len(staged) == 0 {
		return nil
	}
	if len(staged) > 1 {
		return errors.New("publish: multiple staged feed address copies")
	}
	target := filepath.Join(root, FeedAddressFile)
	if err := os.Rename(staged[0], target); err != nil {
		return fmt.Errorf("publish: restore feed address: %w", err)
	}
	return nil
}

// repairFeedAddress leaves an already-correct copy byte-for-byte alone and
// replaces a missing or malformed one.
func repairFeedAddress(work *WorkDir, address string) error {
	current, ok, err := readFeedAddress(work)
	if err != nil {
		var parseErr *feedAddressParseError
		if !errors.As(err, &parseErr) {
			return err
		}
		ok = false
	}
	if ok {
		currentAddress, currentErr := keys.ParseFeedAddress(current)
		wantedAddress, wantedErr := keys.ParseFeedAddress(address)
		if currentErr == nil && wantedErr == nil &&
			currentAddress.RootHash == wantedAddress.RootHash &&
			bytes.Equal(currentAddress.FeedKeyHint, wantedAddress.FeedKeyHint) {
			return nil
		}
	}
	return writeFeedAddress(work, address)
}

// durableFeedAddress picks the stored address that belongs to the verified
// index root. publish-state is the everyday handoff; feed-address is the
// independent copy that preserves the hint when that cache is lost. A
// state or address file for another root is ignored when the other copy
// matches, and a same-root hint conflict is fatal rather than a silent
// reissue of the feed address.
func durableFeedAddress(work *WorkDir, rootHash [sha256.Size]byte) (keys.FeedAddress, bool, error) {
	state, haveState, stateErr := readPublishState(work)
	if stateErr != nil {
		var parseErr *publishStateParseError
		if !errors.As(stateErr, &parseErr) {
			return keys.FeedAddress{}, false, stateErr
		}
		haveState = false
	}
	copyText, haveCopy, copyErr := readFeedAddress(work)
	if copyErr != nil {
		var parseErr *feedAddressParseError
		if !errors.As(copyErr, &parseErr) {
			return keys.FeedAddress{}, false, copyErr
		}
		haveCopy = false
	}

	var stateAddress, copyAddress keys.FeedAddress
	var err error
	if haveState {
		stateAddress, err = keys.ParseFeedAddress(state.Address)
		if err != nil {
			return keys.FeedAddress{}, false, fmt.Errorf("publish: %s: %w", PublishStateFile, err)
		}
	}
	if haveCopy {
		copyAddress, err = keys.ParseFeedAddress(copyText)
		if err != nil {
			return keys.FeedAddress{}, false, fmt.Errorf("publish: %s: %w", FeedAddressFile, err)
		}
	}

	stateMatches := haveState && stateAddress.RootHash == rootHash
	copyMatches := haveCopy && copyAddress.RootHash == rootHash
	switch {
	case stateMatches && copyMatches:
		if bytes.Equal(stateAddress.FeedKeyHint, copyAddress.FeedKeyHint) {
			return stateAddress, true, nil
		}
		return keys.FeedAddress{}, false, fmt.Errorf("publish: %s and %s carry different feed key hints for this feed; restore the address that was handed out", PublishStateFile, FeedAddressFile)
	case stateMatches:
		return stateAddress, true, nil
	case copyMatches:
		return copyAddress, true, nil
	case haveState || haveCopy:
		return keys.FeedAddress{}, false, errors.New("publish: stored feed address belongs to a different root statement")
	default:
		return keys.FeedAddress{}, false, nil
	}
}

func requireDurableFeedAddress(work *WorkDir, rootHash [sha256.Size]byte) (keys.FeedAddress, error) {
	address, ok, err := durableFeedAddress(work, rootHash)
	if err != nil {
		return keys.FeedAddress{}, err
	}
	if !ok {
		return keys.FeedAddress{}, errors.New("publish: feed address is lost: restore publish-state or feed-address before publishing")
	}
	return address, nil
}
