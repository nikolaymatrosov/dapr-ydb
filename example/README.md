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

В логе daprd появятся строки о регистрации pluggable-сокета и загрузке обоих
компонентов:

```text
pluggable component 'ydb' was successfully registered for 'dapr.proto.components.v1.StateStore'
pluggable component 'ydb' was successfully registered for 'dapr.proto.components.v1.OutputBinding'
Component loaded: ydb-state (state.ydb/v1)
Component loaded: ydb-sql (bindings.ydb/v1)
```

Warning'и про placement/scheduler — норма: акторы и jobs здесь не используются.

> **Порт 50001 занят?** Локальные сервисы (например, JetBrains IDE) любят
> диапазон 5000x на 127.0.0.1 — тогда gRPC-клиенты будут утыкаться в чужой
> сокет. Запустите daprd с другим портом (`--dapr-grpc-port 4001`) и передайте
> его примерам через окружение: `DAPR_GRPC_PORT=4001 go run .` /
> `DAPR_GRPC_PORT=4001 dotnet run`.

## Терминал 3 — примеры

**Go — основной сценарий state store (KV, ETag CAS, TTL):**

```bash
cd example/go && go run .
```

Ожидаемый вывод (etag'и и время — свои):

```text
1) get user:42 -> {"name":"Alice","visits":1} (etag <uuid-1>)
2) CAS с ETag <uuid-1> -> ok, новый etag <uuid-2>
3) CAS со старым ETag -> ошибка (ожидаемо): ... possible etag mismatch ...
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
`exec` отвечает пустым телом, а сводка (`Metadata.rows-Affected`,
`Metadata.duration`) приходит в HTTP-заголовках — посмотрите `curl -i`.
Скрипт идемпотентен: `IF NOT EXISTS` + `UPSERT`, можно запускать повторно.

## Уборка

```bash
make ydb-down          # остановить YDB
# компонент и daprd — Ctrl+C в их терминалах
```
