package config

import (
	"github.com/arafathusayn/herdsman/sdk/internal/encoding/tree"
)

// CheckValue says whether a value would be accepted for a key, without a file.
// The text is as for SetFile.
func CheckValue(key, value string) error {
	resolved, err := resolveKey(key, configDescriptor())
	if err != nil {
		return err
	}
	node, err := textNode(resolved, value)
	if err != nil {
		return err
	}
	root := tree.NewTable()
	if err := setPath(root, resolved.segments, node); err != nil {
		return err
	}
	return checkUsage(root)
}
