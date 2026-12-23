package wallet

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/BABAR-TAHSEEN55/daypay/internal/platform/postgres"
	walletdb "github.com/BABAR-TAHSEEN55/daypay/internal/wallet/walletdb"
)

// Errors returned when a transaction is rejected before it touches the database.
var (
	ErrEmptyTransaction = errors.New("wallet: transaction has no postings")
	ErrInvalidPosting   = errors.New("wallet: invalid posting")
	ErrUnbalanced       = errors.New("wallet: debits and credits do not balance")
)

// Posting is one line of a transaction: money in or out of the wallet.
type Posting struct {
	AccountID uuid.UUID
	Amount    int64 // minor units (e.g. cents); must be > 0
	Direction Direction
	Currency  string
}

// NewTransaction is a transaction we want to record.
type NewTransaction struct {
	Postings    []Posting
	Description string
}

// Transaction is a posted journal entry, together with its entries.
type Transaction struct {
	walletdb.Transaction
	Entries []walletdb.Entry `json:"entries"`
}

// validate checks the postings are well formed and that, for every currency,
// total debits equal total credits (double-entry bookkeeping).
func (nt NewTransaction) validate() error {
	if len(nt.Postings) == 0 {
		return ErrEmptyTransaction
	}

	// net[currency] = debits - credits
	net := make(map[string]int64)
	for i, p := range nt.Postings {
		if p.Amount <= 0 {
			return fmt.Errorf("%w: posting %d amount must be positive", ErrInvalidPosting, i)
		}
		if !p.Direction.Valid() {
			return fmt.Errorf("%w: posting %d has invalid direction %q", ErrInvalidPosting, i, p.Direction)
		}
		if p.Currency == "" {
			return fmt.Errorf("%w: posting %d has no currency", ErrInvalidPosting, i)
		}
		if p.AccountID == uuid.Nil {
			return fmt.Errorf("%w: posting %d has no account", ErrInvalidPosting, i)
		}

		if p.Direction == Debit {
			net[p.Currency] += p.Amount
		} else {
			net[p.Currency] -= p.Amount
		}
	}

	for currency, n := range net {
		if n != 0 {
			return fmt.Errorf("%w: %s is off by %d", ErrUnbalanced, currency, n)
		}
	}
	return nil
}

// numeric converts minor-unit integer amounts into the pgtype the entries table uses.
func numeric(amount int64) pgtype.Numeric {
	return pgtype.Numeric{Int: big.NewInt(amount), Exp: 0, Valid: true}
}

// InitTX rusn fn insdie a db transaction, handling it queries bound to that
// Transaction. It commits when fn returns nil, and rolls back otherwise. if the
// transaction collided with another, all of it runs again, fn included

func (s *Store) inTx(ctx context.Context, fn func(q *walletdb.Queries) error) error {
	return postgres.Retry(ctx, func() error {
		return s.tryTx(ctx, fn)
	})
}

// TryTx makes one attempt to run fn insdie a db transaction
func (s *Store) tryTx(ctx context.Context, fn func(q *walletdb.Queries) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	// Rollback is a no-op once the transaction has committed, so deferring it
	// is safe and covers every early return and panic.
	defer tx.Rollback(ctx)

	if err := fn(s.q.WithTx(tx)); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// PostTransaction records a transaction and all of its entries atomically:
// either every entry is stored or none are.
func (s *Store) PostTransaction(ctx context.Context, nT NewTransaction) (Transaction, error) {
	var posted Transaction

	if err := nT.validate(); err != nil {
		return Transaction{}, err
	}

	err := s.inTx(ctx, func(q *walletdb.Queries) error {
		var err error
		posted, err = insertTransaction(ctx, q, nT)
		return err
	})
	if err != nil {
		return Transaction{}, err
	}
	return posted, nil
}

func insertTransaction(ctx context.Context, q *walletdb.Queries, nT NewTransaction) (Transaction, error) {

	journal, err := q.CreateTransaction(ctx, nT.Description)
	if err != nil {
		return Transaction{}, fmt.Errorf("insert transaction: %w", err)
	}
	posted := Transaction{Transaction: journal}

	for _, p := range nT.Postings {
		entry, err := q.CreateEntry(ctx, walletdb.CreateEntryParams{
			TransactionID: journal.ID,
			AccountID:     p.AccountID,
			Direction:     p.Direction,
			Amount:        numeric(p.Amount),
			Currency:      p.Currency,
		})
		if err != nil {
			return Transaction{}, fmt.Errorf("insert entry: %w", err)
		}
		posted.Entries = append(posted.Entries, entry)
	}
	return posted, nil
}
