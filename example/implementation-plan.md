# Example (Go + C# + curl) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Рабочий end-to-end пример для части 3 поста: Go-приложение (state store: KV / ETag / TTL), C#-вставка (читает стейт, записанный Go), curl-сценарий для binding — всё проверено против реального YDB через реальный daprd.

**Architecture:** Три долгоживущих процесса — YDB (docker), pluggable-компонент `bin/daprd-ydb` (Unix-сокет), сайдкар `daprd` (HTTP 3500 / gRPC 50001). Приложения-примеры — короткоживущие клиенты сайдкара; про YDB они не знают. Go-пример — отдельный go-модуль (главный модуль не получает новых зависимостей — конституция проекта).

**Tech Stack:** Go 1.26 + `github.com/dapr/go-sdk`; .NET 8 + NuGet `Dapr.Client`; bash + curl; существующие манифесты `components/ydb.yaml` (`ydb-state`) и `components/ydb-binding.yaml` (`ydb-sql`).

**Замечания для исполнителя:**
- Все команды — из корня репозитория, если не сказано иное.
- `daprd` лежит в `$HOME/.dapr/bin/daprd` (установлен через `dapr init`), в PATH его нет.
- Долгоживущие процессы запускай в фоне с логами в файлы (`/tmp/dapr-ydb-example-*.log`); человеку в README предложим три терминала.
- daprd 1.18 пишет warning'и про недоступный placement/scheduler — это норма (акторы и jobs в примере не используются).
- Значения ETag — случайные UUID, таймстемпы плавают: в проверках сравнивай по подстрокам/структуре, не по точным значениям.

---

### Task 1: Поднять стенд (YDB → компонент → daprd)

**Files:** нет (только команды; артефактов не создаёт).

- [ ] **Step 1.1: Поднять YDB и дождаться готовности**

```bash
docker compose -f deploy/docker-compose.yml up -d --wait ydb
```

Expected: команда завершается с кодом 0 (`--wait` ждёт healthy/running). Если флаг `--wait` не поддержан старым compose — `make ydb-up && sleep 10`.

- [ ] **Step 1.2: Собрать и запустить компонент (фон)**

```bash
make build
mkdir -p /tmp/dapr-components-sockets
(DAPR_COMPONENTS_SOCKETS_FOLDER=/tmp/dapr-components-sockets \
 DAPR_COMPONENT_SOCKETS_FOLDER=/tmp/dapr-components-sockets \
 ./bin/daprd-ydb > /tmp/dapr-ydb-example-component.log 2>&1 &)
sleep 2 && ls /tmp/dapr-components-sockets/
```

Expected: в папке появился `ydb.sock`.

- [ ] **Step 1.3: Запустить daprd (фон) и дождаться healthz**

```bash
($HOME/.dapr/bin/daprd --app-id demo --resources-path ./components \
  --dapr-grpc-port 50001 --dapr-http-port 3500 \
  > /tmp/dapr-ydb-example-daprd.log 2>&1 &)
for i in $(seq 1 30); do
  code=$(curl -s -o /dev/null -w '%{http_code}' http://localhost:3500/v1.0/healthz || true)
  [ "$code" = "204" ] && break; sleep 1
done; echo "healthz=$code"
```

Expected: `healthz=204`.

- [ ] **Step 1.4: Убедиться, что оба компонента загружены**

```bash
grep -iE 'component loaded|pluggable' /tmp/dapr-ydb-example-daprd.log | head -20
```

Expected: строки о загрузке `ydb-state (state.ydb/v1)` и `ydb-sql (bindings.ydb/v1)`. Если компоненты не загрузились — читать лог целиком, чинить стенд до продолжения.

---

### Task 2: Go-пример (основной сценарий state store)

**Files:**
- Create: `example/go/go.mod`, `example/go/go.sum` (генерируются командами)
- Create: `example/go/main.go`

- [ ] **Step 2.1: Инициализировать модуль и зависимость**

```bash
mkdir -p example/go && cd example/go
go mod init github.com/nikolaymatrosov/dapr-ydb/example/go
go get github.com/dapr/go-sdk@latest
```

