-- Browser identities are distinct from integration keys. A user belongs to
-- exactly one existing client. No default accounts or passwords are seeded.
CREATE TABLE workspace_users (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    login text NOT NULL UNIQUE CHECK (login ~ '^[a-z0-9][a-z0-9._-]{2,63}$'),
    client_id uuid NOT NULL REFERENCES clients(id) ON DELETE CASCADE,
    role text NOT NULL CHECK (role IN ('admin','operator','member','viewer')),
    enabled boolean NOT NULL DEFAULT true,
    revision uuid NOT NULL DEFAULT gen_random_uuid(),
    salt bytea NOT NULL CHECK (octet_length(salt)=16),
    password_hash bytea NOT NULL CHECK (octet_length(password_hash)=32)
);
CREATE INDEX workspace_client ON workspace_users(client_id);
CREATE TABLE workspace_sessions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES workspace_users(id) ON DELETE CASCADE,
    token_hash bytea NOT NULL CHECK (octet_length(token_hash)=32),
    expires_at timestamptz NOT NULL DEFAULT now()+interval '8 hours'
);
CREATE UNIQUE INDEX workspace_session_token ON workspace_sessions(token_hash);
CREATE INDEX workspace_sessions_user ON workspace_sessions(user_id,expires_at DESC);
CREATE TABLE workspace_user_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    at timestamptz NOT NULL DEFAULT now(),
    actor_client uuid NOT NULL,
    actor_user uuid,
    target_user uuid NOT NULL,
    action text NOT NULL CHECK (action IN ('created','access','reset','password')),
    role text NOT NULL,
    enabled boolean NOT NULL
);

-- A suspension must also invalidate cookies if the client is later restored.
CREATE FUNCTION revoke_workspace_sessions() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM workspace_sessions s USING workspace_users u
    WHERE u.client_id=NEW.id AND s.user_id=u.id;
    RETURN NEW;
END;
$$;
CREATE TRIGGER suspend_workspace AFTER UPDATE OF disabled_at ON clients
    FOR EACH ROW WHEN (NEW.disabled_at IS NOT NULL)
    EXECUTE FUNCTION revoke_workspace_sessions();
