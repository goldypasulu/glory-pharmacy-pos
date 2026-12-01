// Package replication membaca status langganan replikasi PostgreSQL di server mode replica.
package replication

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"glorypos/shared/api"
)

// Service membaca pg_stat_subscription.
type Service struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

// NewService membuat Service; now = nil berarti time.Now.
func NewService(pool *pgxpool.Pool, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{pool: pool, now: now}
}

// Status: baris pekerja utama langganan (relid NULL; pekerja sinkron tabel punya relid). Tanpa baris (pid NULL
// juga berarti pekerja tidak berjalan) = Active false.
func (s *Service) Status(ctx context.Context) (api.ReplicationStatus, error) {
	var sent *time.Time
	err := s.pool.QueryRow(ctx, `SELECT last_msg_send_time FROM pg_stat_subscription
	                             WHERE relid IS NULL AND pid IS NOT NULL ORDER BY last_msg_send_time DESC NULLS LAST LIMIT 1`).Scan(&sent)
	if errors.Is(err, pgx.ErrNoRows) {
		return api.ReplicationStatus{}, nil
	}
	if err != nil {
		return api.ReplicationStatus{}, fmt.Errorf("status langganan: %w", err)
	}
	out := api.ReplicationStatus{Active: true}
	if sent != nil {
		t := sent.UTC()
		lag := int64(s.now().Sub(t).Seconds())
		if lag < 0 {
			lag = 0
		}
		out.DataAsOf, out.LagSeconds = &t, &lag
	}
	return out, nil
}