Expected: `go.mod` создан, в `require` появился `github.com/dapr/go-sdk`. Корневой `go build ./...` вложенный модуль не видит (Go исключает каталоги со своим `go.mod` автоматически) — главный модуль не трогаем.

- [ ] **Step 2.2: Написать `example/go/main.go`**

```go
// Демонстрация state.ydb через Dapr: обычный KV, optimistic concurrency
// (ETag) и TTL. Приложение не знает про YDB — только Dapr API на localhost.
package main

import (
	"context"
	"fmt"
	"log"
	"time"

	dapr "github.com/dapr/go-sdk/client"
)

const store = "ydb-state" // metadata.name из components/ydb.yaml

func main() {
	ctx := context.Background()

	cl, err := dapr.NewClient() // gRPC к сайдкару, порт из DAPR_GRPC_PORT (по умолчанию 50001)
	check(err)
	defer cl.Close()

	// 1. Обычный KV: пишем и читаем.
	check(cl.SaveState(ctx, store, "user:42", []byte(`{"name":"Alice","visits":1}`), nil))
	item, err := cl.GetState(ctx, store, "user:42", nil)
	check(err)
	fmt.Printf("1) get user:42 -> %s (etag %s)\n", item.Value, item.Etag)

	// 2. Compare-and-set: перезапись с актуальным ETag проходит...
	check(cl.SaveStateWithETag(ctx, store, "user:42", []byte(`{"name":"Alice","visits":2}`), item.Etag, nil))
	fresh, err := cl.GetState(ctx, store, "user:42", nil)
	check(err)
	fmt.Printf("2) CAS с ETag %s -> ok, новый etag %s\n", item.Etag, fresh.Etag)

	// 3. ...а со старым (уже неактуальным) — отклоняется.
	err = cl.SaveStateWithETag(ctx, store, "user:42", []byte(`{"name":"Mallory"}`), item.Etag, nil)
	fmt.Printf("3) CAS со старым ETag -> ошибка (ожидаемо): %v\n", err)

	// 4. TTL: ключ живёт 2 секунды, стор возвращает время истечения.
	check(cl.SaveState(ctx, store, "session:tmp", []byte(`"one-time"`),
		map[string]string{"ttlInSeconds": "2"}))
	tmp, err := cl.GetState(ctx, store, "session:tmp", nil)
	check(err)
	fmt.Printf("4) session:tmp истекает в %s\n", tmp.Metadata["ttlExpireTime"])

	time.Sleep(2500 * time.Millisecond)
	gone, err := cl.GetState(ctx, store, "session:tmp", nil)
	check(err)
	fmt.Printf("   через 2.5с value=%q — ключа больше нет\n", gone.Value)

	// 5. Убираем за собой и оставляем привет для C#-примера.
	check(cl.DeleteState(ctx, store, "user:42", nil))
	check(cl.SaveState(ctx, store, "shared:greeting",
		[]byte(`{"lang":"go","message":"Привет из Go!"}`), nil))
	fmt.Println("5) записан shared:greeting — теперь запустите пример на C#")
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
```

Примечание: если `SaveStateWithETag` или поле `StateItem.Metadata` отсутствуют в текущей версии go-sdk — API-имена сверить по `go doc github.com/dapr/go-sdk/client` и поправить вызовы, смысл сценария не менять.

- [ ] **Step 2.3: Компиляция**

```bash
cd example/go && go vet ./... && go build -o /dev/null .
```

Expected: без ошибок. `go mod tidy` при необходимости.

- [ ] **Step 2.4: Запуск против живого стенда**

```bash
cd example/go && go run .
```

Expected (по структуре, значения плавают):
- строка `1)` с `{"name":"Alice","visits":1}` и непустым etag;
- строка `2)` с новым etag, отличным от старого;
- строка `3)` с текстом ошибки, содержащим `etag mismatch` (gRPC code `Aborted`);
- строка `4)` с непустым `ttlExpireTime` (RFC3339), затем `value=""` после паузы;
- строка `5)` про `shared:greeting`.

Если падает подключением — проверить, жив ли daprd (Task 1). Если `3)` НЕ вернула ошибку — это баг сценария (CAS не сработал), разбираться, не коммитить.

