package sys

import "os"

func readBootName() (string, error) {
	name, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return string(name), err
}
