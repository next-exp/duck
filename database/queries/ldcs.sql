-- name: GetLDC :one
SELECT * FROM ldcs WHERE id = ?;

-- name: ListLDCs :many
SELECT * FROM ldcs ORDER BY name;

-- name: CreateLDC :execresult
INSERT INTO ldcs (
    name, hostname, ip, enabled, grpc_port, prometheus_port, restart_ssh_host
) VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: UpdateLDC :exec
UPDATE ldcs 
SET name = ?, hostname = ?, ip = ?, enabled = ?, 
    grpc_port = ?, prometheus_port = ?,
    restart_ssh_host = NULLIF(COALESCE(sqlc.narg(restart_ssh_host), restart_ssh_host), '')
WHERE id = ?;

-- name: DeleteLDC :exec
DELETE FROM ldcs WHERE id = ?;