package ledger

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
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
	ErrMissingIdempotencyKey  = errors.New("ledger: idempotency key is required")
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
	ID             string
	OwnerUserID    string
	Currency       string
	Balance        int64
	OverdraftLimit *int64
}

type Posting struct {
	AccountID string
	Amount    int64
}

type Entry struct {
	ID        string
	Kind      Kind
	CreatedAt time.Time
	Postings  []Posting
}

type ActivityItem struct {
	PostingID int64
	EntryID   string
	Kind      Kind
	Amount    int64
	Currency  string
	CreatedAt time.Time
}

type Ledger struct{ database *pgxpool.Pool }

func New(database *pgxpool.Pool) *Ledger { return &Ledger{database: database} }

func (ledger *Ledger) Onboard(ctx context.Context, userID string) (Account, error) {
	var accountID string
	err := pgx.BeginFunc(ctx, ledger.database, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, openUserAccountQuery, userID, welcomeCurrency, DefaultOverdraftLimit); err != nil {
			return err
		}
		var mintID string
		if err := tx.QueryRow(ctx, selectUserAndMintAccountIDsQuery, userID, welcomeCurrency).Scan(&accountID, &mintID); err != nil {
			return err
		}
		_, err := post(ctx, tx, "issuance:welcome:"+userID, KindIssuance, []Posting{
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

func (ledger *Ledger) Transfer(ctx context.Context, key, fromAccountID, toAccountID string, amount int64) (Entry, error) {
	if err := validateTransfer(key, fromAccountID, toAccountID, amount); err != nil {
		return Entry{}, err
	}
	var entry Entry
	err := pgx.BeginFunc(ctx, ledger.database, func(tx pgx.Tx) error {
		var err error
		entry, err = post(ctx, tx, key, KindTransfer, []Posting{
			{AccountID: fromAccountID, Amount: -amount},
			{AccountID: toAccountID, Amount: amount},
		})
		return err
	})
	return entry, err
}

func (ledger *Ledger) Account(ctx context.Context, id string) (Account, error) {
	if !isUUID(id) {
		return Account{}, ErrAccountNotFound
	}
	var account Account
	var ownerUserID *string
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

func (ledger *Ledger) Activity(ctx context.Context, accountID string, beforePostingID int64, limit int) ([]ActivityItem, error) {
	if !isUUID(accountID) {
		return nil, ErrAccountNotFound
	}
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

func validateTransfer(key, fromAccountID, toAccountID string, amount int64) error {
	switch {
	case key == "":
		return ErrMissingIdempotencyKey
	case amount <= 0:
		return ErrInvalidAmount
	case fromAccountID == toAccountID:
		return ErrSameAccount
	case !isUUID(fromAccountID) || !isUUID(toAccountID):
		return ErrAccountNotFound
	}
	return nil
}

func isUUID(value string) bool {
	var uuid pgtype.UUID
	return uuid.Scan(value) == nil
}
