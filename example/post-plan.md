# План поста: Dapr + YDB

## Мета

- **Рабочее название** (варианты, выбрать позже):
  1. «Dapr + YDB: подключаем свою базу к Dapr без форка рантайма»
  2. «Pluggable-компоненты Dapr на практике: state store и binding для YDB»
  3. «Смени бэкенд одним YAML: как я подружил Dapr с YDB»
- **Площадка**: Хабр (русскоязычный лонгрид).
- **Аудитория**: двойная —
  (а) русскоязычные разработчики, знающие YDB/Yandex Cloud, но не Dapr (основная, для них часть 1);
  (б) Dapr/.NET-сообщество, которому интересен новый state store (для них C#-вставка и часть 2).
- **Решение по языкам примера** (зафиксировано в обсуждении):
  Go — основной сквозной пример (язык компонента, YDB-аудитории и автора);
  C# — короткая вставка, читающая стейт, записанный Go-приложением («два языка, один компонент»);
  curl — секция про binding (Dapr API — это просто HTTP, SDK не обязателен).
- **Тон**: инженерный, без маркетинга; честно называем trade-offs (лишний процесс, латентность hop'а, preview-статус pluggable components).
- **Объём**: ~15–20 тыс. знаков + код.

## Сквозная нить повествования

> Dapr обещает: «смени бэкенд стейта одним YAML-манифестом, не трогая код».
> А если твоего бэкенда нет в списке поддерживаемых? Раньше ответ был «форкай
> components-contrib и жди релиза». Теперь — pluggable components: отдельный
> процесс на любом языке, Unix-сокет, gRPC. Показываю на живом примере: YDB.

Каждая часть заканчивается мостиком к следующей: концепция → «а как добавить свою базу?» → «а как этим пользоваться?».

---

## Часть 1. Что такое Dapr

**Цель части**: читатель, никогда не видевший Dapr, понимает проблему, которую он решает, и ключевую пару понятий building block ↔ component.

Тезисы по порядку:

1. **Проблема**: в микросервисной системе один и тот же инфраструктурный код
   (доступ к стейту, pub/sub, ретраи, секреты, service discovery) переписывается
   в каждом сервисе — умножить на число языков в компании. SDK баз/брокеров
   протекают в бизнес-код, смена бэкенда = переписывание.
2. **История**: Microsoft, анонс в октябре 2019 (v0.1) как «distributed
   application runtime»; v1.0 — февраль 2021; передан в CNCF (incubating) —
   ноябрь 2021; **graduated — 30 октября 2024** (анонс 12 ноября 2024 на
   KubeCon NA) — та же лига зрелости, что Kubernetes и Prometheus. Сейчас
   версия 1.18.x.
3. **Концепция — sidecar**: рядом с приложением живёт процесс `daprd`;
   приложение говорит с ним по HTTP (`localhost:3500`) или gRPC (`:50001`);
   сайдкар говорит с инфраструктурой. Приложению не нужны SDK баз данных.
   [Иллюстрация 1: диаграмма app ↔ daprd ↔ инфраструктура]
4. **Building blocks**: стабильные API поверх сайдкара — service invocation,
   state management, pub/sub, bindings, actors, secrets, configuration,
   workflow… (перед публикацией сверить актуальный список с docs.dapr.io).
   В посте подробно — только state management и bindings (то, что реализует
   dapr-ydb), остальные перечислить одним абзацем.
5. **Ключевая пара: building block ↔ component**. API один — реализаций
   десятки: state store это Redis, Postgres, Cosmos DB, DynamoDB… Выбор —
   YAML-манифест (`Component`), код приложения не меняется. Это главный
   «магический» момент Dapr — показать манифест уже здесь.
6. **Языконезависимость**: SDK для .NET/Java/Go/Python/JS — тонкие обёртки
   над HTTP/gRPC. Исторические корни в Microsoft → сильное .NET-комьюнити,
   но привязки к языку нет — это докажем в части 3.
7. **Чем Dapr не является**: не service mesh (Istio решает сетевые задачи
   между сервисами прозрачно; Dapr — application-level API, которые зовут
   явно); совместимы. Один абзац, чтобы снять типовой вопрос.
8. **Честные trade-offs**: +1 процесс на каждый инстанс приложения, лишний
   network hop, свой релизный цикл. Кому оно надо: полиглотные команды,
   мультиоблако, желание тестировать бизнес-логику против in-memory стейта.

Мостик: «Список компонентов большой, но YDB в нём нет. Что делать?»

---

## Часть 2. dapr-ydb: state store и binding как pluggable-компоненты

**Цель части**: показать механику pluggable components на живом проекте и дать
читателю рецепт «как добавить свою базу в Dapr, не трогая Dapr».

Тезисы:

1. **Три пути добавить свою базу**:
   (а) PR в dapr/components-contrib — чужой релизный цикл, высокая планка
   принятия, ждать месяцы;
   (б) форк daprd — поддерживать вечно;
   (в) **pluggable component** — отдельный процесс, ноль форков. Выбран (в).
2. **Механика pluggable components**: появились в Dapr 1.9 (октябрь 2022);
   **до сих пор preview-фича** (сказать честно; работает стабильно; сама фича
   доступна с daprd 1.9, наш README заявляет 1.11+, авто-инжект контейнера
   в k8s — тоже с 1.11). Компонент — gRPC-сервис
   на Unix Domain Socket; daprd сканирует папку сокетов
   (`/tmp/dapr-components-sockets`) и мапит имя сокета на `spec.type`
   манифеста: сокет `ydb` → `state.ydb` и `bindings.ydb`.
   [Иллюстрация 2: daprd ↔ ydb.sock ↔ daprd-ydb ↔ YDB]
3. **Один бинарь — два компонента**: `dapr.Register("ydb", WithStateStore,
   WithOutputBinding)` + `MustRun()`; общий конфиг соединения/auth вынесен в
   `internal/ydbconfig` — оба компонента принимают одни и те же поля манифеста.
   Показать кусок `cmd/daprd-ydb/main.go` (~15 строк).
4. **state.ydb, схема и семантика**: таблица `dapr_state` (key, value —
   сырые байты, etag, expires_at); `Get`/`Set`/`Delete` + bulk-операции
   одним стейтментом;
   - **ETag** — UUID на каждую запись, compare-and-set/delete в одной
     serializable-транзакции YDB; семантика 1-в-1 с contrib Postgres v2
     (`ETagMismatch`, malformed тоже mismatch);
   - **TTL** — нативный row-level TTL YDB (`expires_at`) + фильтрация на
     чтении: база сама вычищает истёкшее, приложение никогда не видит
     просроченное. Красивая деталь: TTL «бесплатный», это фича YDB;
   - **Transactional** — `Multi` в одной serializable-транзакции.
5. **Конституция проекта — conformance как гейт** (сильный тезис поста):
   `Features()` объявляет только то, что прошло официальный Dapr state
   conformance suite против реального YDB в докере. Пишешь свой компонент —
   Dapr уже написал тебе приёмочные тесты (`make conformance`). Показать
   фрагмент прогона. [Иллюстрация 3: скрин/лог conformance]
6. **bindings.ydb — query/exec поверх raw YQL**: зеркалит контракт
   `bindings/postgres`. Инженерная фишка: YQL требует объявления типов
   параметров, но database/sql-слой ydb-go-sdk с `WithAutoDeclare` +
   `WithPositionalArgs` даёт postgres-style `?`-плейсхолдеры. `params` —
   JSON: массив → позиционные (типы выводятся из JSON-литералов), объект →
   named+typed (точные типы: `Uint64`, `Timestamp`…). DDL — `queryMode:
   scheme`. Параметры всегда биндятся как данные — инъекция через `params`
   невозможна.
7. **Auth**: anonymous / static / token / serviceAccountKey (файл ключа SA
   Яндекс.Облака, IAM-токены авторефрешатся) / metadata (VM/function) —
   Яндекс.Облако из коробки, включая serverless YDB.
8. **Дистрибуция**: multi-arch образ `ghcr.io/nikolaymatrosov/dapr-ydb` +
   бинарники в релизах GitHub.

Мостик: «Теперь соберём всё вместе и потрогаем руками».

---

## Часть 3. Пример: три процесса, два языка, одна база

**Цель части**: воспроизводимый end-to-end сценарий; читатель копирует команды
и получает тот же вывод. Весь код — в `example/` репозитория.

План секции (код и вывод консоли соберём при реализации `example/`):

1. **Стенд** (три терминала или `&`):
   - `make ydb-up` — YDB в докере (`grpc://localhost:2136/local`);
   - `make run` — компонент, создаёт `ydb.sock`;
   - `daprd --app-id demo --resources-path ./components --dapr-grpc-port
     50001` — сайдкар находит сокет, грузит оба компонента.
   Показать строки лога daprd про обнаружение pluggable-компонентов.
2. **Go-приложение (основной пример)** — `example/go`, dapr go-sdk, сценарий
   по шагам с выводом после каждого:
   - `SaveState` / `GetState` — простой KV (`user:42`);
   - CAS: перезапись с верным ETag → успех; со старым → `ETagMismatch` —
     optimistic concurrency в три строки;
   - `ttlInSeconds` → `GetState` возвращает `ttlExpireTime`;
   - `DeleteState`; в конце пишет `shared:greeting` (JSON) — передаёт эстафету.
3. **C#-вставка** — `example/csharp`, ~15 строк: `DaprClient` читает
   `shared:greeting`, записанный Go-приложением. Пуант: приложение не знает
   ни про YDB, ни про язык компонента. Один и тот же манифест.
4. **Binding через curl** — `example/binding.sh`:
   - `CREATE TABLE IF NOT EXISTS` (`queryMode: scheme`);
   - `UPSERT` с позиционными параметрами (`exec`);
   - `SELECT` с позиционными (`query`) → JSON-массив строк;
   - `SELECT` с named+typed (`Timestamp`) — тип, который из JSON-литерала не
     выводится: наглядно, зачем нужна вторая форма `params`.
5. **Финал**: что не реализовано (state query API; pluggable — preview),
   что дальше (Kubernetes-деплой с инжектом контейнера), ссылка на репо,
   приглашение к фидбеку/PR.

---

## Факты — проверить перед публикацией

- [x] CNCF graduation: 30.10.2024, анонс 12.11.2024 на KubeCon NA
      (проверено 06.07.2026: [анонс CNCF](https://www.cncf.io/announcements/2024/11/12/cloud-native-computing-foundation-announces-dapr-graduation/)).
- [x] Pluggable components: preview с Dapr 1.9 (октябрь 2022), минимум 1.9,
      статус preview сохраняется; авто-инжект в k8s с 1.11
      (проверено 06.07.2026: [релиз 1.9](https://blog.dapr.io/posts/2022/10/13/dapr-v1.9-is-now-available/),
      [docs: registration](https://docs.dapr.io/operations/components/pluggable-components-registration/)).
- [x] Анонс Dapr: 16.10.2019 (проверено 06.07.2026:
      [анонс Microsoft](https://opensource.microsoft.com/blog/2019/10/16/announcing-dapr-open-source-project-build-microservice-applications/));
      v1.0: 17.02.2021 ([анонс Dapr](https://blog.dapr.io/posts/2021/02/17/announcing-dapr-v1.0/)).
- [x] Building blocks: 12 шт. (service invocation, pub/sub, workflow, state,
      bindings, actors, secrets, configuration, distributed lock, cryptography,
      jobs, conversation) — [docs.dapr.io](https://docs.dapr.io/developing-applications/building-blocks/), 06.07.2026.
- [x] YDB в dapr/components-contrib отсутствует (проверено 06.07.2026);
      попутно: у serverless-YDB есть DynamoDB-совместимый Document API — упомянуто
      в посте как «экзотический четвёртый путь». Перепроверить перед публикацией.
- [x] Версии на 06.07.2026: Dapr 1.18.1, ydb-go-sdk v3.140.2, dapr go-sdk v1.15.0,
      Dapr.Client 1.18.4, образ ydbplatform/local-ydb. Освежить перед публикацией.
- [x] Числа масштаба: 3700+ контрибьюторов, 400+ организаций, 70M+ загрузок SDK
      (на момент graduation, из анонса CNCF).

## Иллюстрации

1. Диаграмма sidecar-паттерна: приложение ↔ daprd ↔ {state store, pub/sub, …}.
2. Диаграмма pluggable component: daprd ↔ `ydb.sock` (UDS/gRPC) ↔ `daprd-ydb` ↔ YDB;
   рядом манифест со `spec.type: state.ydb` и стрелка «имя сокета = суффикс типа».
3. Лог/скрин прогона conformance suite (`make conformance`).
4. (Опционально) Скрин вывода Go-примера с `ETagMismatch`.

## Статус артефактов

- [x] `example/post-plan.md` — этот план.
- [x] `example/go` — основной Go-пример (KV, ETag CAS, TTL; прогнан против реального YDB).
- [x] `example/csharp` — C#-вставка (читает стейт, записанный Go).
- [x] `example/binding.sh` — curl-сценарий биндинга (DDL, UPSERT, SELECT, оба вида params).
- [x] `example/README.md` — пошаговый запуск стенда (проверен прогоном с чистого листа).
- [x] `example/outputs.md` — реальные консольные выводы для части 3.
- [x] Черновик поста — `example/post-draft.md` (~17 тыс. знаков; в конце файла —
      заметки к публикации: иллюстрации, альтернативные заголовки, что освежить).
