package wallet

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/BABAR-TAHSEEN55/daypay/internal/platform/apperr"
	walletdb "github.com/BABAR-TAHSEEN55/daypay/internal/wallet/walletdb"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type (
	Account        = walletdb.Account
	AccountBalance = walletdb.AccountBalance
	Entries        = walletdb.Entry
	NewAccount     = walletdb.CreateAccountParams
	Direction      = walletdb.EntryDirection
)

const (
	Debit  = walletdb.EntryDirectionDebit
	Credit = walletdb.EntryDirectionCredit
)

// All the errors are present in here
// ErrAccountNotFound is returned when a resource is not found
// var ErrAccountNotFound = errors.New("Wallet: Account not found")

var ErrAccountNotFound = fmt.Errorf("account %w", apperr.ErrNotFound)

// Store is the wallet's data acces layer, often called a repository. It wraps
// the sqlc queries, and owns the datatbase transactions
type Store struct {
	pool *pgxpool.Pool
	q    *walletdb.Queries
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{
		pool: pool,
		q:    walletdb.New(pool),
	}
}

// CreateAccount opens a new account. OwnerId is nil for systems Accounts
func (s *Store) CreateAccount(ctx context.Context, a NewAccount) (*Account, error) {
	acc, err := s.q.CreateAccount(ctx, a)
	if err != nil {
		return &Account{}, fmt.Errorf("create account: %w", err)
	}
	return &acc, nil
}

// GetAccount returns an account by its ID

func (s *Store) GetAccount(ctx context.Context, id uuid.UUID) (*Account, error) {
	acc, err := s.q.GetAccount(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return &Account{}, ErrAccountNotFound
	}
	if err != nil {
		return &Account{}, fmt.Errorf("get account: %w", err)
	}
	return &acc, nil
}

// Balance returns the balance of an account

func (s *Store) Balance(ctx context.Context, id uuid.UUID) (*AccountBalance, error) {
	bal, err := s.q.GetAccountBalance(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return &AccountBalance{}, ErrAccountNotFound
	}
	if err != nil {
		return &AccountBalance{}, fmt.Errorf("getbalance: %w", err)
	}
	return &bal, nil
}

// Entires  returns a page of an account's entries, newest first. Pass 0 as
// before for the first page, then the id of the last entry you received.

func (s *Store) Entries(ctx context.Context, id uuid.UUID, before int64, limit int64) ([]walletdb.Entry, error) {
	if before <= 0 {
		before = math.MaxInt64
	}
	entries, err := s.q.ListEntriesByAccount(ctx, walletdb.ListEntriesByAccountParams{
		AccountID: id,
		BeforeID:  before,
		PageSize:  int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("entries: %w", err)
	}
	return entries, nil
}
