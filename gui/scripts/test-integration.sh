#!/bin/sh
set -eu

export COMPOSE_FILE="${COMPOSE_FILE:-docker-compose.playwright.yml}"
compose() {
  docker compose --profile integration "$@"
}

trap 'compose down -v' EXIT
compose up -d --wait --wait-timeout 180
compose run --rm playwright npx playwright test --config=playwright.integration.config.ts
