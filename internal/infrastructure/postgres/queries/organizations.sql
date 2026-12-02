-- name: InsertOrganization :exec
INSERT INTO organization (id, name, revision)
VALUES (@id, @name, @revision);

-- name: InsertMember :exec
INSERT INTO member (organization_id, principal_id, membership_id, state, authority_version, revision)
VALUES (@organization_id, @principal_id, @membership_id, @state, @authority_version, @revision);

-- name: InsertRole :exec
INSERT INTO role (organization_id, principal_id, kind, scope_id, role)
VALUES (@organization_id, @principal_id, @kind, @scope_id, @role);

-- name: InsertAudit :exec
INSERT INTO audit (organization_id, actor_principal, action, target_principal, operation_id)
VALUES (@organization_id, @actor_principal, @action, sqlc.narg('target_principal'), sqlc.narg('operation_id'));

-- name: ListOrganizations :many
SELECT o.id, o.name, o.revision, COALESCE(r.role, 'none')::text AS role
FROM member m
JOIN organization o ON o.id = m.organization_id
LEFT JOIN role r ON r.organization_id = m.organization_id AND r.principal_id = m.principal_id
    AND r.kind = 'organization' AND r.scope_id = m.organization_id
WHERE m.principal_id = @principal_id AND m.state = 'active'
ORDER BY o.name, o.id;
