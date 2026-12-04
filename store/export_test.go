package store

import "github.com/jackc/pgx/v5/pgxpool"

// Pool lets the external tests run raw SQL against their test schema.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }
