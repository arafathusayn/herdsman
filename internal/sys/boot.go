package sys

import (
	"errors"
	"strings"
)

// BootName names the time since the machine was switched on. Another boot of this or of
// any other machine has another name, so what Elapsed gives can be compared only while the
// name stays.
func BootName() (string, error) {
	name, err := readBootName()
	if err != nil {
		return "", err
	}
	return parseBootName(name)
}

// parseBootName takes a UUID that is not all zeros. Anything else could be the same after
// the next boot.
func parseBootName(raw string) (string, error) {
	name := strings.ToLower(strings.TrimSpace(raw))
	digits := strings.ReplaceAll(name, "-", "")
	if len(name) != 36 || len(digits) != 32 || strings.Trim(digits, "0123456789abcdef") != "" || strings.Trim(digits, "0") == "" {
		return "", errors.New("the system gives no name for this boot")
	}
	return name, nil
}
