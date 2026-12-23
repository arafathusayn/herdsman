package sys

import "golang.org/x/sys/unix"

func exchangeNames(a, b string) error { return unix.RenamexNp(a, b, unix.RENAME_SWAP) }

func renameNew(from, to string) error { return unix.RenamexNp(from, to, unix.RENAME_EXCL) }
