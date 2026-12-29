package sqlitefile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
)

// Copy writes a copy of the database at path, without its free pages, to a new file of
// mode 600. Others can read and write meanwhile; the copy has the state from its start. It
// ends soon after ctx does. After an error, the caller removes what is there of the copy.
func Copy(ctx context.Context, path string, s Schema, to string) error {
	f, err := os.OpenFile(to, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("store: copy: %w", err)
	}
	defer f.Close()
	c, err := Open(path, Reader, s)
	if err != nil {
		return err
	}
	kept, ok := c.(*keptConn)
	var from *sqlConn
	if ok {
		from, ok = kept.Conn.(*sqlConn)
	}
	if !ok {
		return errors.Join(errors.New("store: connection cannot copy"), c.Close())
	}
	// query_only would refuse the copy too. The file itself is open for reading only.
	_, err = from.Exec("PRAGMA query_only = OFF")
	if err == nil {
		_, err = from.c.ExecContext(ctx, "VACUUM INTO ?", to)
	}
	if ctx.Err() != nil {
		err = context.Cause(ctx)
	}
	if err := errors.Join(err, c.Close()); err != nil {
		return fmt.Errorf("store: copy %s: %w", path, err)
	}
	return f.Sync()
}
