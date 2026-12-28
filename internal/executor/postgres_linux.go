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
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// postgresWait bounds a call to PostgreSQL, since the executor does nothing
// else meanwhile. It is above the 2 s that Kamailio waits for an answer from
// the same server, so a write that Kamailio waits for is not cut here. The
// executor makes a write that was cut again, which changes nothing twice.
const postgresWait = 5 * time.Second

// Postgres is the set database in the PostgreSQL at URL, g2.cfg's db_url.
// Once a call got no answer in time, those of the next postgresWait fail
// at once with its error, noAnswer.
type Postgres struct {
	URL      string
	noAnswer error
	at       time.Time
}

var _ Database = (*Postgres)(nil)

// Rows reads the rows of the rtpengine table.
func (p *Postgres) Rows(ctx context.Context) ([]Row, error) {
	var rows []Row
	err := p.exec(ctx, func(ctx context.Context, c *pgconn.PgConn) error {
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
func (p *Postgres) Put(ctx context.Context, row Row) error {
	disabled := 0
	if row.Disabled {
		disabled = 1
	}
	return p.exec(ctx, func(ctx context.Context, c *pgconn.PgConn) error {
		url, err := c.EscapeString(row.URL)
		if err != nil {
			return err
		}
		_, err = c.Exec(ctx, fmt.Sprintf("INSERT INTO rtpengine (setid, url, disabled) VALUES (%d, '%s', %d) "+
			"ON CONFLICT (setid, url) DO UPDATE SET disabled = EXCLUDED.disabled", row.SetID, url, disabled)).ReadAll()
		return err
	})
}

// Delete removes the row of row's set ID and URL, if there is one.
func (p *Postgres) Delete(ctx context.Context, row Row) error {
	return p.exec(ctx, func(ctx context.Context, c *pgconn.PgConn) error {
		url, err := c.EscapeString(row.URL)
		if err != nil {
			return err
		}
		_, err = c.Exec(ctx, fmt.Sprintf("DELETE FROM rtpengine WHERE setid = %d AND url = '%s'", row.SetID, url)).ReadAll()
		return err
	})
}

// exec runs f on a new connection, so a restarted server needs nothing.
func (p *Postgres) exec(ctx context.Context, f func(context.Context, *pgconn.PgConn) error) error {
	if p.noAnswer != nil && time.Since(p.at) < postgresWait {
		return p.noAnswer
	}
	ctx, cancel := context.WithTimeout(ctx, postgresWait)
	defer cancel()
	c, err := pgconn.Connect(ctx, p.URL)
	if err == nil {
		err = f(ctx, c)
		_ = c.Close(ctx)
	}
	p.noAnswer = nil
	if ctx.Err() != nil {
		p.noAnswer, p.at = err, time.Now()
	}
	return err
}
