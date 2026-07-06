# Dapr + YDB: подключаем свою базу к Dapr без форка рантайма

Dapr обещает красивую вещь: код приложения не знает, где лежит его стейт.
Сегодня это Redis, завтра Postgres, послезавтра что-то облачное — меняется
только YAML-манифест, бизнес-логика не трогается. Обещание честное, но с
одной оговоркой: ваша база должна быть в списке поддерживаемых компонентов.

У меня она в списке не значилась. Мне хотелось, чтобы Dapr умел [YDB](https://ydb.tech) —
распределённую SQL-базу с строгой консистентностью, которая к тому же есть в
Яндекс.Облаке в serverless-варианте. Ещё недавно ответ был бы «форкай
components-contrib, делай PR и жди релиза». Сейчас есть путь лучше —
pluggable components: свой компонент как отдельный процесс, без единой
строчки в кодовой базе Dapr.

В этом посте три части: что такое Dapr и почему он устроен именно так; как
устроен [dapr-ydb](https://github.com/nikolaymatrosov/dapr-ydb) — state store и
output binding для YDB в одном бинаре; и живой пример — одно и то же
хранилище из Go, C# и curl.

## Часть 1. Что такое Dapr

### Проблема

Возьмите типичную микросервисную систему и посмотрите, из чего состоит код
каждого сервиса. Бизнес-логики там процентов тридцать. Остальное —
инфраструктурная обвязка: клиент к базе, клиент к брокеру, ретраи, таймауты,
секреты, service discovery, healthcheck'и. Теперь умножьте это на число
языков в компании: у Go-команды своя обвязка, у .NET-команды своя, у
Python-команды третья. Одни и те же грабли собираются в каждом стеке заново.

Хуже того: SDK конкретной базы протекает в бизнес-код. Решили переехать с
одной базы на другую — переписываете все сервисы, которые её трогали.

### История

[Dapr](https://dapr.io) (Distributed Application Runtime) — попытка Microsoft
вынести эту обвязку из приложения. Проект анонсировали
[16 октября 2019](https://opensource.microsoft.com/blog/2019/10/16/announcing-dapr-open-source-project-build-microservice-applications/)
как альфу; [17 февраля 2021](https://blog.dapr.io/posts/2021/02/17/announcing-dapr-v1.0/)
вышла продакшен-готовая 1.0; в ноябре 2021 проект передали в CNCF, а
[30 октября 2024 Dapr «выпустился»](https://www.cncf.io/announcements/2024/11/12/cloud-native-computing-foundation-announces-dapr-graduation/) —
получил статус graduated, ту же лигу зрелости, что Kubernetes и Prometheus.
На момент graduation у проекта было 3700+ контрибьюторов из 400+ организаций
и 70+ миллионов загрузок SDK. Сейчас актуальная версия — 1.18.

### Концепция: sidecar

Устроен Dapr так: рядом с каждым инстансом приложения живёт процесс-сайдкар
`daprd`. Приложение говорит с ним по HTTP (`localhost:3500`) или gRPC
(`localhost:50001`), а сайдкар — со всей инфраструктурой. Хотите сохранить
стейт — делаете POST на `localhost:3500/v1.0/state/mystore`, и вам всё равно,
что за ним: Redis, Postgres или, как у нас дальше, YDB.

[Иллюстрация 1: приложение ↔ daprd (HTTP/gRPC) ↔ {state store, pub/sub, secrets, ...}]

API сайдкара сгруппированы в building blocks — независимые блоки, каждый из
которых можно использовать отдельно. Сейчас их двенадцать: service
invocation, pub/sub, state management, bindings, actors, workflow, secrets,
configuration, distributed lock, cryptography, jobs, conversation. В этом
посте нас интересуют два: **state management** (KV-хранилище с ETag, TTL и
транзакциями) и **bindings** (вызовы во внешние системы).

### Building block ↔ component

Ключевая пара понятий, на которой всё держится: building block — это
*стабильный API*, component — его *конкретная реализация*. State management
API один, а компонентов-реализаций десятки. Какой использовать — решает
YAML-манифест:

```yaml
apiVersion: dapr.io/v1alpha1
kind: Component
metadata:
  name: ydb-state
spec:
  type: state.ydb          # <- меняете эту строчку — меняете базу
  version: v1
  metadata:
    - name: connectionString
      value: "grpc://localhost:2136/local"
```

Код приложения при смене `spec.type` не меняется вообще. Это и есть главный
фокус Dapr — и причина, почему в тестах можно подсунуть in-memory стор, а в
проде — распределённую базу.

### Любой язык

SDK у Dapr есть для .NET, Java, Go, Python, JavaScript и далее по списку, но
все они — тонкие обёртки над HTTP/gRPC API сайдкара. Исторически у Dapr
сильное .NET-комьюнити (корни-то майкрософтовские), но привязки к языку в
архитектуре нет: сайдкару всё равно, кто в него ходит. В третьей части я
покажу это буквально — одним хранилищем будут пользоваться Go-приложение,
C#-приложение и голый curl.

### Чем Dapr не является

Dapr — не service mesh. Istio и компания решают *сетевые* задачи прозрачно
для приложения (mTLS, трафик-менеджмент между сервисами); Dapr даёт
*прикладные* API, которые приложение зовёт явно. Они не конкурируют и
спокойно работают вместе.

И честно о цене: +1 процесс на каждый инстанс приложения, лишний сетевой hop
на каждую операцию, ещё один релизный цикл в вашей матрице зависимостей.
Окупается это там, где команд и языков много, где нужна переносимость между
окружениями или где хочется тестировать бизнес-логику без живой
инфраструктуры. Если у вас три сервиса на одном языке — вам, вероятно, не
надо.

Список готовых компонентов у Dapr большой. Но YDB в нём нет. Что делать?

## Часть 2. dapr-ydb: state store и binding без форка

### Три пути

Добавить свою базу в Dapr можно тремя способами:

1. **PR в [dapr/components-contrib](https://github.com/dapr/components-contrib)** —
   канонично, но это чужой репозиторий с высокой планкой принятия, чужим
   релизным циклом и месяцами ожидания. И компонент обязан быть на Go.
2. **Форк daprd** — собрать свой рантайм со своим компонентом. Работает ровно
   до следующего релиза Dapr, дальше вы наедине с ребейзами. Так делать не надо.
3. **Pluggable component** — компонент как *отдельный процесс*, который daprd
   обнаруживает в рантайме. Ноль изменений в Dapr, свой релизный цикл, любой
   язык. Выбран этот путь.

(Есть и четвёртый, экзотический: у serverless-YDB в Яндекс.Облаке есть
DynamoDB-совместимый Document API, теоретически можно попробовать штатный
DynamoDB-компонент. Но это только managed-вариант, чужая семантика и никаких
гарантий — как основной путь не годится.)

### Как работают pluggable components

Механика простая и красивая. Pluggable-компонент — это gRPC-сервис,
реализующий тот же протокол, что и встроенные компоненты
(`dapr.proto.components.v1.StateStore` и другие), но слушающий Unix Domain
Socket. daprd при старте сканирует папку сокетов (по умолчанию
`/tmp/dapr-components-sockets`), для каждого сокета спрашивает по gRPC
reflection, какие сервисы тот реализует, и регистрирует их как типы
компонентов. Имя сокета становится суффиксом типа: сокет `ydb` → манифесты со
`spec.type: state.ydb` и `spec.type: bindings.ydb`.

[Иллюстрация 2: daprd ↔ ydb.sock (gRPC/UDS) ↔ daprd-ydb ↔ YDB; рядом манифест
со стрелкой «имя сокета = суффикс spec.type»]

Фича появилась в [Dapr 1.9](https://blog.dapr.io/posts/2022/10/13/dapr-v1.9-is-now-available/)
(октябрь 2022) и — скажу честно — до сих пор числится
[preview](https://docs.dapr.io/operations/components/pluggable-components-registration/):
API стабилен и работает надёжно, но официальной «стабильной» отметки нет.
dapr-ydb заявляет поддержку daprd 1.11+ (с этой версии в Kubernetes есть ещё
и авто-инжект контейнера компонента в под).

### Один бинарь — два компонента

Для Go есть SDK
[dapr-sandbox/components-go-sdk](https://github.com/dapr-sandbox/components-go-sdk),
и с ним весь «сервер компонентов» — это буквально регистрация фабрик:

```go
// cmd/daprd-ydb/main.go
dapr.Register("ydb",
    dapr.WithStateStore(func() state.Store {
        return ydbstate.New()
    }),
    dapr.WithOutputBinding(func() bindingsv1.OutputBinding {
        return ydbbinding.New()
    }),
)
dapr.MustRun()
```

Один сокет `ydb` обслуживает оба типа компонентов — SDK вешает их на один
gRPC-сервер. Отдельного бинаря на каждый компонент не нужно; конфигурация
соединения и аутентификации у них общая (пакет `internal/ydbconfig`), так что
манифесты state store и binding принимают одни и те же поля.

Одна житейская деталь: SDK читает переменную окружения
`DAPR_COMPONENT_SOCKETS_FOLDER` (единственное число), а daprd и документация
используют `DAPR_COMPONENTS_SOCKETS_FOLDER` (множественное). dapr-ydb при
старте синхронизирует одну с другой — мелочь, но без неё кастомная папка
сокетов молча не работает.

### state.ydb: семантика, за которую отвечает conformance

Схема — одна таблица (по умолчанию `dapr_state`): `key`, `value` (сырые
байты, никогда не парсятся), `etag`, `expires_at`. Поверх неё:

- **ETag / optimistic concurrency.** Каждая успешная запись выдаёт новый
  ETag (UUID). Запись или удаление с ETag — это compare-and-set в одной
  serializable-транзакции YDB: не совпал токен (в том числе кривой токен) —
  `ETagMismatch`, данные не тронуты. Семантика 1-в-1 с contrib
  Postgres v2.
- **TTL.** `ttlInSeconds` в метаданных запроса превращается в `expires_at`,
  а дальше работает *нативный row-level TTL YDB* — база сама вычищает
  истёкшие строки. Плюс фильтрация на чтении: даже ещё не вычищенный, но
  истёкший ключ приложению не виден. TTL здесь почти бесплатный — это
  штатная фича YDB, а не самодельный реаper.
- **Транзакции.** `Multi` (транзакционный API Dapr) выполняет весь батч
  set/delete атомарно в одной serializable-транзакции.
- **Bulk-операции.** `BulkGet` — одним стейтментом `key IN $keys`;
  `BulkSet`/`BulkDelete` — с partial-success семантикой батча Dapr.

Теперь главный, на мой вкус, инженерный тезис проекта. У Dapr есть
официальный **conformance suite** — набор приёмочных тестов, которые гоняют
компонент через все сценарии building block'а: CRUD, ETag, TTL, транзакции.
В dapr-ydb он запускается против настоящего YDB в докере (`make
conformance`), и в проекте принято жёсткое правило: метод `Features()`
объявляет только те capabilities, которые этим suite'ом подтверждены. Сейчас
это `ETag`, `TTL`, `Transactional` — ни больше ни меньше.

Если соберётесь писать свой компонент — забирайте идею: Dapr уже написал вам
приёмочные тесты, осталось их себе включить.

### bindings.ydb: query/exec поверх сырого YQL

State store намеренно скрывает базу. А если нужен именно SQL — отчёты,
миграции, DDL? Для этого второй компонент: output binding с операциями
`query` (возвращает строки) и `exec` (DML/DDL), зеркалящий контракт
штатного `bindings/postgres`.

Интересная инженерная деталь — параметры. YQL требует объявления типов
(`DECLARE $p AS Int64`), что для «просто дай выполнить запрос» неудобно. Но у
[ydb-go-sdk](https://github.com/ydb-platform/ydb-go-sdk) есть слой
`database/sql` с опциями `WithAutoDeclare` и `WithPositionalArgs` — и
postgres-стиль внезапно начинает работать: пишете `WHERE id = ?`, типы
объявляются автоматически. Поэтому `params` в метаданных запроса принимает
две формы:

- **JSON-массив** → позиционные `?`-параметры, типы выводятся из
  JSON-литералов (целое → `Int64`, дробное → `Double`, строка → `Utf8`,
  bool → `Bool`);
- **JSON-объект** → именованные параметры с явными типами — для всего, что
  из JSON не выводится: `Uint64`, `Timestamp`, `Date`, байтовые `String`.

Значения параметров всегда биндятся как данные: конструкция вида
`'; DROP TABLE ...` приедет в базу строкой, а не командой — это проверяется
интеграционным тестом. DDL выполняется с `queryMode: scheme`.

### Аутентификация и дистрибуция

Оба компонента принимают пять методов аутентификации: `anonymous` (локальная
разработка), `static` (логин/пароль), `token`, `serviceAccountKey` (файл
ключа сервисного аккаунта Яндекс.Облака, IAM-токены обновляются
автоматически) и `metadata` (VM/функции в облаке). То есть и локальный
докер, и serverless YDB в облаке подключаются одним манифестом.

Готовые артефакты: multi-arch образ `ghcr.io/nikolaymatrosov/dapr-ydb` и
бинарники в [релизах](https://github.com/nikolaymatrosov/dapr-ydb/releases).

## Часть 3. Пример: три процесса, два языка, одна база

Теперь руками. Всё, что ниже, лежит в
[example/](https://github.com/nikolaymatrosov/dapr-ydb/tree/main/example) —
можно повторить командой в команду.

### Стенд

Три процесса в трёх терминалах:

```bash
# терминал 1: YDB и компонент
make ydb-up   # YDB в докере: grpc://localhost:2136/local
make run      # собирает и запускает компонент, создаёт ydb.sock

# терминал 2: сайдкар
~/.dapr/bin/daprd --app-id demo --resources-path ./components \
  --dapr-grpc-port 50001 --dapr-http-port 3500
```

В логе daprd — тот самый момент, ради которого всё затевалось: рантайм нашёл
сокет и зарегистрировал два компонента, о которых на этапе его сборки никто
не знал:

```text
pluggable component 'ydb' was successfully registered for 'dapr.proto.components.v1.StateStore'
pluggable component 'ydb' was successfully registered for 'dapr.proto.components.v1.OutputBinding'
Component loaded: ydb-state (state.ydb/v1)
Component loaded: ydb-sql (bindings.ydb/v1)
```

### Go: KV, оптимистичная конкуренция, TTL

Основной пример — [example/go/main.go](https://github.com/nikolaymatrosov/dapr-ydb/blob/main/example/go/main.go),
~60 строк на [dapr/go-sdk](https://github.com/dapr/go-sdk). Обратите
внимание: в импортах нет ничего про YDB.

Простой KV:

```go
const store = "ydb-state" // metadata.name из components/ydb.yaml

cl, _ := dapr.NewClient()
cl.SaveState(ctx, store, "user:42", []byte(`{"name":"Alice","visits":1}`), nil)
item, _ := cl.GetState(ctx, store, "user:42", nil)
```

Compare-and-set на ETag'ах — перезапись с актуальным токеном проходит, со
старым отклоняется:

```go
cl.SaveStateWithETag(ctx, store, "user:42", newValue, item.Etag, nil) // ok
err := cl.SaveStateWithETag(ctx, store, "user:42", evil, item.Etag, nil) // тот же etag ещё раз
// -> possible etag mismatch: запись отклонена, данные не тронуты
```

TTL — метаданные запроса, время истечения возвращается при чтении:

```go
cl.SaveState(ctx, store, "session:tmp", val, map[string]string{"ttlInSeconds": "2"})
tmp, _ := cl.GetState(ctx, store, "session:tmp", nil)
// tmp.Metadata["ttlExpireTime"] == "2026-07-06T05:25:42Z"
```

Реальный вывод целиком:

```text
1) get user:42 -> {"name":"Alice","visits":1} (etag 657fba1e-22a3-44ac-a333-ad9b6f65e21a)
2) CAS с ETag 657fba1e-22a3-44ac-a333-ad9b6f65e21a -> ok, новый etag 60a8d286-317d-4be2-91b4-eed7fa245907
3) CAS со старым ETag -> ошибка (ожидаемо): ... possible etag mismatch ...
4) session:tmp истекает в 2026-07-06T05:25:42Z
   через 2.5с value="" — ключа больше нет
5) записан shared:greeting — теперь запустите пример на C#
```

Маленькая честная сноска: сам стор возвращает типизированный `ETagMismatch`
(это гарантирует conformance suite), но pluggable-мост daprd пока
транслирует его как generic-ошибку с текстом `possible etag mismatch` — у
in-tree компонентов клиент увидел бы gRPC-код `Aborted`. Семантика CAS от
этого не страдает, но если матчите ошибки по коду — имейте в виду.

### C#: тот же стейт, другой язык

Пятнадцать строк, `Dapr.Client` из NuGet — читаем ключ, который только что
записало Go-приложение:

```csharp
using Dapr.Client;

var client = new DaprClientBuilder().Build();

var greeting = await client.GetStateAsync<Greeting>("ydb-state", "shared:greeting");
Console.WriteLine($"Прочитано из state store: [{greeting.Lang}] {greeting.Message}");

await client.SaveStateAsync("ydb-state", "shared:reply",
    new Greeting("csharp", "Привет из C#! Компонент тот же."));
Console.WriteLine("Записан shared:reply — тот же компонент, другой язык.");

record Greeting(string Lang, string Message);
```

```text
Прочитано из state store: [go] Привет из Go!
Записан shared:reply — тот же компонент, другой язык.
```

Компонент написан на Go, приложения — на Go и C#, и ни одно из них не знает
ни про YDB, ни про язык соседа. Один манифест на всех. Это не слайд из
презентации — это вывод консоли.

### curl: binding без всякого SDK

Dapr API — это просто HTTP, поэтому для биндинга SDK не нужен вовсе
(полный сценарий — [example/binding.sh](https://github.com/nikolaymatrosov/dapr-ydb/blob/main/example/binding.sh)):

```bash
# DDL: queryMode=scheme
curl -X POST localhost:3500/v1.0/bindings/ydb-sql -d '{
  "operation": "exec",
  "metadata": {
    "sql": "CREATE TABLE IF NOT EXISTS blog_users (id Int64, name Utf8, created Timestamp, PRIMARY KEY (id))",
    "queryMode": "scheme" } }'

# запись: позиционные параметры postgres-стиля
curl -X POST localhost:3500/v1.0/bindings/ydb-sql -d '{
  "operation": "exec",
  "metadata": {
    "sql": "UPSERT INTO blog_users (id, name, created) VALUES (?, ?, CurrentUtcTimestamp())",
    "params": "[1, \"alice\"]" } }'

# чтение: Timestamp из JSON-литерала не выведешь — именованный типизированный параметр
curl -X POST localhost:3500/v1.0/bindings/ydb-sql -d '{
  "operation": "query",
  "metadata": {
    "sql": "SELECT id, name FROM blog_users WHERE created >= $since ORDER BY id",
    "params": "{\"$since\": {\"type\": \"Timestamp\", \"value\": \"2026-01-01T00:00:00Z\"}}" } }'
# -> [{"id":1,"name":"alice"},{"id":2,"name":"bob"}]
```

`query` возвращает JSON-массив строк прямо в теле ответа. `exec` отвечает
пустым телом, а сводка приезжает HTTP-заголовками — видно через `curl -i`:

```text
HTTP/1.1 200 OK
Metadata.duration: 5.203625ms
Metadata.operation: exec
Metadata.rows-Affected: 1
```

### Что дальше

Чего пока нет: state query API (`Features()` его честно не объявляет),
Kubernetes-манифестов с авто-инжектом компонента — и помните, что сами
pluggable components в Dapr всё ещё preview. В остальном это рабочие state
store и binding с conformance-подтверждёнными ETag, TTL и транзакциями.

Код, примеры и conformance-хаки — в
[github.com/nikolaymatrosov/dapr-ydb](https://github.com/nikolaymatrosov/dapr-ydb).
Если вам нужен другой бэкенд, которого нет в списке Dapr, — теперь вы знаете,
что форк не нужен: сокет, gRPC и conformance suite в подарок. PR и фидбек
приветствуются.

---

<!--
Заметки к публикации (в пост не входят):

Альтернативные заголовки:
- «Pluggable-компоненты Dapr на практике: state store и binding для YDB»
- «Смени бэкенд одним YAML: как я подружил Dapr с YDB»

Иллюстрации (2 шт., места помечены в тексте):
1. Sidecar-паттерн: приложение ↔ daprd ↔ инфраструктура.
2. Pluggable: daprd ↔ ydb.sock ↔ daprd-ydb ↔ YDB + манифест.
Опционально: скрин прогона `make conformance`.

Перед публикацией:
- сверить актуальную версию Dapr (сейчас в тексте 1.18) и статус preview
  pluggable components;
- перепроверить, не появился ли YDB в components-contrib (на 06.07.2026 — нет);
- версии в тексте: ydb-go-sdk v3.140.2, go-sdk v1.15.0, Dapr.Client 1.18.4;
- объём: ~17 тыс. знаков.
-->
