package ledger

import (
	"context"
	"errors"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	WelcomeBonus          int64 = 1000_00
	DefaultOverdraftLimit int64 = 500_00
	welcomeCurrency             = "USD"
)

var (
	ErrInvalidAmount          = errors.New("ledger: amount must be positive")
	ErrSameAccount            = errors.New("ledger: cannot transfer to the same account")
	ErrCurrencyMismatch       = errors.New("ledger: postings do not balance per currency")
	ErrInsufficientFunds      = errors.New("ledger: overdraft limit exceeded")
	ErrIdempotencyConflict    = errors.New("ledger: idempotency key reused with a different request")
	ErrMissingTransferID      = errors.New("ledger: transfer id is required")
	ErrMissingUserID          = errors.New("ledger: user id is required")
	ErrAccountNotFound        = errors.New("ledger: account not found")
	ErrNotUserAccount         = errors.New("ledger: transfers are only between user accounts")
	ErrMintDebit              = errors.New("ledger: only issuances may debit a mint account")
	errTooFewDistinctAccounts = errors.New("ledger: an entry needs at least two distinct accounts")
)

type Kind string

const (
	KindIssuance Kind = "issuance"
	KindTransfer Kind = "transfer"
)

type Account struct {
	ID             uuid.UUID
	OwnerUserID    uuid.UUID
	Currency       string
	Balance        int64
	OverdraftLimit *int64
}

type Posting struct {
	AccountID uuid.UUID
	Amount    int64
}

type Entry struct {
	ID        uuid.UUID
	Kind      Kind
	CreatedAt time.Time
	Postings  []Posting
}

type ActivityItem struct {
	PostingID int64
	EntryID   uuid.UUID
	Kind      Kind
	Amount    int64
	Currency  string
	CreatedAt time.Time
}

type Ledger struct{ database *pgxpool.Pool }

func New(database *pgxpool.Pool) *Ledger { return &Ledger{database: database} }

func (ledger *Ledger) Onboard(ctx context.Context, userID uuid.UUID) (Account, error) {
	if userID == uuid.Nil() {
		return Account{}, ErrMissingUserID
	}
	var accountID uuid.UUID
	err := pgx.BeginFunc(ctx, ledger.database, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, openUserAccountQuery, userID, welcomeCurrency, DefaultOverdraftLimit); err != nil {
			return err
		}
		var mintID uuid.UUID
		if err := tx.QueryRow(ctx, selectUserAndMintAccountIDsQuery, userID, welcomeCurrency).Scan(&accountID, &mintID); err != nil {
			return err
		}
		_, err := post(ctx, tx, "issuance:welcome:"+userID.String(), KindIssuance, []Posting{
			{AccountID: mintID, Amount: -WelcomeBonus},
			{AccountID: accountID, Amount: WelcomeBonus},
		})
		return err
	})
	if err != nil {
		return Account{}, err
	}
	return ledger.Account(ctx, accountID)
}

func (ledger *Ledger) Transfer(ctx context.Context, transferID, fromAccountID, toAccountID uuid.UUID, amount int64) (Entry, error) {
	if err := validateTransfer(transferID, fromAccountID, toAccountID, amount); err != nil {
		return Entry{}, err
	}
	var entry Entry
	err := pgx.BeginFunc(ctx, ledger.database, func(tx pgx.Tx) error {
		var err error
		entry, err = post(ctx, tx, transferID.String(), KindTransfer, []Posting{
			{AccountID: fromAccountID, Amount: -amount},
			{AccountID: toAccountID, Amount: amount},
		})
		return err
	})
	return entry, err
}

func (ledger *Ledger) Account(ctx context.Context, id uuid.UUID) (Account, error) {
	var account Account
	var ownerUserID *uuid.UUID
	err := ledger.database.QueryRow(ctx, selectAccountQuery, id).
		Scan(&account.ID, &ownerUserID, &account.Currency, &account.Balance, &account.OverdraftLimit)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrAccountNotFound
	}
	if ownerUserID != nil {
		account.OwnerUserID = *ownerUserID
	}
	return account, err
}

func (ledger *Ledger) Activity(ctx context.Context, accountID uuid.UUID, beforePostingID int64, limit int) ([]ActivityItem, error) {
	rows, err := ledger.database.Query(ctx, selectActivityQuery, accountID, beforePostingID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ActivityItem, error) {
		var item ActivityItem
		err := row.Scan(&item.PostingID, &item.EntryID, &item.Kind, &item.Amount, &item.Currency, &item.CreatedAt)
		return item, err
	})
}

func validateTransfer(transferID, fromAccountID, toAccountID uuid.UUID, amount int64) error {
	switch {
	case transferID == uuid.Nil():
		return ErrMissingTransferID
	case amount <= 0:
		return ErrInvalidAmount
	case fromAccountID == toAccountID:
		return ErrSameAccount
	}
	return nil
}
