package wallet

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/BABAR-TAHSEEN55/daypay/internal/platform/apperr"
	"github.com/google/uuid"
)

// Settlement accounts names the system account that funds deposits: the money
// we hold at our bank, one account per currency

const SettlementAccount = "settlement"

// MaxAmount caps a single deposit, in minor units: a million dollars, or a
// million euros. It catches typos, and keeps sums far from overflowing.
const MaxAmount = 100_000_000

//ErrWallet Not Found

var ErrWalletNotFound = fmt.Errorf("wallet %w", apperr.ErrNotFound)

// Money is an amount in the smallest units in USD it's cents
//It's always an integer never a float and money does't ever travel without it's currency

type Money struct {
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
}

// Service is an isolated entity no http only business logic

type Service struct {
	store *Store
}

func NewService(store *Store) *Service {
	return &Service{store: store}
}

// Global level regex for 3 CAPITAL Letter currency match
var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

func (s *Service) CreateWallet(ctx context.Context, ownerId, Currency string) (Account, error) {
	var v apperr.ValidationError

	owner, err := uuid.Parse(ownerId)
	if err != nil || owner == uuid.Nil {
		v.Add("owner_id", "must be a UUID")
	}
	if !currencyCode.MatchString(Currency) {
		v.Add("currency", "must be a three-letter ISO 4217 code, like USD")
	}
	if err := v.Err(); err != nil {
		return Account{}, err
	}

	_, err = s.store.SystemAccount(ctx, SettlementAccount, Currency)
	if errors.Is(err, ErrAccountNotFound) {
		v.Add("currency", "unsupported currency")
		return Account{}, v.Err()
	}
	if err != nil {
		return Account{}, err
	}

	acc, err := s.store.CreateAccount(ctx, NewAccount{
		Kind:          KindWallet,
		OwnerID:       &owner,
		Name:          Currency + " wallet",
		Currency:      Currency,
		NormalBalance: Credit,
	})
	if errors.Is(err, ErrAccountExists) {
		return Account{}, fmt.Errorf("%w: owner already has a wallet in %s", apperr.ErrConflict, Currency)
	}
	if err != nil {
		return Account{}, err
	}
	return *acc, nil
}

func (s *Service) Wallet(ctx context.Context, id uuid.UUID) (Account, error) {
	acc, err := s.store.Account(ctx, id)

	if errors.Is(err, ErrAccountNotFound) || (err == nil && acc.Kind != KindWallet) {
		// System accounts are ours: to a client, they don't exist.
		return Account{}, ErrWalletNotFound
	}
	return acc, err

}

func (s *Service) Balance(ctx context.Context, id uuid.UUID) (*AccountBalance, error) {
	if _, err := s.Wallet(ctx, id); err != nil {
		return nil, err
	}
	return s.store.Balance(ctx, id)

}

func (s *Service) Deposit(ctx context.Context, walletId uuid.UUID, amount Money) (Transaction, error) {

	var v apperr.ValidationError

	// switch {
	//
	// case amount.Amount <= 0:
	// 	v.Add("amount", "must be a positive number of minor units, like 1050 for 10.50")
	// case amount.Amount > MaxAmount:
	// 	v.Add("amount", fmt.Sprintf("must be at most %d", MaxAmount))
	// }

	checkAmount(&v, amount.Amount)

	w, err := s.Wallet(ctx, walletId)
	if err != nil {
		return Transaction{}, err
	}
	// The client must say which currency it means for the amount for example 500 should also have a currency
	//name otherwise 500USD might go to 500 YEN account

	if amount.Currency != w.Currency {

		v.Add("currency", "must match the wallet's currency, "+w.Currency)
	}
	if err := v.Err(); err != nil {
		return Transaction{}, err
	}
	// Get the settlement account details before posting the transaction

	settlement, err := s.store.SystemAccount(ctx, SettlementAccount, amount.Currency)
	if err != nil {

		// %v, not %w: a missing settlement account is our bug, so the client
		// must get a 500, not a 404.
		return Transaction{}, fmt.Errorf("settlement account for %s: %v", w.Currency, err)
	}
	return s.store.PostTransaction(ctx, NewTransaction{
		Description: "deposit",
		Postings: []Posting{
			{AccountID: settlement.ID, Direction: Debit, Amount: amount.Amount, Currency: w.Currency},
			{AccountID: w.ID, Direction: Credit, Amount: amount.Amount, Currency: w.Currency},
		},
	})

}

