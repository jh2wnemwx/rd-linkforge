CREATE TABLE IF NOT EXISTS users (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email         text NOT NULL,
    password_hash text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);

-- Ann@x.com and ann@x.com are the same account.
CREATE UNIQUE INDEX IF NOT EXISTS users_email_key ON users (lower(email));

CREATE TABLE IF NOT EXISTS links (
    id         bigserial PRIMARY KEY,
    code       text NOT NULL UNIQUE, -- the key of every redirect
    target_url text NOT NULL,
    owner_id   text NOT NULL,        -- no foreign key: until the final project an owner is just a string
    expires_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- Serves the list of an owner, ordered by ID, one page at a time.
CREATE INDEX IF NOT EXISTS links_owner_id_id_idx ON links (owner_id, id);
