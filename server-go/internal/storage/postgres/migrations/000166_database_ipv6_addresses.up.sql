-- Each public database's own IPv6 address, a /128 from the node's /64
-- (EXC-925). One address per project, never shared; a released address waits
-- in quarantine before it is reissued, as a released port does.
CREATE TABLE IF NOT EXISTS database_ipv6_addresses (
    project_id TEXT        PRIMARY KEY,
    address    INET        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT database_ipv6_addresses_one_host CHECK (family(address) = 6 AND masklen(address) = 128)
);

CREATE UNIQUE INDEX IF NOT EXISTS database_ipv6_addresses_address_key
    ON database_ipv6_addresses (address);

CREATE TABLE IF NOT EXISTS database_ipv6_quarantine (
    address             INET        PRIMARY KEY,
    released_at         TIMESTAMPTZ NOT NULL,
    released_project_id TEXT        NOT NULL,
    CONSTRAINT database_ipv6_quarantine_one_host CHECK (family(address) = 6 AND masklen(address) = 128)
);
