package session

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// HousekeepingStamp reads a time saved under name in housekeeping_meta (zero
// when never saved). It survives restarts, so a daily pass is daily across
// app launches too.
func (s *Store) HousekeepingStamp(ctx context.Context, name string) (time.Time, error) {
	if s == nil || s.db == nil {
		return time.Time{}, errors.New("session: no store")
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS housekeeping_meta (name TEXT PRIMARY KEY, value INTEGER NOT NULL)`); err != nil {
		return time.Time{}, err
	}
	var stamp int64
	err := s.db.QueryRowContext(ctx, `SELECT value FROM housekeeping_meta WHERE name = ?`, name).Scan(&stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(stamp, 0), nil
}

// SetHousekeepingStamp saves t under name.
func (s *Store) SetHousekeepingStamp(ctx context.Context, name string, t time.Time) error {
	if s == nil || s.db == nil {
		return errors.New("session: no store")
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS housekeeping_meta (name TEXT PRIMARY KEY, value INTEGER NOT NULL)`); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO housekeeping_meta(name,value) VALUES(?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value`, name, t.Unix())
	return err
}
