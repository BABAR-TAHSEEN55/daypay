package wallet_test

import (
	"errors"
	"os"

	"testing"

	"github.com/BABAR-TAHSEEN55/daypay/internal/platform/postgres"
	"github.com/BABAR-TAHSEEN55/daypay/internal/wallet"
	"github.com/google/uuid"
)

// newStore connects to the db in WALLET_TEST_DATABASE_URL. Without it the
// test is skipped, so go test ./... still passes on a machine without docker
func newStore(t *testing.T) *wallet.Store {

	t.Helper()

	dsn := os.Getenv("WALLET_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("WALLET_TEST_DATABASE_URL not set, skipping integration test")
	}
	pool, err := postgres.NewPool(t.Context(), dsn, 5)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	return wallet.NewStore(pool)
}

// Opening a fresh USD Account so that tests has different choices for their tests , so every test works on it's own data
func NewAccount(t *testing.T, s *wallet.Store, name string, side wallet.Direction) uuid.UUID {
	t.Helper()

	owner := uuid.New()
	acc, err := s.CreateAccount(t.Context(), wallet.NewAccount{
		Kind:          wallet.KindWallet,
		OwnerID:       &owner,
		Name:          name,
		Currency:      "USD",
		NormalBalance: side,
	})
	if err != nil {
		t.Fatalf("create account %s: %v ", name, err)
	}
	return acc.ID
}

func balance(t *testing.T, s *wallet.Store, id uuid.UUID) int64 {
	t.Helper()
	b, err := s.Balance(t.Context(), id)
	if err != nil {
		t.Fatalf("balance : %v", err)
	}
	return b.Balance
}

func TestPostTransactions(t *testing.T) {
	t.Parallel()

	s := newStore(t)
	bank := NewAccount(t, s, "Bank", wallet.Debit)
	alice := NewAccount(t, s, "Alice", wallet.Credit)

	tx, err := s.PostTransaction(t.Context(), wallet.NewTransaction{

		Description: "Alice depoists $500 in bank",
		Postings: []wallet.Posting{
			{AccountID: bank, Direction: wallet.Debit, Amount: 5000, Currency: "USD"},
			{AccountID: alice, Direction: wallet.Credit, Amount: 5000, Currency: "USD"},
		},
	})
	if err != nil {
		t.Fatalf("post transaction: %v", err)
	}
	if got := balance(t, s, bank); got != 5000 {
		t.Errorf("bank balance = %d, want 5000", got)
	}

	if got := balance(t, s, alice); got != 5000 {
		t.Errorf("alice balance = %d, want 5000", got)
	}
	entries, err := s.Entries(t.Context(), alice, 0, 10)
	if err != nil {
		t.Fatalf("entires: %v", err)
	}
	if len(entries) != 1 || entries[0].TransactionID != tx.ID {

		t.Errorf("alice has %d entries, want 1 in transaction %s", len(entries), tx.ID)
	}
}

// Making sure amounts don't vanish: unbalanced postings are rejected before they reach the DB

func TestPostTransactionRejectUnbalancesAmount(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	alice := NewAccount(t, s, "alice", wallet.Credit)
	bob := NewAccount(t, s, "bob", wallet.Credit)

	_, err := s.PostTransaction(t.Context(), wallet.NewTransaction{
		Description: "Alice pays bob $20",
		Postings: []wallet.Posting{
			{AccountID: alice, Direction: wallet.Debit, Amount: 2000, Currency: "USD"},
			{AccountID: bob, Direction: wallet.Credit, Amount: 1150, Currency: "USD"},
		},
	})
	if !errors.Is(err, wallet.ErrUnbalanced) {
		t.Fatalf("got error %v, want ErrUnbalanced", err)
	}

	// Nothing was written for either account.
	if got := balance(t, s, alice); got != 0 {
		t.Errorf("alice balance = %d, want 0", got)
	}
	if got := balance(t, s, bob); got != 0 {
		t.Errorf("bob balance = %d, want 0", got)
	}
}

func TestAccountNotFound(t *testing.T) {
	t.Parallel()
	s := newStore(t)

	_, err := s.Account(t.Context(), uuid.New())
	if !errors.Is(err, wallet.ErrAccountNotFound) {
		t.Fatalf("got error %v, want ErrAccountNotFound", err)
	}
}
