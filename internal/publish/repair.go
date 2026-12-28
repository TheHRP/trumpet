package publish

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/TheHRP/trumpet/internal/keys"
)

// RepairRootItemOptions are the inputs of the offline root-item repair.
// WorkDir and FeedKeyPath are required. The feed key must be the address
// hint key, which is usually the previous feed key after a rotation.
type RepairRootItemOptions struct {
	WorkDir     string
	FeedKeyPath string
	Stderr      io.Writer
}

// RepairRootItem restores root.item with the address hint key. It is the
// recovery path for a feed-key rotation whose new key cannot sign the
// original hint's root item. It opens no network connection and does not
// change the index, publish-state or the feed key.
func RepairRootItem(options RepairRootItemOptions) error {
	if options.WorkDir == "" {
		return errors.New("publish: --work-dir is required")
	}
	if options.FeedKeyPath == "" {
		return errors.New("publish: --feed-key is required")
	}
	stderr := options.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	work, verified, err := openVerifiedIndex(options.WorkDir, time.Now().UTC())
	if err != nil {
		return err
	}
	defer work.Unlock()
	address, err := requireDurableFeedAddress(work, verified.Root.RootHash())
	if err != nil {
		return err
	}
	feedKey, err := keys.Load(options.FeedKeyPath)
	if err != nil {
		return fmt.Errorf("publish: read feed key: %w", err)
	}
	if err := writeHintRootItem(work, stderr, verified.Root, address, feedKey); err != nil {
		return err
	}
	return nil
}
