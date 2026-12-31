package secrets

// ToolName is the program that reads this platform's keychain. It is named in full, so
// that no other program of this name in PATH is asked.
const ToolName = "/usr/bin/security"

// noAnswer is the error after the limit, which it takes.
const noAnswer = "macOS may have asked whether the program security may use the keychain, and nobody answered within %s; " +
	"run the command again and answer the question, or first unlock the keychain with: security unlock-keychain"

// notFoundExit is errSecItemNotFound as the tool reports it.
const notFoundExit = "44"

func toolArgs(service, account string) []string {
	return []string{"find-generic-password", "-s", service, "-a", account, "-w"}
}
