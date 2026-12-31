package sqlite

import (
	"context"
	"time"

	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// recovery is what can be done when the disk with the data is lost.
const recovery = "Nothing makes a backup by itself. When this disk is lost, only a file of herdsman cloud backup that lies elsewhere brings the installation back."

// Status describes the installation.
type Status struct {
	Installation string
	// Epoch names the installation as it is since Since. What is issued to people names it.
	Epoch string
	Since time.Time
	// Last is the number of the last receipt.
	Last int64
	// LastDate is the last date that was written for anything. See Ahead.
	LastDate time.Time
	// Recovery says to a person what happens when the disk is lost.
	Recovery string
}

// Status describes the installation.
func (s *Store) Status(ctx context.Context) (Status, error) {
	st := Status{Recovery: recovery}
	err := s.Read(ctx, func(v View) error {
		_, err := v.one("SELECT id, epoch, epoch_at, (SELECT MAX(number) FROM receipt), latest_at FROM installation", nil, func(r sqlitefile.Row) {
			st.Installation, st.Epoch, st.Since, st.Last = r.Text(0), r.Text(1), time.UnixMilli(r.Int64(2)).UTC(), r.Int64(3)
			st.LastDate = time.UnixMilli(r.Int64(4)).UTC()
		})
		return err
	})
	return st, err
}
