package wallet

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	walletdb "github.com/BABAR-TAHSEEN55/daypay/internal/wallet/walletdb"
)

// Posting is one line of a transaction: money in or out of the wallet

type Posting struct {
	Account   uuid.UUID
	Amount    int64
	Direction Direction
	Currency  string
}

// NewTransaction is a transaction we want to record

type NewTransaction struct {
	Postings    []Posting
	Description string
}

// Transaction is a posted journal entry, together with its entries

type Transaction struct {
	walletdb.Transaction
	Entries []walletdb.Entry `json:"entries"`
}

// inTx runs fn inside a db tranasaction.

func (s *Store) inTx(ctx context.Context, fn func(q *walletdb.Queries) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	// Rollback is a no-op once the trnsaction has committed,so deferring it
	defer tx.Rollback(ctx)

	if err := fn(s.q.WithTx(tx)); err != nil {
		return err
	}

}
