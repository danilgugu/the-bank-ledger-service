package ledger

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"uuid"
)

func TestIdempotencyUnderConcurrency(t *testing.T) {
	ctx := context.Background()
	ledger := New(database)
	alice, bob := newUser(t, ledger), newUser(t, ledger)
	transferID := uuid.New()

	var waitGroup sync.WaitGroup
	entryIDs := make([]uuid.UUID, 50)
	failures := make([]error, 50)
	for index := range 50 {
		waitGroup.Go(func() {
			entry, err := ledger.Transfer(ctx, transferID, alice.ID, bob.ID, 7_00)
			entryIDs[index], failures[index] = entry.ID, err
		})
	}
	waitGroup.Wait()
	for index := range 50 {
		if failures[index] != nil || entryIDs[index] != entryIDs[0] {
			t.Fatalf("call %d: entry %q err %v, want entry %q", index, entryIDs[index], failures[index], entryIDs[0])
		}
	}
	if got := balance(t, ledger, alice.ID); got != WelcomeBonus-7_00 {
		t.Errorf("balance %d: posted more than once", got)
	}
	assertInvariants(t)
}

func TestOnboardIsExactlyOnceUnderConcurrency(t *testing.T) {
	ledger := New(database)
	userID := uuid.New()

	var waitGroup sync.WaitGroup
	accounts := make([]Account, 50)
	failures := make([]error, 50)
	for index := range 50 {
		waitGroup.Go(func() {
			accounts[index], failures[index] = ledger.Onboard(context.Background(), userID)
		})
	}
	waitGroup.Wait()
	for index := range 50 {
		if failures[index] != nil || accounts[index].ID != accounts[0].ID || accounts[index].Balance != WelcomeBonus {
			t.Fatalf("call %d: account %+v err %v", index, accounts[index], failures[index])
		}
	}
	assertInvariants(t)
}

func TestConcurrentDebitsRespectLimit(t *testing.T) {
	ctx := context.Background()
	ledger := New(database)
	alice, bob := newUser(t, ledger), newUser(t, ledger)

	var accepted, refused atomic.Int64
	var waitGroup sync.WaitGroup
	failures := make(chan error, 200)
	for range 200 {
		waitGroup.Go(func() {
			_, err := ledger.Transfer(ctx, uuid.New(), alice.ID, bob.ID, 10_00)
			switch {
			case err == nil:
				accepted.Add(1)
			case errors.Is(err, ErrInsufficientFunds):
				refused.Add(1)
			default:
				failures <- err
			}
		})
	}
	waitGroup.Wait()
	close(failures)
	for err := range failures {
		t.Errorf("unexpected error: %v", err)
	}
	if accepted.Load() != 150 || refused.Load() != 50 {
		t.Fatalf("accepted=%d refused=%d, want 150/50", accepted.Load(), refused.Load())
	}
	if got := balance(t, ledger, alice.ID); got != -DefaultOverdraftLimit {
		t.Errorf("balance %d, want %d", got, -DefaultOverdraftLimit)
	}
	assertInvariants(t)
}

func TestCrossfireNoDeadlocks(t *testing.T) {
	ctx := context.Background()
	ledger := New(database)
	users := []Account{newUser(t, ledger), newUser(t, ledger), newUser(t, ledger), newUser(t, ledger)}

	var waitGroup sync.WaitGroup
	failures := make(chan error, 400)
	for index := range 400 {
		from, to := users[index%4], users[(index+1+index/4)%4]
		if from.ID == to.ID {
			to = users[(index+2)%4]
		}
		waitGroup.Go(func() {
			_, err := ledger.Transfer(ctx, uuid.New(), from.ID, to.ID, 1_00)
			if err != nil && !errors.Is(err, ErrInsufficientFunds) {
				failures <- err
			}
		})
	}
	waitGroup.Wait()
	close(failures)
	for err := range failures {
		t.Errorf("unexpected error (deadlock?): %v", err)
	}
	var total int64
	for _, user := range users {
		total += balance(t, ledger, user.ID)
	}
	if total != 4*WelcomeBonus {
		t.Errorf("money among the 4 users changed: %d", total)
	}
	assertInvariants(t)
}
