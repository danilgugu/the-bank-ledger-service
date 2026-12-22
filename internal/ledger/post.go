package ledger

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"uuid"

	"github.com/jackc/pgx/v5"
)

type lockedAccount struct {
	kind           string
	currency       string
	balance        int64
	overdraftLimit *int64
}

func post(ctx context.Context, tx pgx.Tx, key string, kind Kind, postings []Posting) (Entry, error) {
	accountIDs, err := distinctAccountIDs(postings)
	if err != nil {
		return Entry{}, err
	}
	hash := requestHash(kind, postings)
	entry, claimed, err := claim(ctx, tx, key, kind, hash)
	if err != nil || !claimed {
		return entry, err
	}
	entry.Postings = postings
	accounts, err := lock(ctx, tx, accountIDs)
	if err != nil {
		return Entry{}, err
	}
	if err := checkRules(kind, postings, accounts); err != nil {
		return Entry{}, err
	}
	return entry, write(ctx, tx, entry.ID, postings, accounts)
}

func distinctAccountIDs(postings []Posting) ([]uuid.UUID, error) {
	accountIDs := make([]uuid.UUID, len(postings))
	for index, posting := range postings {
		if posting.Amount == 0 {
			return nil, ErrInvalidAmount
		}
		accountIDs[index] = posting.AccountID
	}
	slices.SortFunc(accountIDs, uuid.UUID.Compare)
	if len(accountIDs) < 2 || len(slices.Compact(slices.Clone(accountIDs))) != len(accountIDs) {
		return nil, errTooFewDistinctAccounts
	}
	return accountIDs, nil
}

func claim(ctx context.Context, tx pgx.Tx, key string, kind Kind, hash []byte) (Entry, bool, error) {
	entry := Entry{Kind: kind}
	err := tx.QueryRow(ctx, claimIdempotencyKeyQuery, key, kind, hash).Scan(&entry.ID, &entry.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		entry, err = replay(ctx, tx, key, hash)
		return entry, false, err
	}
	return entry, err == nil, err
}

func replay(ctx context.Context, tx pgx.Tx, key string, hash []byte) (Entry, error) {
	var entry Entry
	var storedHash []byte
	err := tx.QueryRow(ctx, selectEntryByKeyQuery, key).Scan(&entry.ID, &entry.Kind, &entry.CreatedAt, &storedHash)
	if err != nil {
		return Entry{}, err
	}
	if string(storedHash) != string(hash) {
		return Entry{}, ErrIdempotencyConflict
	}
	rows, err := tx.Query(ctx, selectEntryPostingsQuery, entry.ID)
	if err != nil {
		return Entry{}, err
	}
	entry.Postings, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Posting])
	return entry, err
}

func lock(ctx context.Context, tx pgx.Tx, accountIDs []uuid.UUID) (map[uuid.UUID]lockedAccount, error) {
	rows, err := tx.Query(ctx, lockAccountsQuery, accountIDs)
	if err != nil {
		return nil, err
	}
	accounts := map[uuid.UUID]lockedAccount{}
	for rows.Next() {
		var id uuid.UUID
		var account lockedAccount
		if err := rows.Scan(&id, &account.kind, &account.currency, &account.balance, &account.overdraftLimit); err != nil {
			return nil, err
		}
		accounts[id] = account
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(accounts) != len(accountIDs) {
		return nil, ErrAccountNotFound
	}
	return accounts, nil
}

func checkRules(kind Kind, postings []Posting, accounts map[uuid.UUID]lockedAccount) error {
	sums := map[string]int64{}
	for _, posting := range postings {
		account := accounts[posting.AccountID]
		sums[account.currency] += posting.Amount
		if err := checkPosting(kind, posting, account); err != nil {
			return err
		}
	}
	for _, sum := range sums {
		if sum != 0 {
			return ErrCurrencyMismatch
		}
	}
	return nil
}

func checkPosting(kind Kind, posting Posting, account lockedAccount) error {
	isDebit := posting.Amount < 0
	switch {
	case kind == KindTransfer && account.kind != "user":
		return ErrNotUserAccount
	case account.kind == "mint" && isDebit && kind != KindIssuance:
		return ErrMintDebit
	case isDebit && account.overdraftLimit != nil && posting.Amount < -*account.overdraftLimit-account.balance:
		return ErrInsufficientFunds
	}
	return nil
}

func write(ctx context.Context, tx pgx.Tx, entryID uuid.UUID, postings []Posting, accounts map[uuid.UUID]lockedAccount) error {
	for _, posting := range postings {
		currency := accounts[posting.AccountID].currency
		if _, err := tx.Exec(ctx, insertPostingQuery, entryID, posting.AccountID, currency, posting.Amount); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, addToBalanceQuery, posting.AccountID, posting.Amount); err != nil {
			return err
		}
	}
	return nil
}

func requestHash(kind Kind, postings []Posting) []byte {
	parts := make([]string, len(postings))
	for index, posting := range postings {
		parts[index] = fmt.Sprintf("%s:%d", posting.AccountID, posting.Amount)
	}
	slices.Sort(parts)
	sum := sha256.Sum256([]byte(string(kind) + "|" + strings.Join(parts, ",")))
	return sum[:]
}
