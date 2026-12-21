package ledger

const openUserAccountQuery = `
	INSERT INTO accounts (kind, owner_user_id, currency, overdraft_limit)
	VALUES ('user', $1, $2, $3)
	ON CONFLICT (owner_user_id, currency) WHERE kind = 'user' DO NOTHING`

const selectUserAndMintAccountIDsQuery = `
	SELECT
		(SELECT id FROM accounts WHERE kind = 'user' AND owner_user_id = $1 AND currency = $2),
		(SELECT id FROM accounts WHERE kind = 'mint' AND currency = $2)`

const selectAccountQuery = `
	SELECT id, owner_user_id, currency, balance, overdraft_limit
	FROM accounts WHERE id = $1`

const selectActivityQuery = `
	SELECT posting.id, posting.entry_id, entry.kind, posting.amount, posting.currency, entry.created_at
	FROM postings posting JOIN entries entry ON entry.id = posting.entry_id
	WHERE posting.account_id = $1 AND ($2 = 0 OR posting.id < $2)
	ORDER BY posting.id DESC
	LIMIT $3`

const claimIdempotencyKeyQuery = `
	INSERT INTO entries (idempotency_key, kind, request_hash) VALUES ($1, $2, $3)
	ON CONFLICT (idempotency_key) DO NOTHING
	RETURNING id, created_at`

const selectEntryByKeyQuery = `
	SELECT id, kind, created_at, request_hash FROM entries WHERE idempotency_key = $1`

const selectEntryPostingsQuery = `
	SELECT account_id, amount FROM postings WHERE entry_id = $1 ORDER BY id`

const lockAccountsQuery = `
	SELECT id, kind, currency, balance, overdraft_limit
	FROM accounts WHERE id = ANY($1) ORDER BY id FOR UPDATE`

const insertPostingQuery = `
	INSERT INTO postings (entry_id, account_id, currency, amount) VALUES ($1, $2, $3, $4)`

const addToBalanceQuery = `
	UPDATE accounts SET balance = balance + $2 WHERE id = $1`
