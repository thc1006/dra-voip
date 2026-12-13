/*
Copyright The DRA VoIP Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package executor

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5/pgconn"
)

// Postgres is the set database in the PostgreSQL at URL, g2.cfg's db_url.
type Postgres struct{ URL string }

var _ Database = Postgres{}

// Rows reads the rows of the rtpengine table.
func (p Postgres) Rows(ctx context.Context) ([]Row, error) {
	var rows []Row
	err := p.exec(ctx, func(c *pgconn.PgConn) error {
		res, err := c.Exec(ctx, "SELECT setid, url, disabled FROM rtpengine").ReadAll()
		if err != nil {
			return err
		}
		for _, r := range res[0].Rows {
			id, err := strconv.ParseInt(string(r[0]), 10, 32)
			if err != nil {
				return err
			}
			rows = append(rows, Row{SetID: int32(id), URL: string(r[1]), Disabled: string(r[2]) != "0"})
		}
		return nil
	})
	return rows, err
}

// Put adds row, or sets disabled in the row of its set ID and URL.
func (p Postgres) Put(ctx context.Context, row Row) error {
	disabled := 0
	if row.Disabled {
		disabled = 1
	}
	return p.exec(ctx, func(c *pgconn.PgConn) error {
		url, err := c.EscapeString(row.URL)
		if err != nil {
			return err
		}
		_, err = c.Exec(ctx, fmt.Sprintf("INSERT INTO rtpengine (setid, url, disabled) VALUES (%d, '%s', %d) "+
			"ON CONFLICT (setid, url) DO UPDATE SET disabled = EXCLUDED.disabled", row.SetID, url, disabled)).ReadAll()
		return err
	})
}

// exec runs f on a new connection, so a restarted server needs nothing.
func (p Postgres) exec(ctx context.Context, f func(*pgconn.PgConn) error) error {
	c, err := pgconn.Connect(ctx, p.URL)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(ctx) }()
	return f(c)
}
