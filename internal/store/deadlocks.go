package store

import (
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
)

// ErrBusy refuses a write of titles that the database gave up three times
// because another writer held some of them. Nothing of it is written.
var ErrBusy = errors.New("the catalog is busy with these titles")

// again runs write, which writes all or nothing, and once more when the
// database gave it up as a deadlock (40P01): the writer it lost to is done
// then. After three times it is ErrBusy.
func again(write func() error) error {
	for attempt := 1; ; attempt++ {
		err := write()
		var pe *pgconn.PgError
		if err == nil || !errors.As(err, &pe) || pe.Code != "40P01" {
			return err
		}
		if attempt == 3 {
			return fmt.Errorf("%w: %w", ErrBusy, err)
		}
	}
}
