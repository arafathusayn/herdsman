package sqlite

import (
	"context"
	"time"

	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// recovery is what can be done when the disk with the data is lost.
const recovery = "There is no backup. When this disk is lost, everything on it is lost, and the installation has to be set up again by hand. " +
	"Write out its definitions from time to time and keep them elsewhere."

// Status describes the installation.
type Status struct {
	Installation string
	// Epoch names the installation as it is since Since. What is issued to people names it.
	Epoch string
	Since time.Time
	// Last is the number of the last receipt.
	Last int64
	// Recovery says to a person what happens when the disk is lost.
	Recovery string
}

// Status describes the installation.
func (s *Store) Status(ctx context.Context) (Status, error) {
	st := Status{Recovery: recovery}
	err := s.Read(ctx, func(v View) error {
		_, err := v.one("SELECT id, epoch, epoch_at, (SELECT MAX(number) FROM receipt) FROM installation", nil, func(r sqlitefile.Row) {
			st.Installation, st.Epoch, st.Since, st.Last = r.Text(0), r.Text(1), time.UnixMilli(r.Int64(2)).UTC(), r.Int64(3)
		})
		return err
	})
	return st, err
}
