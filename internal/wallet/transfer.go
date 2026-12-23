package wallet

import (
	"bytes"
	"context"
	"fmt"

	"github.com/BABAR-TAHSEEN55/daypay/internal/platform/apperr"
	walletdb "github.com/BABAR-TAHSEEN55/daypay/internal/wallet/walletdb"
	"github.com/google/uuid"
)

// ErrInsufficientFunds is returned when a transfer would take a wallet below
// zero. Clients geta 422, witht hecode ErrInsufficientFunds

var ErrInsufficientFunds = apperr.NewRule("insufficient_funds", "insufficient_funds")

func (s *Store) transfer(ctx context.Context, from, to uuid.UUID, amount int64, currency string) (Transaction, error) {
	var posted Transaction

	err := s.inTx(ctx, func(q *walletdb.Queries) error {

		// Lock both accounts until we commit. Another transfer that touches
		/// either one waits right here, so the balance belows stsy true.
		//Every transfer locks the lower ID First, so two transfers can never
		// never each hold the lock the otheone is waitn for
		first, second := from, to
		if bytes.Compare(from[:], to[:]) > 0 {
			first, second = to, from
		}

		for _, id := range []uuid.UUID{first, second} {

			if _, err := q.LockAccount(ctx, id); err != nil {
				return fmt.Errorf("lock account %s: %w", from, err)
			}
		}

		bal, err := q.GetAccountBalance(ctx, from)
		if err != nil {
			return fmt.Errorf("get balance %s: %w", from, err)
		}
		if bal.Balance < amount {
			return fmt.Errorf("wallet %s: %w", from, ErrInsufficientFunds)
		}

		posted, err = insertTransaction(ctx, q, NewTransaction{
			Description: "transfer",
			Postings: []Posting{
				{AccountID: from, Direction: Debit, Amount: amount, Currency: currency},
				{AccountID: to, Direction: Credit, Amount: amount, Currency: currency},
			},
		})
		return err
	})
	if err != nil {
		return Transaction{}, fmt.Errorf("transfer: %w", err)
	}
	return posted, nil
}
