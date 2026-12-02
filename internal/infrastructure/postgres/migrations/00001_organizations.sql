-- Organizations, their members, the roles they hold and the audit of changes, as the design's
-- section 08 gives them. Every key of a table that belongs to an organization starts with it.
-- +goose Up
CREATE TABLE organization (
    id       text PRIMARY KEY,
    name     text NOT NULL,
    revision bigint NOT NULL CHECK (revision >= 1)
);

-- A member's row stays after a removal, its identifier never changes, and its authority version
-- only rises.
CREATE TABLE member (
    organization_id   text NOT NULL REFERENCES organization (id),
    principal_id      text NOT NULL,
    membership_id     text NOT NULL UNIQUE,
    state             text NOT NULL CHECK (state IN ('active', 'removed')),
    authority_version bigint NOT NULL CHECK (authority_version >= 1),
    revision          bigint NOT NULL CHECK (revision >= 1),
    PRIMARY KEY (organization_id, principal_id)
);

-- Listing a principal's organizations starts from the principal.
CREATE INDEX member_principal ON member (principal_id) WHERE state = 'active';

-- At most one role for a member and a scope. Owner is held on the organization alone (ADR 0055).
CREATE TABLE role (
    organization_id text NOT NULL,
    principal_id    text NOT NULL,
    kind            text NOT NULL CHECK (kind IN ('organization', 'project', 'site')),
    scope_id        text NOT NULL,
    role            text NOT NULL CHECK (role IN ('viewer', 'editor', 'publisher', 'admin', 'owner')),
    PRIMARY KEY (organization_id, principal_id, kind, scope_id),
    FOREIGN KEY (organization_id, principal_id) REFERENCES member (organization_id, principal_id),
    CHECK (kind <> 'organization' OR scope_id = organization_id),
    CHECK (role <> 'owner' OR kind = 'organization')
);

-- Who did what, to whom, and under which operation, written in the transaction of the change.
CREATE TABLE audit (
    organization_id  text NOT NULL REFERENCES organization (id),
    id               bigint GENERATED ALWAYS AS IDENTITY,
    recorded_at      timestamptz NOT NULL DEFAULT now(),
    actor_principal  text NOT NULL,
    action           text NOT NULL,
    target_principal text,
    operation_id     text,
    PRIMARY KEY (organization_id, id)
);

-- +goose Down
DROP TABLE audit;
DROP TABLE role;
DROP TABLE member;
DROP TABLE organization;
