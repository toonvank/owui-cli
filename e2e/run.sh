#!/usr/bin/env bash
# Runs the end-to-end tests against a throwaway Open WebUI container.
# Usage: e2e/run.sh [open-webui-release-tag]   (default: latest release)
set -euo pipefail
cd "$(dirname "$0")/.."

version="${1:-$(gh api repos/open-webui/open-webui/releases/latest --jq .tag_name)}"
image="ghcr.io/open-webui/open-webui:${version}-slim"
name="owui-e2e"
port="${OWUI_E2E_PORT:-18080}"
db_port="${OWUI_E2E_DB_PORT:-18432}"

export OWUI_E2E_URL="http://127.0.0.1:${port}"
export OWUI_E2E_PROVIDER_ADDR="127.0.0.1:${OWUI_E2E_PROVIDER_PORT:-18099}"
export OWUI_E2E_EMAIL="e2e@example.com"
export OWUI_E2E_PASSWORD="e2e-throwaway-password"
provider="http://${OWUI_E2E_PROVIDER_ADDR}/v1"

echo "Testing against Open WebUI ${version}"
trap 'docker rm -fv "$name" "$name-db" >/dev/null 2>&1 || true' EXIT

# The slim image has no built-in vector store.
docker run -d --name "$name-db" -p "127.0.0.1:${db_port}:5432" \
  -e POSTGRES_HOST_AUTH_METHOD=trust \
  pgvector/pgvector:pg17 >/dev/null

# Host networking lets the container reach the mock provider run by the test.
docker run -d --name "$name" --network host \
  -e HOST=127.0.0.1 \
  -e PORT="$port" \
  -e WEBUI_ADMIN_EMAIL="$OWUI_E2E_EMAIL" \
  -e WEBUI_ADMIN_PASSWORD="$OWUI_E2E_PASSWORD" \
  -e ENABLE_API_KEYS=true \
  -e ENABLE_OLLAMA_API=false \
  -e OPENAI_API_BASE_URL="$provider" \
  -e OPENAI_API_KEY=mock \
  -e RAG_EMBEDDING_ENGINE=openai \
  -e RAG_EMBEDDING_MODEL=mock-embedding \
  -e RAG_OPENAI_API_BASE_URL="$provider" \
  -e RAG_OPENAI_API_KEY=mock \
  -e VECTOR_DB=pgvector \
  -e PGVECTOR_DB_URL="postgresql://postgres@127.0.0.1:${db_port}/postgres" \
  -e OFFLINE_MODE=true \
  "$image" >/dev/null

for _ in $(seq 1 90); do
  if curl -fsS "$OWUI_E2E_URL/health" >/dev/null 2>&1 &&
    docker exec "$name-db" pg_isready -q -h 127.0.0.1; then
    ready=1
    break
  fi
  sleep 2
done

if [ -z "${ready:-}" ] || ! go test -tags e2e -count=1 -v ./e2e; then
  echo "--- Open WebUI ${version} log"
  docker logs --tail 200 "$name" 2>&1
  exit 1
fi
