// Package herdrpin is the one committed pin for the herdr version, its
// socket protocol and the sha256 of each published Linux and macOS binary.
package herdrpin

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
)

//go:embed pin.json
var pinJSON []byte

// Pin is the content of pin.json.
type Pin struct {
	Version  string            `json:"version"`
	Protocol int               `json:"protocol"`
	Assets   map[string]string `json:"assets"`
}

var assetNames = []string{
	"herdr-linux-x86_64",
	"herdr-linux-aarch64",
	"herdr-macos-x86_64",
	"herdr-macos-aarch64",
}

var (
	versionRE = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?$`)
	sha256RE  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// AssetNames returns the published Linux and macOS assets in a fixed order.
func AssetNames() []string { return append([]string(nil), assetNames...) }

// AssetName maps a Go OS and architecture to the release asset name.
func AssetName(goos, goarch string) (string, bool) {
	switch goos + "/" + goarch {
	case "linux/amd64":
		return "herdr-linux-x86_64", true
	case "linux/arm64":
		return "herdr-linux-aarch64", true
	case "darwin/amd64":
		return "herdr-macos-x86_64", true
	case "darwin/arm64":
		return "herdr-macos-aarch64", true
	default:
		return "", false
	}
}

// Parse decodes and validates a pin document.
func Parse(data []byte) (Pin, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var p Pin
	if err := dec.Decode(&p); err != nil {
		return Pin{}, fmt.Errorf("herdr pin: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return Pin{}, fmt.Errorf("herdr pin: trailing data")
	}
	if err := Validate(p); err != nil {
		return Pin{}, err
	}
	return p, nil
}

// Validate checks the fields a pin must carry.
func Validate(p Pin) error {
	if !versionRE.MatchString(p.Version) {
		return fmt.Errorf("herdr pin: version %q is not x.y.z", p.Version)
	}
	if p.Protocol <= 0 {
		return fmt.Errorf("herdr pin: protocol %d must be positive", p.Protocol)
	}
	if len(p.Assets) != len(assetNames) {
		return fmt.Errorf("herdr pin: got %d assets, want %d", len(p.Assets), len(assetNames))
	}
	for _, name := range assetNames {
		sha, ok := p.Assets[name]
		if !ok {
			return fmt.Errorf("herdr pin: missing asset %s", name)
		}
		if !sha256RE.MatchString(sha) {
			return fmt.Errorf("herdr pin: %s sha256 %q is not 64 lowercase hex", name, sha)
		}
	}
	return nil
}

var embedded = mustParse(pinJSON)

func mustParse(data []byte) Pin {
	p, err := Parse(data)
	if err != nil {
		panic(err)
	}
	return p
}

// Version is the pinned herdr version.
func Version() string { return embedded.Version }

// Protocol is the pinned herdr socket protocol.
func Protocol() int { return embedded.Protocol }

// Assets returns a copy of the asset name to sha256 map.
func Assets() map[string]string { return maps.Clone(embedded.Assets) }

// AssetSHA256 returns the pinned sha256 of an asset.
func AssetSHA256(asset string) (string, bool) {
	sha, ok := embedded.Assets[asset]
	return sha, ok
}
