// Package version names the version of the herdsman SDK.
package version

// Version is the SemVer version of the SDK's contracts. The Go module's tag
// (sdk/v<version>) and the TypeScript package carry the same one. The daemon
// and `herdsman spec cli` report it, and nothing refuses another version.
const Version = "1.0.0"