type Transfer struct {
	TransactionID uuid.UUID `json:"transaction_id"`
	From          uuid.UUID `json:"from"`
	To            uuid.UUID `json:"to"`
	Amount        Money     `json:"amount"`
	CreatedAt     time.Time `json:"created_at"`
}

func checkAmount(v *apperr.ValidationError, amount int64) {

	switch {

	case amount <= 0:
		v.Add("amount", "must be a positive number of minor units, like 1050 for 10.50")
	case amount > MaxAmount:
		v.Add("amount", fmt.Sprintf("must be at most %d", MaxAmount))
	}
}
func (s *Service) Transfer(ctx context.Context, fromID, toID string, amount Money) (Transfer, error) {
	var v apperr.ValidationError
	checkAmount(&v, amount.Amount)

	from, err := s.walletField(ctx, &v, "from", fromID)
	if err != nil {
		return Transfer{}, err
	}
	to, err := s.walletField(ctx, &v, "to", toID)
	if err != nil {
		return Transfer{}, err
	}

	// Compare the wallets only when both exist.
	if from.ID != uuid.Nil && to.ID != uuid.Nil {
		switch {
		case from.ID == to.ID:
			v.Add("to", "must be a different wallet")
		case to.Currency != from.Currency:
			v.Add("to", "must be a "+from.Currency+" wallet, like from")
		case amount.Currency != from.Currency:
			v.Add("currency", "must match the wallets' currency, "+from.Currency)
		}
	}
	if err := v.Err(); err != nil {
		return Transfer{}, err
	}

	tx, err := s.store.transfer(ctx, from.ID, to.ID, amount.Amount, amount.Currency)
	if err != nil {
		return Transfer{}, err
	}
	return Transfer{
		TransactionID: tx.ID,
		From:          from.ID,
		To:            to.ID,
		Amount:        amount,
		CreatedAt:     tx.CreatedAt.Time,
	}, nil
}

func (s *Service) walletField(ctx context.Context, v *apperr.ValidationError, field, id string) (Account, error) {
	wid, err := uuid.Parse(id)
	if err != nil {
		v.Add(field, "must be a wallet ID")
		return Account{}, nil
	}
	w, err := s.Wallet(ctx, wid)
	if errors.Is(err, ErrWalletNotFound) {
		v.Add(field, "no such wallet")
		return Account{}, nil
	}
	return w, err
}

// Page sizes for listing entries.
const (
	DefaultPageSize = 20
	MaxPageSize     = 100
)

// EntryPage is one page of a wallet's entries, newest first. NextCursor
// fetches the page after it, and is empty on the last page.
type EntryPage struct {
	Entries    []Entries `json:"entries"`
	NextCursor string    `json:"next_cursor,omitempty"`
}

// Entries returns a page of a wallet's entries. An empty cursor starts at the
// newest entry.
func (s *Service) Entries(ctx context.Context, walletID uuid.UUID, cursor string, limit int) (EntryPage, error) {
	var v apperr.ValidationError
	if limit < 1 || limit > MaxPageSize {
		v.Add("limit", fmt.Sprintf("must be between 1 and %d", MaxPageSize))
	}
	before, err := decodeCursor(cursor)
	if err != nil {
		v.Add("cursor", "invalid cursor")
	}
	if err := v.Err(); err != nil {
		return EntryPage{}, err
	}
	if _, err := s.Wallet(ctx, walletID); err != nil {
		return EntryPage{}, err
	}

	// Fetch one entry more than the page holds. If it comes back, there's
	// another page, and we know without counting anything.
	entries, err := s.store.Entries(ctx, walletID, before, int64(limit+1))
	if err != nil {
		return EntryPage{}, err
	}
	page := EntryPage{Entries: entries}
	if len(entries) > limit {
		page.Entries = entries[:limit]
		page.NextCursor = encodeCursor(entries[limit-1].ID)
	}
	return page, nil
}

// A cursor is the ID of the last entry on the previous page, encoded so it's
// opaque: clients pass it back but never build one, so we can change what's
// inside without breaking them.
func encodeCursor(id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(id, 10)))
}

func decodeCursor(cursor string) (int64, error) {
	if cursor == "" {
		return 0, nil // the first page
	}
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(string(b), 10, 64)
}
