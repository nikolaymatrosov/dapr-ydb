#!/usr/bin/env bash
# Демонстрация bindings.ydb: raw YQL через Dapr HTTP API — никакого SDK.
set -euo pipefail

DAPR_HTTP="http://localhost:${DAPR_HTTP_PORT:-3500}"
BINDING="ydb-sql" # metadata.name из components/ydb-binding.yaml

invoke() {
  local title="$1" payload="$2"
  echo "== ${title}"
  curl -sS -X POST "${DAPR_HTTP}/v1.0/bindings/${BINDING}" \
    -H 'Content-Type: application/json' \
    -d "${payload}"
  echo; echo
}

invoke "DDL: создаём таблицу (queryMode=scheme)" '{
  "operation": "exec",
  "metadata": {
    "sql": "CREATE TABLE IF NOT EXISTS blog_users (id Int64, name Utf8, created Timestamp, PRIMARY KEY (id))",
    "queryMode": "scheme"
  }
}'

invoke "exec: UPSERT с позиционными параметрами (?)" '{
  "operation": "exec",
  "metadata": {
    "sql": "UPSERT INTO blog_users (id, name, created) VALUES (?, ?, CurrentUtcTimestamp())",
    "params": "[1, \"alice\"]"
  }
}'

invoke "exec: UPSERT с именованными типизированными параметрами" '{
  "operation": "exec",
  "metadata": {
    "sql": "UPSERT INTO blog_users (id, name, created) VALUES ($id, $name, $created)",
    "params": "{\"$id\": {\"type\": \"Int64\", \"value\": 2}, \"$name\": {\"type\": \"Utf8\", \"value\": \"bob\"}, \"$created\": {\"type\": \"Timestamp\", \"value\": \"2026-07-06T12:00:00Z\"}}"
  }
}'

invoke "query: SELECT с позиционным параметром" '{
  "operation": "query",
  "metadata": {
    "sql": "SELECT id, name FROM blog_users WHERE id = ?",
    "params": "[1]"
  }
}'

invoke "query: SELECT с Timestamp-параметром (named+typed)" '{
  "operation": "query",
  "metadata": {
    "sql": "SELECT id, name FROM blog_users WHERE created >= $since ORDER BY id",
    "params": "{\"$since\": {\"type\": \"Timestamp\", \"value\": \"2026-01-01T00:00:00Z\"}}"
  }
}'
