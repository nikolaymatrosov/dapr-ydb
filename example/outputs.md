# Реальные выводы контрольного прогона (сырьё для части 3 поста)

Прогон 06.07.2026 с чистого листа: свежий контейнер YDB (пустая база),
`bin/daprd-ydb` из `make build`, daprd 1.18.1 (`--dapr-grpc-port 4001` —
см. примечание про занятые порты в [README.md](README.md)), go-sdk v1.15.0,
Dapr.Client 1.18.4, .NET 8. Все выводы скопированы как есть.

## 1. daprd обнаруживает pluggable-компонент

Лог daprd при старте — один Unix-сокет, два зарегистрированных компонента
(это ключевой кадр для рассказа про pluggable components):

```text
pluggable component 'ydb' was successfully registered for 'dapr.proto.components.v1.OutputBinding'
pluggable component 'ydb' was successfully registered for 'dapr.proto.components.v1.StateStore'
Component loaded: ydb-sql (bindings.ydb/v1)
Component loaded: ydb-state (state.ydb/v1)
```

## 2. Go-пример (`example/go`, `go run .`)

```text
dapr client initializing for: 127.0.0.1:4001
1) get user:42 -> {"name":"Alice","visits":1} (etag 657fba1e-22a3-44ac-a333-ad9b6f65e21a)
2) CAS с ETag 657fba1e-22a3-44ac-a333-ad9b6f65e21a -> ok, новый etag 60a8d286-317d-4be2-91b4-eed7fa245907
3) CAS со старым ETag -> ошибка (ожидаемо): error saving state: rpc error: code = Internal desc = failed saving state in state store ydb-state: rpc error: code = Unknown desc = possible etag mismatch. error from state store
4) session:tmp истекает в 2026-07-06T05:25:42Z
   через 2.5с value="" — ключа больше нет
5) записан shared:greeting — теперь запустите пример на C#
```

Заметка для поста (часть 2, честная деталь): сам стор возвращает типизированный
`ETagMismatch` (это гоняет conformance suite), но pluggable-мост daprd
транслирует ошибку как `Unknown`/`Internal` с текстом `possible etag mismatch` —
у in-tree компонентов клиент увидел бы код `Aborted`. Семантика CAS при этом
полная: запись отклонена, данные не изменились.

## 3. C#-вставка (`example/csharp`, `dotnet run`)

```text
Прочитано из state store: [go] Привет из Go!
Записан shared:reply — тот же компонент, другой язык.
```

Кросс-проверка ключа, записанного C#, через HTTP API (третий способ доступа к
тому же стору — уже без всяких SDK):

```bash
$ curl -s http://localhost:3500/v1.0/state/ydb-state/shared:reply
{"lang":"csharp","message":"Привет из C#! ..."}
```

(unicode-эскейпы — сериализация System.Text.Json, JSON валиден.)

## 4. Binding (`example/binding.sh`)

```text
== DDL: создаём таблицу (queryMode=scheme)


== exec: UPSERT с позиционными параметрами (?)


== exec: UPSERT с именованными типизированными параметрами


== query: SELECT с позиционным параметром
[{"id":1,"name":"alice"}]

== query: SELECT с Timestamp-параметром (named+typed)
[{"id":1,"name":"alice"},{"id":2,"name":"bob"}]
```

`exec` отвечает пустым телом — сводка приходит HTTP-заголовками (снято
`curl -i` с того же UPSERT):

```text
HTTP/1.1 200 OK
Metadata.duration: 5.203625ms
Metadata.operation: exec
Metadata.rows-Affected: 1
Metadata.sql: UPSERT INTO blog_users (id, name, created) VALUES (?, ?, CurrentUtcTimestamp())
```

Скрипт идемпотентен (`IF NOT EXISTS` + `UPSERT`): повторный запуск даёт тот же
результат.
