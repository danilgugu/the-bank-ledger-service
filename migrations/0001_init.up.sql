-- Ledger schema. Terms follow the-bank-docs/GLOSSARY.md; rules follow ADR-0004/0005.

CREATE TABLE currencies (
    code     text PRIMARY KEY CHECK (code ~ '^[A-Z][A-Z0-9]{2,9}$'),
    name     text NOT NULL,
    symbol   text NOT NULL,
    exponent smallint NOT NULL CHECK (exponent BETWEEN 0 AND 8)
);

INSERT INTO currencies (code, name, symbol, exponent) VALUES ('USD', 'US Dollar', '$', 2);

CREATE TABLE accounts (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    kind            text NOT NULL CHECK (kind IN ('user', 'mint')),
    owner_user_id   uuid,
    currency        text NOT NULL REFERENCES currencies (code),
    balance         bigint NOT NULL DEFAULT 0,
    -- NULL = no limit (Mint Accounts only). Checked on debit, not as a CHECK constraint:
    -- lowering a limit must never touch the balance or block incoming money.
    overdraft_limit bigint CHECK (overdraft_limit >= 0),
    created_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, currency), -- target of the postings composite FK
    CHECK ((kind = 'user') = (owner_user_id IS NOT NULL)),
    CHECK (kind = 'mint' OR overdraft_limit IS NOT NULL)
);

CREATE UNIQUE INDEX accounts_one_per_user_currency ON accounts (owner_user_id, currency) WHERE kind = 'user';
CREATE UNIQUE INDEX accounts_one_mint_per_currency ON accounts (currency) WHERE kind = 'mint';

INSERT INTO accounts (kind, currency) VALUES ('mint', 'USD');

CREATE TABLE entries (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    idempotency_key text NOT NULL UNIQUE,
    kind            text NOT NULL CHECK (kind IN ('issuance', 'transfer')),
    request_hash    bytea NOT NULL, -- detects a reused key with a different payload
    created_at      timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE postings (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entry_id   uuid NOT NULL REFERENCES entries (id),
    account_id uuid NOT NULL,
    currency   text NOT NULL,
    amount     bigint NOT NULL CHECK (amount <> 0),
    -- a Posting can never be in a different Currency than its Account
    FOREIGN KEY (account_id, currency) REFERENCES accounts (id, currency)
);

CREATE INDEX postings_account_activity ON postings (account_id, id);
CREATE INDEX postings_entry ON postings (entry_id);

-- Entries and Postings are immutable (corrections are new Entries).
CREATE FUNCTION forbid_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is immutable', TG_TABLE_NAME;
END $$;

CREATE TRIGGER entries_immutable BEFORE UPDATE OR DELETE ON entries
    FOR EACH ROW EXECUTE FUNCTION forbid_change();
CREATE TRIGGER postings_immutable BEFORE UPDATE OR DELETE ON postings
    FOR EACH ROW EXECUTE FUNCTION forbid_change();
CREATE TRIGGER entries_not_truncatable BEFORE TRUNCATE ON entries
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_change();
CREATE TRIGGER postings_not_truncatable BEFORE TRUNCATE ON postings
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_change();
