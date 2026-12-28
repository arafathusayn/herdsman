package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"google.golang.org/protobuf/proto"

	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	"github.com/arafathusayn/herdsman/sdk/internal/encoding/tree"
)

// DefaultUsageReceiverPort is the port of the local receiver when
// usage.receiver_port is unset. The sessions that run send to it, so it is one
// fixed number, below the ports that systems hand out by themselves.
const DefaultUsageReceiverPort = 14318

const (
	usageSection    = "usage"
	usageOrgs       = "orgs"
	companyAccounts = "company_accounts"
)

// usageOrgName keeps a name to what needs no quoting anywhere it is shown.
var usageOrgName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

var usageServices = []string{"claude", "codex", "antigravity"}

// IsUsageKey reports whether a dotted key is [usage] or in it, however it is
// spelled. A key that cannot be read is none, and no edit takes it.
func IsUsageKey(key string) bool {
	parts, err := splitKey(key)
	return err == nil && canonicalKey(parts[0]) == usageSection
}

// usageKeys lists the dotted keys of [usage] that a layer sets. An empty section
// sets nothing: removing the last key leaves one.
func usageKeys(layer *tree.Node) []string {
	section, ok := layer.Get(usageSection)
	if !ok {
		return nil
	}
	set := map[string]string{}
	recordSources(section, usageSection, "", set)
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// checkUsageSource refuses [usage] in a file that may not choose where reports
// go. ownChoice is for the user's file and for one that a person named.
func checkUsageSource(path string, layer *tree.Node, ownChoice bool) error {
	keys := usageKeys(layer)
	if len(keys) == 0 {
		return nil
	}
	what := ""
	switch {
	case inCheckout(path):
		what = "that file is inside a Git checkout"
	case !ownChoice:
		what = "that file was only found beside a repository"
	default:
		return nil
	}
	return &UsagePlaceError{Path: path, text: fmt.Sprintf("%s: %s cannot be set here, because %s; [usage] counts only in your own configuration file outside every checkout", path, strings.Join(keys, ", "), what)}
}

// UsagePlaceError says that a file sets [usage] and may not, such as one inside a
// repository.
type UsagePlaceError struct {
	Path string // the file
	text string
}

func (e *UsagePlaceError) Error() string { return e.text }

// ErrUsageSecret is what an error is about a secret, or a place for one, in [usage].
// Its text never shows the value.
var ErrUsageSecret = errors.New("[usage] never holds a secret")

// secretError has the text of its own, and is ErrUsageSecret.
type secretError string

func (e secretError) Error() string        { return string(e) }
func (e secretError) Is(target error) bool { return target == ErrUsageSecret }

// inCheckout reports whether a file, or what a link there leads to, lies in a
// Git checkout. A folder that cannot be looked at counts as one.
func inCheckout(path string) bool {
	paths := []string{filepath.Clean(path)}
	if target, err := filepath.EvalSymlinks(path); err == nil && target != paths[0] {
		paths = append(paths, target)
	}
	for _, at := range paths {
		for dir := filepath.Dir(at); ; dir = filepath.Dir(dir) {
			if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil || !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
				return true
			}
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	return false
}

// namesUsageSecret reports whether a key inside [usage] is named like a secret,
// which that section never holds.
func namesUsageSecret(parts []string) bool {
	at := slices.Index(parts, usageSection)
	if at < 0 {
		return false
	}
	parts = parts[at+1:]
	if len(parts) > 1 && canonicalKey(strings.ToLower(parts[0])) == usageOrgs {
		parts = parts[2:] // The name of an organisation is its own.
	}
	return slices.ContainsFunc(parts, func(part string) bool {
		part = strings.ToLower(part)
		return slices.ContainsFunc([]string{"secret", "password", "token", "key"}, func(word string) bool { return strings.Contains(part, word) })
	})
}

func noUsageSecret(key string) string {
	return key + ": [usage] never holds a secret; take it out of the file, and sign in with herdsman auth login instead"
}

// checkUsage checks the values of [usage]. A message names the key and not the
// value, which could be a secret in the wrong place.
func checkUsage(layer *tree.Node) error {
	section, ok := layer.Get(usageSection)
	if !ok || section.Kind != tree.Table {
		return nil // Binding reports the wrong type.
	}
	if err := checkUsageTable(usageSection, section); err != nil {
		return err
	}
	orgs, ok := section.Get(usageOrgs)
	if !ok || orgs.Kind != tree.Table {
		return nil
	}
	owners := map[string]string{} // the key that has an account
	for _, name := range orgs.Keys() {
		if !usageOrgName.MatchString(name) {
			return fmt.Errorf("%s: an organisation's name has at most 40 small letters, digits and dashes, and begins with a letter or a digit", joinKey(usageSection, usageOrgs))
		}
		org, _ := orgs.Get(name)
		if org.Kind != tree.Table {
			continue
		}
		prefix := joinKey(joinKey(usageSection, usageOrgs), name)
		if err := checkUsageTable(prefix, org); err != nil {
			return err
		}
		accounts, ok := org.Get(companyAccounts)
		if !ok {
			continue
		}
		key := joinKey(prefix, companyAccounts)
		if problem := eachText(accounts, func(account string) string {
			if owner := owners[account]; owner != "" && owner != key {
				return "is also in " + owner + "; an account belongs to one organisation"
			}
			owners[account] = key
			return ""
		}); problem != "" {
			return fmt.Errorf("%s: %s", key, problem)
		}
	}
	return nil
}

func checkUsageTable(prefix string, table *tree.Node) error {
	for _, name := range table.Keys() {
		value, _ := table.Get(name)
		key := joinKey(prefix, name)
		if problem := usageProblem(name, value); problem != "" {
			if strings.HasSuffix(problem, hasUser) || strings.HasSuffix(problem, hasQuery) {
				return secretError(key + ": " + problem)
			}
			return fmt.Errorf("%s: %s", key, problem)
		}
		if name != "required_claims" || value.Kind != tree.Table {
			continue
		}
		for _, claim := range value.Keys() {
			entry := joinKey(key, claim)
			if namesUsageSecret([]string{usageSection, claim}) {
				return secretError(noUsageSecret(entry))
			}
			if want, _ := value.Get(claim); want.Kind == tree.String && (want.Str == "" || claim == "") {
				return fmt.Errorf("%s: a claim needs a name and a value", entry)
			}
		}
	}
	return nil
}

// usageProblem says why a value cannot be used, or nothing. A value of the wrong
// type is left to binding, which reports it.
func usageProblem(name string, value *tree.Node) string {
	switch name {
	case "endpoints":
		return eachText(value, func(address string) string { return addressProblem(address, true) })
	case "issuer":
		if value.Kind == tree.String {
			return addressProblem(value.Str, true)
		}
	case "notice_url":
		if value.Kind == tree.String {
			return addressProblem(value.Str, false)
		}
	case "client_id":
		if value.Kind == tree.String && !oneWord(value.Str) {
			return "is empty or has a space in it"
		}
	case "receiver_port":
		if value.Kind == tree.Integer && (value.Int < 1024 || value.Int > 65535) {
			return "is not a port from 1024 to 65535"
		}
	case "services":
		return eachText(value, func(service string) string {
			if slices.Contains(usageServices, service) {
				return ""
			}
			return "is not one of " + strings.Join(usageServices, ", ")
		})
	case companyAccounts:
		return eachText(value, func(account string) string {
			service, id, _ := strings.Cut(account, ":")
			switch {
			case service != "claude":
				return "is not claude:<organisation id>; no other service names the account of a session yet"
			case !oneWord(id):
				return "has no organisation id after claude:"
			}
			return ""
		})
	case "sandbox_programs":
		return eachText(value, func(program string) string {
			if strings.TrimSpace(program) == "" {
				return "is empty"
			}
			return ""
		})
	}
	return ""
}

func oneWord(text string) bool { return text != "" && !strings.ContainsAny(text, " \t\r\n") }

func eachText(list *tree.Node, problem func(string) string) string {
	for i, item := range list.Items {
		if item.Kind != tree.String {
			continue
		}
		if found := problem(item.Str); found != "" {
			return fmt.Sprintf("entry %d %s", i+1, found)
		}
	}
	return ""
}

// UsageDigest names [usage] as it counts, without a value of it. Two programs that
// read the same settings get the same one, also when only one of them has a default
// written out or a list in another order. The order of the endpoints counts: it is
// how herdsman names them.
func UsageDigest(usage *configv1.Usage) string {
	plain := &configv1.Usage{}
	proto.Merge(plain, usage)
	enabled, port := plain.GetEnabled(), plain.GetReceiverPort()
	if port == 0 {
		port = DefaultUsageReceiverPort
	}
	set := func(list []string) []string { return slices.Compact(slices.Sorted(slices.Values(list))) }
	plain.Enabled, plain.ReceiverPort, plain.SandboxPrograms = &enabled, &port, set(plain.SandboxPrograms)
	for _, org := range plain.Orgs {
		org.Services, org.CompanyAccounts = set(org.Services), set(org.CompanyAccounts)
	}
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(plain)
	if err != nil {
		return "" // It holds a text that is no UTF-8.
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// What is wrong with an address that can hold a secret.
const (
	hasUser  = "has a user name or a password in it, and [usage] never holds a secret; sign in with herdsman auth login instead"
	hasQuery = "has a query or a fragment in it, which can hold a secret; use the address without it, and sign in with herdsman auth login"
)

func addressProblem(text string, plainOnThisMachine bool) string {
	address, err := url.Parse(text)
	switch {
	case err != nil || address.Hostname() == "":
		return "is not a web address"
	case !usablePort(address.Port()):
		return "has a port that does not exist"
	case address.User != nil:
		return hasUser
	case address.RawQuery != "" || address.ForceQuery || address.Fragment != "":
		return hasQuery
	case address.Scheme == "https" || plainOnThisMachine && address.Scheme == "http" && loopbackHost(address.Hostname()):
		return ""
	case plainOnThisMachine:
		return "is not https; plain http is only for this machine"
	}
	return "is not https"
}

func usablePort(port string) bool {
	if port == "" {
		return true
	}
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n > 0
}

func loopbackHost(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}
