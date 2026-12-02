-- name: GetGDC :one
SELECT * FROM gdcs WHERE id = ?;

-- name: ListGDCs :many
SELECT * FROM gdcs ORDER BY name;

-- name: CreateGDC :execresult
INSERT INTO gdcs (
    name, hostname, ip, port, datapath, enabled, 
    writeOutput, decode, grpc_port, prometheus_port, restart_ssh_host
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: UpdateGDC :exec
UPDATE gdcs 
SET name = ?, hostname = ?, ip = ?, port = ?, 
    datapath = ?, enabled = ?, writeOutput = ?, 
    decode = ?, grpc_port = ?, prometheus_port = ?,
    restart_ssh_host = NULLIF(COALESCE(sqlc.narg(restart_ssh_host), restart_ssh_host), '')
WHERE id = ?;

-- name: DeleteGDC :exec
DELETE FROM gdcs WHERE id = ?;