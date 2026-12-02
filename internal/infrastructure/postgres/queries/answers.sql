-- name: MemberOf :one
SELECT m.membership_id, m.state, m.authority_version, m.revision, COALESCE(r.role, 'none')::text AS role
FROM member m
LEFT JOIN role r ON r.organization_id = m.organization_id AND r.principal_id = m.principal_id
    AND r.kind = 'organization' AND r.scope_id = m.organization_id
WHERE m.organization_id = @organization_id AND m.principal_id = @principal_id;
