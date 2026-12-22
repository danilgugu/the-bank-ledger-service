package ledger

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/danilgugu/the-bank-ledger-service/migrations"
)

var database *pgxpool.Pool

func TestMain(m *testing.M) {
	ctx := context.Background()
	container, err := postgres.Run(ctx, "postgres:17-alpine", postgres.BasicWaitStrategies())
	if err != nil {
		fmt.Println("start postgres:", err)
		os.Exit(1)
	}
	database = connect(ctx, container.MustConnectionString(ctx, "sslmode=disable"))
	migrate(ctx)
	code := m.Run()
	database.Close()
	_ = testcontainers.TerminateContainer(container)
	os.Exit(code)
}

func connect(ctx context.Context, connectionString string) *pgxpool.Pool {
	config, err := pgxpool.ParseConfig(connectionString)
	if err != nil {
		panic(err)
	}
	config.MaxConns = 64
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		panic(err)
	}
	return pool
}

func migrate(ctx context.Context) {
	files, _ := fs.Glob(migrations.FS, "*.up.sql")
	for _, file := range files {
		script, _ := fs.ReadFile(migrations.FS, file)
		if _, err := database.Exec(ctx, string(script)); err != nil {
			panic(fmt.Sprintf("%s: %v", file, err))
		}
	}
}

func newUser(t *testing.T, ledger *Ledger) Account {
	t.Helper()
	var userID string
	if err := database.QueryRow(context.Background(), "SELECT gen_random_uuid()").Scan(&userID); err != nil {
		t.Fatal(err)
	}
	account, err := ledger.Onboard(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	return account
}

func balance(t *testing.T, ledger *Ledger, accountID string) int64 {
	t.Helper()
	account, err := ledger.Account(context.Background(), accountID)
	if err != nil {
		t.Fatal(err)
	}
	return account.Balance
}

func assertInvariants(t *testing.T) {
	t.Helper()
	checks := map[string]string{
		"balances sum to zero per currency": `
			SELECT count(*) FROM (SELECT currency FROM accounts GROUP BY currency HAVING sum(balance) <> 0) unbalanced`,
		"each balance equals its postings": `
			SELECT count(*) FROM accounts account
			WHERE account.balance <> COALESCE((SELECT sum(amount) FROM postings WHERE account_id = account.id), 0)`,
		"each entry sums to zero per currency": `
			SELECT count(*) FROM (SELECT 1 FROM postings GROUP BY entry_id, currency HAVING sum(amount) <> 0) unbalanced`,
		"no user account beyond its overdraft limit after debits": `
			SELECT count(*) FROM accounts WHERE kind = 'user' AND balance < -overdraft_limit`,
	}
	for name, query := range checks {
		var violations int
		if err := database.QueryRow(context.Background(), query).Scan(&violations); err != nil {
			t.Fatal(err)
		}
		if violations != 0 {
			t.Errorf("invariant violated: %s (%d rows)", name, violations)
		}
	}
}