- [ ] **Step 2.5: Commit**

```bash
git add example/go && git commit -m "feat(example): Go state-store walkthrough (KV, ETag CAS, TTL)"
```

---

### Task 3: C#-вставка (тот же стейт из другого языка)

**Files:**
- Create: `example/csharp/DaprYdbExample.csproj` (генерируется `dotnet new`)
- Create: `example/csharp/Program.cs`
- Create: `example/csharp/.gitignore`

- [ ] **Step 3.1: Создать проект и добавить Dapr.Client**

```bash
mkdir -p example/csharp && cd example/csharp
dotnet new console -n DaprYdbExample -o . --force
dotnet add package Dapr.Client
```

Expected: `DaprYdbExample.csproj` с `PackageReference Include="Dapr.Client"`.

- [ ] **Step 3.2: Написать `example/csharp/.gitignore`**

```gitignore
bin/
obj/
```

- [ ] **Step 3.3: Заменить `Program.cs`**

```csharp
// Тот же state store, что и в Go-примере, — но из C#.
// Приложение не знает ни про YDB, ни про язык, на котором написан компонент.
using Dapr.Client;

var client = new DaprClientBuilder().Build();

var greeting = await client.GetStateAsync<Greeting>("ydb-state", "shared:greeting");
if (greeting is null)
{
    Console.WriteLine("shared:greeting не найден — сначала запустите Go-пример.");
    return;
}
Console.WriteLine($"Прочитано из state store: [{greeting.Lang}] {greeting.Message}");

await client.SaveStateAsync("ydb-state", "shared:reply",
    new Greeting("csharp", "Привет из C#! Компонент тот же."));
Console.WriteLine("Записан shared:reply — тот же компонент, другой язык.");

record Greeting(string Lang, string Message);
```

(Сериализация — дефолт DaprClient, `JsonSerializerDefaults.Web`: camelCase при записи, case-insensitive при чтении — совместимо с `{"lang":...,"message":...}` из Go.)

- [ ] **Step 3.4: Сборка и запуск**

```bash
cd example/csharp && dotnet build --nologo -v q && dotnet run
```

Expected:
```
Прочитано из state store: [go] Привет из Go!
Записан shared:reply — тот же компонент, другой язык.
```

Если `greeting is null` — Go-пример не отработал (Task 2), вернуться туда.

- [ ] **Step 3.5: Проверить `shared:reply` через Dapr HTTP API (кросс-проверка curl'ом)**

```bash
curl -s http://localhost:3500/v1.0/state/ydb-state/shared:reply
```

Expected: JSON с `"lang":"csharp"`.

- [ ] **Step 3.6: Commit**

```bash
git add example/csharp && git commit -m "feat(example): C# snippet reading state written by Go"
```

---

### Task 4: curl-сценарий для binding (query/exec)

**Files:**
- Create: `example/binding.sh`

- [ ] **Step 4.1: Написать `example/binding.sh`**

```bash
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
```

- [ ] **Step 4.2: Сделать исполняемым и запустить**

```bash
chmod +x example/binding.sh && ./example/binding.sh
```

Expected:
- DDL и оба UPSERT — ответ без ошибок (метаданные `operation`/`duration`, count может быть `unknown` — это норма, YDB не отдаёт rows-affected);
- `SELECT ... WHERE id = ?` → `[{"id":1,"name":"alice"}]`;
- последний SELECT → `[{"id":1,"name":"alice"},{"id":2,"name":"bob"}]` (порядок по id).

Скрипт идемпотентен (`IF NOT EXISTS` + `UPSERT`) — повторный запуск даёт тот же результат. Если HTTP 500 с текстом про тип — сверить типы колонок и параметров (позиционный integer → `Int64`).

- [ ] **Step 4.3: Commit**

```bash
git add example/binding.sh && git commit -m "feat(example): binding.sh — query/exec over raw YQL via curl"
```

---

### Task 5: README + контрольный прогон с нуля

**Files:**
- Create: `example/README.md`

- [ ] **Step 5.1: Написать `example/README.md`**

```markdown
# Пример: Dapr + YDB, конец-в-конец

Три процесса: YDB (docker) → pluggable-компонент (`bin/daprd-ydb`) → сайдкар
`daprd`. Приложения-примеры говорят только с сайдкаром и ничего не знают про
YDB. Все команды — из корня репозитория.

## Что понадобится

- Go 1.26+, Docker, .NET SDK 8+
- Dapr CLI + `dapr init` (кладёт `daprd` в `~/.dapr/bin`)

## Терминал 1 — YDB и компонент

```bash
make ydb-up   # YDB в докере: grpc://localhost:2136/local
make run      # собирает и запускает компонент, создаёт /tmp/dapr-components-sockets/ydb.sock
```

## Терминал 2 — сайдкар

```bash
~/.dapr/bin/daprd --app-id demo --resources-path ./components \
  --dapr-grpc-port 50001 --dapr-http-port 3500
```

В логе daprd появятся строки о загрузке `ydb-state (state.ydb/v1)` и
`ydb-sql (bindings.ydb/v1)`. Warning'и про placement/scheduler — норма,
акторы и jobs здесь не используются.

## Терминал 3 — примеры

**Go — основной сценарий state store (KV, ETag CAS, TTL):**

```bash
cd example/go && go run .
```

Ожидаемый вывод (etag'и и время — свои):

```text
1) get user:42 -> {"name":"Alice","visits":1} (etag <uuid-1>)
2) CAS с ETag <uuid-1> -> ok, новый etag <uuid-2>
3) CAS со старым ETag -> ошибка (ожидаемо): ... etag mismatch ...
4) session:tmp истекает в <RFC3339>
   через 2.5с value="" — ключа больше нет
