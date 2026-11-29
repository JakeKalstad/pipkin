#!/usr/bin/env bash
# Local Langfuse stack using the same pinned release and overlay as README.md.
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
case "${1:-up}" in
  up|ps|logs|down) action="${1:-up}" ;;
  *) printf 'Usage: %s [up|ps|logs|down]\n' "$0" >&2; exit 2 ;;
esac
command -v docker >/dev/null || { echo 'Docker with Compose 2.30+ is required.' >&2; exit 1; }
upstream=deploy/langfuse.upstream.yaml
if [[ "$action" == up ]]; then
  if [[ ! -e "$upstream" ]]; then
    temp=$(mktemp deploy/.langfuse-upstream.XXXXXX)
    trap 'rm -f -- "$temp"' EXIT
    curl -fsSLo "$temp" https://raw.githubusercontent.com/langfuse/langfuse/v4.85.0/docker-compose.yml
    # Keep an existing file intact, including when two setup processes race.
    ln "$temp" "$upstream"
    rm -f -- "$temp"
    trap - EXIT
  fi
  if [[ ! -e .env.langfuse ]]; then
    (
      umask 077
      temp=$(mktemp .env.langfuse.XXXXXX)
      trap 'rm -f -- "$temp"' EXIT
      postgres=$(openssl rand -hex 24)
      minio=$(openssl rand -hex 24)
      cat > "$temp" <<ENV
LANGFUSE_IMAGE_TAG=4.85.0
NEXTAUTH_URL=http://localhost:3000
NEXTAUTH_SECRET=$(openssl rand -hex 32)
SALT=$(openssl rand -hex 32)
ENCRYPTION_KEY=$(openssl rand -hex 32)
POSTGRES_PASSWORD=$postgres
DATABASE_URL=postgresql://postgres:$postgres@postgres:5432/postgres
CLICKHOUSE_PASSWORD=$(openssl rand -hex 24)
REDIS_AUTH=$(openssl rand -hex 24)
MINIO_ROOT_PASSWORD=$minio
LANGFUSE_S3_EVENT_UPLOAD_SECRET_ACCESS_KEY=$minio
LANGFUSE_S3_MEDIA_UPLOAD_SECRET_ACCESS_KEY=$minio
LANGFUSE_S3_BATCH_EXPORT_SECRET_ACCESS_KEY=$minio
ENV
      ln "$temp" .env.langfuse
    )
  fi
fi
if [[ ! -f "$upstream" || ! -f .env.langfuse ]]; then
  echo 'Run this script with up first.' >&2; exit 1
fi
# Dedicated Compose project: keep this observability-only stack separate from
# the README's optional combined Pipkin/vLLM/Langfuse stack.
compose=(docker compose -p pipkin-quickstart-langfuse --env-file .env.langfuse
  -f compose.yaml -f "$upstream" -f compose.langfuse.yaml)
case "$action" in
  up) "${compose[@]}" up -d langfuse-web langfuse-worker
      echo 'Open http://localhost:3000 once Langfuse is ready; create a project and API keys.' ;;
  ps) "${compose[@]}" ps ;;
  logs) "${compose[@]}" logs -f langfuse-web langfuse-worker ;;
  down) "${compose[@]}" down ;; # deliberately preserve volumes
esac
