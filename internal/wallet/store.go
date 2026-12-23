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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type (
	Account        = walletdb.Account
	AccountBalance = walletdb.AccountBalance
	Entries        = walletdb.Entry
	NewAccount     = walletdb.CreateAccountParams
	Direction      = walletdb.EntryDirection
	Kind           = walletdb.AccountKind
)

const (
	Debit      = walletdb.EntryDirectionDebit
	Credit     = walletdb.EntryDirectionCredit
	KindWallet = walletdb.AccountKindWallet
	KindSystem = walletdb.AccountKindSystem
)

// All the errors are present in here
// ErrAccountNotFound is returned when a resource is not found
// var ErrAccountNotFound = errors.New("Wallet: Account not found")

var ErrAccountNotFound = fmt.Errorf("account %w", apperr.ErrNotFound)
var ErrAccountExists = fmt.Errorf("%w account already exists", apperr.ErrConflict)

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

	if isUniqueViolation(err) {
		return &Account{}, ErrAccountExists
	}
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

// SystemAccount returns one of our account matching the currency if it exists transaction is carried out else it's denied

func (s *Store) SystemAccount(ctx context.Context, name, currency string) (Account, error) {
	acc, err := s.q.GetSystemAccount(ctx, walletdb.GetSystemAccountParams{Name: name, Currency: currency})
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrAccountNotFound
	}
	if err != nil {
		return Account{}, fmt.Errorf("get system account %s %s : %w", name, currency, err)
	}
	return acc, nil
}

func (s *Store) Account(ctx context.Context, id uuid.UUID) (Account, error) {
	acc, err := s.q.GetAccount(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrAccountNotFound
	}

	if err != nil {
		return Account{}, fmt.Errorf("get account %s: %w", id, err)
	}
	return acc, nil

}
func isUniqueViolation(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == "23505" // UniqueViolation error
}
