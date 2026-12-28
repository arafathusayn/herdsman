package sys

import "golang.org/x/sys/unix"

func readBootName() (string, error) { return unix.Sysctl("kern.bootsessionuuid") }
