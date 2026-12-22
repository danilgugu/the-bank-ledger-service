package ledger

import (
	"context"
	"errors"
	"math"
	"testing"
	"uuid"
)

func TestOnboardIsExactlyOnce(t *testing.T) {
	ledger := New(database)
	account := newUser(t, ledger)
	again, err := ledger.Onboard(context.Background(), account.OwnerUserID)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != account.ID || again.Balance != WelcomeBonus {
		t.Fatalf("second onboard: got %+v, want same account with %d", again, WelcomeBonus)
	}
	if *account.OverdraftLimit != DefaultOverdraftLimit || account.Currency != "USD" {
		t.Fatalf("unexpected account %+v", account)
	}
	assertInvariants(t)
}

func TestOnboardRequiresUserID(t *testing.T) {
	if _, err := New(database).Onboard(context.Background(), uuid.Nil()); !errors.Is(err, ErrMissingUserID) {
		t.Fatalf("err = %v, want %v", err, ErrMissingUserID)
	}
}

func TestTransfer(t *testing.T) {
	ctx := context.Background()
	ledger := New(database)
	alice, bob := newUser(t, ledger), newUser(t, ledger)

	entry, err := ledger.Transfer(ctx, uuid.New(), alice.ID, bob.ID, 25_00)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Kind != KindTransfer || len(entry.Postings) != 2 {
		t.Fatalf("entry %+v", entry)
	}
	if got := balance(t, ledger, alice.ID); got != WelcomeBonus-25_00 {
		t.Errorf("sender balance %d", got)
	}
	if got := balance(t, ledger, bob.ID); got != WelcomeBonus+25_00 {
		t.Errorf("recipient balance %d", got)
	}

	items, err := ledger.Activity(ctx, bob.ID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Kind != KindTransfer || items[0].Amount != 25_00 || items[1].Kind != KindIssuance {
		t.Fatalf("activity %+v", items)
	}
	older, err := ledger.Activity(ctx, bob.ID, items[0].PostingID, 10)
	if err != nil || len(older) != 1 || older[0].Kind != KindIssuance {
		t.Fatalf("second page %+v, %v", older, err)
	}
	assertInvariants(t)
}

func TestTransferRules(t *testing.T) {
	ctx := context.Background()
	ledger := New(database)
	alice, bob := newUser(t, ledger), newUser(t, ledger)
	mintID := queryID(t, "SELECT id FROM accounts WHERE kind = 'mint' AND currency = 'USD'")
	euroAccountID := queryID(t, `
		WITH euro AS (INSERT INTO currencies VALUES ('EUR', 'Euro', '€', 2) ON CONFLICT DO NOTHING)
		INSERT INTO accounts (kind, owner_user_id, currency, overdraft_limit)
		VALUES ('user', gen_random_uuid(), 'EUR', 0) RETURNING id`)

	testCases := []struct {
		name       string
		transferID uuid.UUID
		from, to   uuid.UUID
		amount     int64
		want       error
	}{
		{"missing transfer id", uuid.Nil(), alice.ID, bob.ID, 1, ErrMissingTransferID},
		{"zero amount", uuid.New(), alice.ID, bob.ID, 0, ErrInvalidAmount},
		{"negative amount", uuid.New(), alice.ID, bob.ID, -1, ErrInvalidAmount},
		{"to self", uuid.New(), alice.ID, alice.ID, 1, ErrSameAccount},
		{"different currency", uuid.New(), alice.ID, euroAccountID, 1, ErrCurrencyMismatch},
		{"from mint", uuid.New(), mintID, bob.ID, 1, ErrNotUserAccount},
		{"unknown account", uuid.New(), alice.ID, uuid.New(), 1, ErrAccountNotFound},
		{"beyond overdraft limit", uuid.New(), alice.ID, bob.ID, WelcomeBonus + DefaultOverdraftLimit + 1, ErrInsufficientFunds},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := ledger.Transfer(ctx, testCase.transferID, testCase.from, testCase.to, testCase.amount)
			if !errors.Is(err, testCase.want) {
				t.Fatalf("err = %v, want %v", err, testCase.want)
			}
		})
	}
	if got := balance(t, ledger, alice.ID); got != WelcomeBonus {
		t.Errorf("failed transfers changed the balance: %d", got)
	}
	if _, err := ledger.Transfer(ctx, uuid.New(), alice.ID, bob.ID, WelcomeBonus+DefaultOverdraftLimit); err != nil {
		t.Fatalf("transfer to exactly the limit: %v", err)
	}
	assertInvariants(t)
}

func TestLoweredLimitStillAcceptsIncoming(t *testing.T) {
	ctx := context.Background()
	ledger := New(database)
	alice, bob := newUser(t, ledger), newUser(t, ledger)
	if _, err := ledger.Transfer(ctx, uuid.New(), alice.ID, bob.ID, WelcomeBonus+400_00); err != nil {
		t.Fatal(err)
	}
	setOverdraftLimit(t, alice.ID, 100_00)
	t.Cleanup(func() { setOverdraftLimit(t, alice.ID, DefaultOverdraftLimit) })

	if _, err := ledger.Transfer(ctx, uuid.New(), alice.ID, bob.ID, 1); !errors.Is(err, ErrInsufficientFunds) {
		t.Fatalf("outgoing should be blocked, got %v", err)
	}
	if _, err := ledger.Transfer(ctx, uuid.New(), alice.ID, bob.ID, math.MaxInt64); !errors.Is(err, ErrInsufficientFunds) {
		t.Fatalf("a huge amount from a negative balance should be blocked, got %v", err)
	}
	if _, err := ledger.Transfer(ctx, uuid.New(), bob.ID, alice.ID, 50_00); err != nil {
		t.Fatalf("incoming should be accepted: %v", err)
	}
	if got := balance(t, ledger, alice.ID); got != -350_00 {
		t.Errorf("balance %d, want -35000", got)
	}
}

func TestIdempotency(t *testing.T) {
	ctx := context.Background()
	ledger := New(database)
	alice, bob := newUser(t, ledger), newUser(t, ledger)
	transferID := uuid.New()

	first, err := ledger.Transfer(ctx, transferID, alice.ID, bob.ID, 10_00)
	if err != nil {
		t.Fatal(err)
	}
	again, err := ledger.Transfer(ctx, transferID, alice.ID, bob.ID, 10_00)
	if err != nil || again.ID != first.ID {
		t.Fatalf("replay: %+v, %v (want entry %s)", again, err, first.ID)
	}
	if _, err := ledger.Transfer(ctx, transferID, alice.ID, bob.ID, 99_00); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("different payload: got %v", err)
	}
	if got := balance(t, ledger, alice.ID); got != WelcomeBonus-10_00 {
		t.Errorf("balance %d: replay posted twice", got)
	}
}

func TestEntriesAreImmutable(t *testing.T) {
	statements := []string{
		"UPDATE postings SET amount = amount + 1",
		"DELETE FROM entries",
		"TRUNCATE postings, entries",
	}
	for _, statement := range statements {
		if _, err := database.Exec(context.Background(), statement); err == nil {
			t.Errorf("%q must fail", statement)
		}
	}
}

func queryID(t *testing.T, query string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := database.QueryRow(context.Background(), query).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func setOverdraftLimit(t *testing.T, accountID uuid.UUID, limit int64) {
	t.Helper()
	if _, err := database.Exec(context.Background(), "UPDATE accounts SET overdraft_limit = $1 WHERE id = $2", limit, accountID); err != nil {
		t.Error(err)
	}
}
