// Command herdr-pin refreshes the committed herdr pin and schema golden from
// a release, and fetches the pinned binary for one host after checking its
// sha256. It is the tool behind make herdr-pin and the CI contract job.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr/apischema"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrpin"
)

const (
	defaultPinPath    = "internal/herdr/herdrpin/pin.json"
	defaultGoldenPath = "internal/herdr/testdata/herdr-schema.golden.json"
	defaultBase       = "https://github.com/herdrdev/herdr/releases/download"
)

var toolVersionRE = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?$`)

type refreshOptions struct {
	Version    string
	Base       string
	PinPath    string
	GoldenPath string
}

type fetchOptions struct {
	OutPath string
	PinPath string
	Base    string
	GOOS    string
	GOARCH  string
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "refresh":
		fs := flag.NewFlagSet("refresh", flag.ExitOnError)
		version := fs.String("version", "", "herdr version x.y.z to pin")
		base := fs.String("base", defaultBase, "release download URL prefix")
		pinPath := fs.String("pin", defaultPinPath, "path to pin.json")
		goldenPath := fs.String("golden", defaultGoldenPath, "path to schema golden")
		_ = fs.Parse(os.Args[2:])
		err := runRefresh(context.Background(), refreshOptions{Version: *version, Base: *base, PinPath: *pinPath, GoldenPath: *goldenPath})
		if err != nil {
			fail(err)
		}
	case "fetch":
		fs := flag.NewFlagSet("fetch", flag.ExitOnError)
		out := fs.String("out", "", "path to write the executable herdr binary")
		pinPath := fs.String("pin", defaultPinPath, "path to pin.json")
		base := fs.String("base", defaultBase, "release download URL prefix")
		goos := fs.String("goos", runtime.GOOS, "host GOOS")
		goarch := fs.String("goarch", runtime.GOARCH, "host GOARCH")
		_ = fs.Parse(os.Args[2:])
		err := runFetch(context.Background(), fetchOptions{OutPath: *out, PinPath: *pinPath, Base: *base, GOOS: *goos, GOARCH: *goarch})
		if err != nil {
			fail(err)
		}
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: herdr-pin refresh -version x.y.z [-base url] [-pin path] [-golden path]")
	fmt.Fprintln(os.Stderr, "       herdr-pin fetch -out path [-pin path] [-base url] [-goos os] [-goarch arch]")
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "herdr-pin:", err)
	os.Exit(1)
}

func releaseURL(base, version, asset string) string {
	return strings.TrimRight(base, "/") + "/v" + version + "/" + asset
}

func httpClient() *http.Client {
	return &http.Client{Timeout: 5 * time.Minute}
}

func download(ctx context.Context, url, dest string) (string, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", 0, err
	}
	resp, err := httpClient().Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("download %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("download %s: %s", url, resp.Status)
	}
	f, err := os.Create(dest)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), resp.Body)
	if err != nil {
		return "", 0, fmt.Errorf("download %s: %w", url, err)
	}
	if err := f.Close(); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func runRefresh(ctx context.Context, opts refreshOptions) error {
	if opts.PinPath == "" {
		opts.PinPath = defaultPinPath
	}
	if opts.GoldenPath == "" {
		opts.GoldenPath = defaultGoldenPath
	}
	if opts.Base == "" {
		opts.Base = defaultBase
	}
	if !toolVersionRE.MatchString(opts.Version) {
		return fmt.Errorf("version %q must be x.y.z", opts.Version)
	}
	hostAsset, ok := herdrpin.AssetName(runtime.GOOS, runtime.GOARCH)
	if !ok {
		return fmt.Errorf("unsupported host %s/%s: no Linux or macOS asset", runtime.GOOS, runtime.GOARCH)
	}
	tmpDir, err := os.MkdirTemp("", "herdr-pin-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	hashes := map[string]string{}
	paths := map[string]string{}
	for _, asset := range herdrpin.AssetNames() {
		path := filepath.Join(tmpDir, asset)
		sha, _, err := download(ctx, releaseURL(opts.Base, opts.Version, asset), path)
		if err != nil {
			return err
		}
		hashes[asset] = sha
		paths[asset] = path
	}
	hostPath := paths[hostAsset]
	if err := os.Chmod(hostPath, 0o755); err != nil {
		return err
	}
	env, cleanup, err := isolatedEnv(tmpDir)
	if err != nil {
		return err
	}
	defer cleanup()
	verOut, err := runCommand(ctx, env, hostPath, "--version")
	if err != nil {
		return fmt.Errorf("downloaded %s --version: %w", hostAsset, err)
	}
	fields := strings.Fields(verOut)
	if len(fields) != 2 || fields[0] != "herdr" || fields[1] != opts.Version {
		return fmt.Errorf("downloaded %s version %q does not match requested version %q (want \"herdr %s\")", hostAsset, strings.TrimSpace(verOut), opts.Version, opts.Version)
	}
	golden, err := runCommand(ctx, env, hostPath, "api", "schema", "--json")
	if err != nil {
		return fmt.Errorf("downloaded %s api schema: %w", hostAsset, err)
	}
	goldenBytes := []byte(golden)
	schema, err := apischema.Load(goldenBytes)
	if err != nil {
		return fmt.Errorf("downloaded %s schema: %w", hostAsset, err)
	}
	if schema.Protocol() <= 0 || schema.SchemaVersion() <= 0 {
		return fmt.Errorf("downloaded %s schema has protocol=%d schema_version=%d", hostAsset, schema.Protocol(), schema.SchemaVersion())
	}
	pin := herdrpin.Pin{Version: opts.Version, Protocol: schema.Protocol(), Assets: hashes}
	if err := herdrpin.Validate(pin); err != nil {
		return err
	}
	pinBytes, err := json.MarshalIndent(pin, "", "  ")
	if err != nil {
		return err
	}
	pinBytes = append(pinBytes, '\n')
	if err := writeFileAtomic(opts.GoldenPath, goldenBytes, 0o644); err != nil {
		return err
	}
	if err := writeFileAtomic(opts.PinPath, pinBytes, 0o644); err != nil {
		return err
	}
	fmt.Printf("herdr %s pinned: protocol %d, %d assets; golden %d bytes\n", opts.Version, schema.Protocol(), len(hashes), len(goldenBytes))
	return nil
}

func isolatedEnv(tmpDir string) ([]string, func(), error) {
	dirs := map[string]string{
		"HOME":            filepath.Join(tmpDir, "home"),
		"XDG_CONFIG_HOME": filepath.Join(tmpDir, "config"),
		"XDG_STATE_HOME":  filepath.Join(tmpDir, "state"),
		"XDG_RUNTIME_DIR": filepath.Join(tmpDir, "runtime"),
		"XDG_DATA_HOME":   filepath.Join(tmpDir, "data"),
		"XDG_CACHE_HOME":  filepath.Join(tmpDir, "cache"),
		"TMPDIR":          filepath.Join(tmpDir, "tmp"),
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, nil, err
		}
	}
	if err := os.Chmod(dirs["XDG_RUNTIME_DIR"], 0o700); err != nil {
		return nil, nil, err
	}
	drop := map[string]bool{
		"HOME": true, "XDG_CONFIG_HOME": true, "XDG_STATE_HOME": true, "XDG_RUNTIME_DIR": true,
		"XDG_DATA_HOME": true, "XDG_CACHE_HOME": true, "TMPDIR": true,
	}
	var env []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "HERDR_") || drop[name] {
			continue
		}
		env = append(env, entry)
	}
	for name, dir := range dirs {
		env = append(env, name+"="+dir)
	}
	return env, func() {}, nil
}

func runCommand(ctx context.Context, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func runFetch(ctx context.Context, opts fetchOptions) error {
	if opts.PinPath == "" {
		opts.PinPath = defaultPinPath
	}
	if opts.Base == "" {
		opts.Base = defaultBase
	}
	if opts.GOOS == "" {
		opts.GOOS = runtime.GOOS
	}
	if opts.GOARCH == "" {
		opts.GOARCH = runtime.GOARCH
	}
	if opts.OutPath == "" {
		return errors.New("-out is required")
	}
	data, err := os.ReadFile(opts.PinPath)
	if err != nil {
		return err
	}
	pin, err := herdrpin.Parse(data)
	if err != nil {
		return err
	}
	asset, ok := herdrpin.AssetName(opts.GOOS, opts.GOARCH)
	if !ok {
		return fmt.Errorf("unsupported host %s/%s: no Linux or macOS asset", opts.GOOS, opts.GOARCH)
	}
	want := pin.Assets[asset]
	if err := os.MkdirAll(filepath.Dir(opts.OutPath), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(opts.OutPath), ".herdr-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath)
	got, _, err := download(ctx, releaseURL(opts.Base, pin.Version, asset), tmpPath)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("sha256 mismatch for %s: got %s, pin has %s", asset, got, want)
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return err
	}
	return os.Rename(tmpPath, opts.OutPath)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