5) записан shared:greeting — теперь запустите пример на C#
```

**C# — тот же стейт из другого языка:**

```bash
cd example/csharp && dotnet run
```

```text
Прочитано из state store: [go] Привет из Go!
Записан shared:reply — тот же компонент, другой язык.
```

**Binding — raw YQL через curl (SDK не нужен):**

```bash
./example/binding.sh
```

DDL → два UPSERT (позиционные и named+typed параметры) → два SELECT;
последний возвращает `[{"id":1,"name":"alice"},{"id":2,"name":"bob"}]`.

## Уборка

```bash
make ydb-down          # остановить YDB
# компонент и daprd — Ctrl+C в их терминалах
```
```

- [ ] **Step 5.2: Контрольный прогон с чистого листа строго по README**

Снести стенд полностью и пройти README как читатель:

```bash
pkill -f 'bin/daprd-ydb' || true; pkill -f 'daprd --app-id demo' || true
make ydb-down
rm -f /tmp/dapr-components-sockets/ydb.sock
# дальше — в точности команды из README (стенд, go run, dotnet run, binding.sh)
```

Expected: свежий YDB (пустой!), все три артефакта отрабатывают с выводами из README. Это подтверждает, что README не опирается на скрытое состояние. Расхождения вывода — править README (или код), потом повторить прогон.

- [ ] **Step 5.3: Сохранить реальные выводы для поста**

Собрать фактический консольный вывод контрольного прогона (Go, C#, binding.sh + строки лога daprd про загрузку компонентов) в `example/outputs.md` с подписями «что это» — сырьё для части 3 поста.

- [ ] **Step 5.4: Commit**

```bash
git add example/README.md example/outputs.md
git commit -m "docs(example): runnable walkthrough README + captured real outputs"
```

---

### Task 6: Закрыть чек-лист и погасить стенд

**Files:**
- Modify: `example/post-plan.md` (секция «Статус артефактов»)

- [ ] **Step 6.1: Обновить чек-боксы в `example/post-plan.md`**

В секции «Статус артефактов» отметить `[x]` пункты go / csharp / binding.sh / README; черновик поста оставить `[ ]`.

- [ ] **Step 6.2: Погасить стенд**

```bash
pkill -f 'bin/daprd-ydb' || true; pkill -f 'daprd --app-id demo' || true
make ydb-down
```

- [ ] **Step 6.3: Финальный commit**

```bash
git add example/post-plan.md example/implementation-plan.md
git commit -m "docs(example): mark example artifacts done in post plan"
```
