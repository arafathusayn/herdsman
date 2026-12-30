package secrets

// ToolName is the program that reads this platform's keyring. It is found through PATH,
// because it has no fixed place.
const ToolName = "secret-tool"

// noAnswer is the error after the limit, which it takes.
const noAnswer = "the keyring did not answer within %s; it can be locked and wait for a person: " +
	"unlock it in the desktop session, then run the command again"

// notFoundExit is what the tool returns for an item that is not stored.
const notFoundExit = "1"

func toolArgs(service, account string) []string {
	return []string{"lookup", "service", service, "account", account}
}
