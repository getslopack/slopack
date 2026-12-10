# slopack

**Техническое задание и план реализации MVP**  
**Версия:** 2.4  
**Дата:** 10.12.2026  
**Статус:** проект ТЗ для передачи в разработку  
**CLI:** `slopack`  
**Модуль:** `github.com/getslopack/slopack`  
**Репозиторий:** публичный на GitHub с первого дня разработки

---

## 1. Концепция продукта

slopack — local-first инструмент для создания переносимых, зашифрованных и проверяемых снимков программных проектов. Он сохраняет не только исходный код, но и данные, конфигурацию, секреты, окружение выполнения и инструкции для дальнейшей разработки.

Основной пользователь — независимый разработчик, владелец нескольких pet/side-проектов или пользователь AI coding agents (Cursor, Claude Code, Codex и др.). Он хочет отложить проект, перенести его на другую машину, сделать снимок перед изменениями или вернуться к разработке спустя длительное время без ручного восстановления окружения.

**Позиционирование:** Git saves your code. slopack saves your entire project.

Основная ценность — не факт создания резервной копии, а подтверждённая возможность восстановления поддерживаемой части проекта с понятным перечнем ограничений и необходимых ручных действий.

### 1.1. Принципы

- Local-first: для основных операций не нужны аккаунт, облако, телеметрия или LLM.
- Portable by design: архив — самостоятельный файл открытого документированного формата; пользователь владеет данными и ключами.
- Extensible by design: базы данных, runtime, хранилища и способы получения исходников подключаются через независимые адаптеры.
- Safe by default: создание снимка не меняет проект без явного согласия; восстановление не перезаписывает существующие ресурсы; проверка не должна обращаться к production-сервисам.
- Honest verification: неподдерживаемые ресурсы, пропуски и непроверенные зависимости не скрываются за статусом success.
- Agent-friendly: стабильный CLI, JSON-отчёты и инструкции для coding agents; никакой обязательной интеграции с конкретным AI-провайдером.
- Open by default: исходники, формат архива, threat model и матрица совместимости публичны; секреты, приватные fixtures и закрытые реестры в репозиторий и публичный CI не попадают.

### 1.2. Основные сценарии

1. Консервация проекта: создать архив, проверить восстановление, сохранить его и вручную отключить ненужную инфраструктуру.
2. Снимок перед изменениями: сохранить код, БД и файлы перед большим рефакторингом, миграцией или работой агента.
3. Перенос проекта на другую машину: восстановить локальное окружение и продолжить разработку.
4. Возвращение к старому проекту: восстановить данные и предоставить человеку или агенту контекст для дальнейшей работы.

slopack не является PaaS, оркестратором облаков, системой непрерывной репликации или средством аварийного восстановления с гарантированными RPO/RTO.

## 2. Границы MVP

### 2.1. Обязательная функциональность (P0)

| Категория | Поддержка первого релиза |
|---|---|
| ОС | Linux и macOS с локальным Docker Engine / Docker Desktop и Compose v2; Windows и удалённые Docker contexts вне MVP |
| Runtime | Docker Compose, локальные образы и образы из registry; один проект, явно заданный набор compose-файлов, env-файлов и активных profiles |
| Языки приложений | Любые языки и фреймворки внутри поддерживаемых контейнеров; не привязываться к Node.js, Python, PHP, Go и др. |
| База данных | PostgreSQL в Compose, логический dump/restore, несколько БД и экземпляров в пределах заявленной матрицы версий |
| Исходники | Git и выбранные файлы рабочей директории; также обычная директория без Git |
| Данные | Named volumes приложения, поддерживаемые относительные bind mounts, выбранные файлы конфигурации |
| Секреты | `.env`, явно указанные `env_file` и файлы секретов в границах проекта |
| Артефакты выполнения | Ссылки и идентификаторы образов, а в portable-режиме — экспорт образов для целевой архитектуры |
| Архив | tar + zstd + age, манифест с версиями и контрольными суммами |
| Проверка | Integrity, completeness, boot, опциональный HTTP/Compose healthcheck; отчёт о непроверенных элементах |
| CLI | inspect, snapshot, verify, restore; `archive` — alias для `snapshot` |
| AI | Документированный JSON output, шаблон Agent Skill, recovery context |

Точная матрица поддерживаемых версий Docker, Compose, PostgreSQL, платформ и архитектур должна быть зафиксирована в репозитории до публичного релиза и проверена в CI. Не обещать поддержку версий, которые не тестируются.

### 2.2. Обязательная расширяемость (P0)

Первый релиз реализует только перечисленные production-адаптеры, **но не ограничивает архитектуру будущими возможностями PostgreSQL и Docker Compose**. Ядро должно поддерживать добавление новых типов ресурсов, провайдеров, форматов payload и runtime без переписывания общих команд, механизма архивирования и формата верхнего уровня.

| Категория | Первые адаптеры | Возможные будущие адаптеры (не входят в MVP) |
|---|---|---|
| Database | PostgreSQL | MySQL/MariaDB, SQLite, MongoDB, Redis (как persistent datastore), managed DB |
| Runtime / stack | Docker Compose | Нативные процессы Node.js/Python/Go/PHP, systemd, Kubernetes, PaaS |
| Storage | Docker volumes, локальные файлы/bind mounts | S3-compatible, облачные диски, object storage |
| Source | Git, filesystem | Дополнительные VCS, удалённые источники, monorepo workflows |
| External dependency | Локальный декларативный inventory | DNS, OAuth, email, payments, managed services |
| Archive destination | Локальный файл | S3, SSH, пользовательское облако, slopack Cloud |
| Verification | Базовая проверка, Compose sandbox, HTTP | Дополнительные application checks, remote runner, VM sandbox |

Новые адаптеры могут быть встроены в бинарник; динамическая загрузка сторонних Go plugins, удалённое исполнение модулей и marketplace не требуются. Публичный стабильный SDK не обещается в версии 1.0, но внутренние контракты должны быть документированы и тестируемы.

### 2.3. Не входит в MVP

- Production-поддержка БД и runtime из будущих колонок таблицы выше.
- Автоматическое отключение или создание облачных ресурсов, оплата хостинга, DNS provisioning.
- Полная миграция между разными СУБД и автоматическая конвертация архитектур CPU.
- Инкрементальные снимки, дедупликация между архивами, расписания и облачное хранение.
- Веб-интерфейс, desktop-приложение, MCP-сервер.
- Автоматическое восстановление OAuth-аккаунтов, истёкших токенов, внешних API и сервисов, к которым slopack не имеет доступа.
- Исполнение произвольных команд из недоверенных архивов, поддержка произвольных privileged Compose-стеков.

## 3. Архитектура

### 3.1. Общая схема

```text
CLI / JSON output / Agent Skills
                |
       Application use cases
  Inspect / Plan / Snapshot / Verify / Restore
                |
     Resource graph + execution planner
      Safety policy + transaction journal
                |
           Adapter registry
      /        |        |       \
 Runtime     Database  Storage   Source / External
 Compose     Postgres  Volumes   Git / FS / inventory
                |
    Artifact reader/writer + manifest validation
    Compression + encryption + archive destination
```

Ядро управляет фазами операций, планом, зависимостями, политиками безопасности, прогрессом, отчётами и форматом контейнера архива. Оно не знает, как конкретная БД делает dump, как Compose запускает контейнеры или как S3 хранит объекты. Адаптеры реализуют эти механизмы за интерфейсами.

### 3.2. Модель проекта и ресурсов

Единая модель описывает проект как граф ресурсов. Каждый ресурс имеет:

- стабильный `id`, `kind`, `adapter_id`, версию схемы payload и метаданные;
- ссылки `depends_on`, необходимый контекст подключения и принадлежность проекту;
- `required`/`optional`, состояние поддержки, причины ограничений;
- выбранную стратегию capture/restore, перечень артефактов и требований к окружению;
- чувствительность данных и возможности безопасной проверки.

Например: `runtime:app` зависит от `database:main`, `storage:uploads`, `source:worktree`. PostgreSQL может ссылаться на runtime как на способ подключения, но PostgreSQL-адаптер не должен импортировать реализацию Compose. Контракт доступа к БД передаётся через отдельный интерфейс (например, выполнение разрешённых команд в сервисе или connector для DB endpoint). Граф фаз должен учитывать, что подготовка runtime и запуск приложения — разные действия; не образовывать циклы на уровне операций.

Порядок работ определяется зависимостями, а не жёстким списком PostgreSQL → volumes → Compose внутри CLI. Планирование должно выявлять циклы, отсутствующие адаптеры, конфликт ownership и несовместимые возможности до выполнения мутаций.

Фазы операций фиксированы ядром: `discover`, `preflight`, `plan`, `quiesce`, `capture`, `resume`, `pack` (snapshot); `extract`, `prepare_runtime`, `import_data`, `start_app`, `check`, `cleanup` (restore/verify). Граф зависимостей ресурсов (`depends_on`) и граф выполнения фаз — разные структуры: планировщик раскладывает каждую пару «ресурс × фаза» в отдельный узел, поэтому взаимная зависимость runtime и БД (БД запускается в runtime, приложение требует БД) не образует цикла. Адаптер объявляет, какие фазы он поддерживает, через capabilities.

### 3.3. Контракты адаптеров

Ниже — ориентир для интерфейсов Go, не требование копировать имена типов без изменений. Интерфейсы следует разделять по возможностям; модуль не должен реализовывать бессмысленные методы-заглушки ради общего интерфейса.

```go
// Framework-level contracts; no concrete runtime/database types.
type Adapter interface {
    Descriptor() AdapterDescriptor // stable ID, version, capabilities
}

type Discoverer interface {
    Discover(ctx context.Context, in DiscoveryInput) (DiscoveryResult, error)
}

type Planner interface {
    Plan(ctx context.Context, in PlanInput) (AdapterPlan, error)
}

type Capturer interface {
    Capture(ctx context.Context, in CaptureInput, out ArtifactWriter) (CaptureResult, error)
}

type Restorer interface {
    Restore(ctx context.Context, in RestoreInput, artifacts ArtifactReader) (RestoreResult, error)
}

type Verifier interface {
    Verify(ctx context.Context, in VerifyInput) (CheckResult, error)
}

type Quiescer interface {
    Quiesce(ctx context.Context, in QuiesceInput) (ResumeToken, error)
    Resume(ctx context.Context, token ResumeToken) error
}

type Cleaner interface {
    Cleanup(ctx context.Context, in CleanupInput) error
}
```

Дополнительно определить интерфейсы `RuntimeController` (prepare, start dependencies, start app, stop, health, cleanup), `CommandExecutor`, `ArtifactReader/Writer`, `SecretResolver`, `ArchiveDestination`, `CheckRunner` и `PolicyEvaluator` по потребностям реализации. Эти контракты не должны принимать конкретные типы Docker SDK или PostgreSQL.

Требования к адаптерам:

- Стабильный идентификатор, например `runtime.compose`, `db.postgresql`, `storage.docker-volume`, `source.git`.
- Версионируемая схема собственных метаданных; декларация совместимости с версией ядра и payload.
- Явные capabilities (offline restore, logical dump, quiesce, isolated verification и т. п.). Нельзя считать все адаптеры способными к одинаковым операциям.
- Discover/Plan по умолчанию read-only; план описывает нужные разрешения, зависимости, побочные эффекты, объём данных и возможные ручные действия.
- Все операции принимают context, поддерживают отмену и таймауты там, где это технически возможно.
- Адаптеры сообщают типизированные ошибки, создают машинно читаемые результаты и не пишут секреты в общий logger.
- Чтение/запись payload через контролируемые artifact interfaces; путь внутри архива назначается ядром. Адаптеры не должны самостоятельно определять формат шифрования всего архива.
- Адаптеры регистрируются в одном composition root; выбор по kind/capabilities и декларации ресурса. При нескольких совпадениях — явный выбор или диагностическая ошибка; не угадывать критические данные.
- Система политик ядра проверяет план и параметры исполнения; адаптер не вправе самовольно обходить запрет на сеть, overwrite или доступ к хосту. Встроенные адаптеры — доверенная часть slopack, а не security sandbox для произвольного стороннего Go-кода.

### 3.4. Изоляция модулей и критерий расширяемости

Обязательные правила архитектуры:

1. `core`, `manifest`, `archive` и общие use cases не импортируют конкретные адаптеры или SDK провайдеров.
2. Нет глобального `switch database_type` / `switch runtime_type` для выполнения capture/restore в ядре. Выбор проходит через registry и capabilities.
3. Данные PostgreSQL и Compose находятся в собственных adapter metadata, а не в обязательных полях общей схемы.
4. Поддержка нескольких ресурсов одного типа и разных адаптеров в одном проекте заложена в модель с первого релиза.
5. В CI есть fake runtime и fake DB adapter: они проходят discover → plan → capture → verify/restore через те же use cases. Отдельный fixture демонстрирует смешанный набор ресурсов разных адаптеров и порядок зависимостей.
6. Для проверки расширяемости разработать отдельный минимальный тестовый SQLite-адаптер либо fixture-адаптер иной БД с независимым форматом payload. Это не production-поддержка новой СУБД. Добавление модуля должно требовать изменений только в самом адаптере, его регистрации, тестах и документации, а не в реализации общих команд или top-level manifest schema.
7. Документировать `docs/adapters.md`: жизненный цикл, capabilities, ограничения безопасности, примеры регистрации, обработку ошибок, совместимость и contract tests.

### 3.5. Рекомендуемая структура репозитория

```text
cmd/slopack/
internal/
  domain/             # project, resource, graph, capabilities
  application/        # inspect, snapshot, verify, restore
  contracts/          # adapter interfaces, execution ports
  registry/           # discovery, registration
  planner/            # phase graph, validation
  policy/             # permissions, isolation, redaction
  journal/            # operation ownership, interruption recovery
  archive/            # tar, zstd, age, integrity
  manifest/           # schema, codec, compatibility
  adapters/
    runtime/compose/
    database/postgresql/
    storage/dockervolume/
    storage/filesystem/
    source/git/
    source/filesystem/
    secrets/files/
    external/inventory/
  platform/           # OS, command execution, Docker access
  reporting/          # text, JSON, exit codes
  cli/
docs/
  adapters.md
  archive-format.md
  threat-model.md
  compatibility.md
  production.md
  error-codes.md
  agent-skill/
schemas/              # JSON Schema: manifest, reports, .slopack.yaml
.github/
  workflows/          # CI: test, race, govulncheck; release
  ISSUE_TEMPLATE/
  PULL_REQUEST_TEMPLATE.md
README.md
LICENSE
SECURITY.md
CONTRIBUTING.md
CHANGELOG.md
CODE_OF_CONDUCT.md
tests/
  contracts/
  integration/
  fixtures/           # только синтетические публичные данные
```

Стек: Go, библиотека age, zstd, Docker SDK или вызовы Compose v2 через `exec.CommandContext` с отдельными аргументами (без shell interpolation), YAML parser со строгой валидацией. Версии зависимостей и helper images фиксируются. Принять один основной способ взаимодействия с Compose, не поддерживать несколько дублирующих реализаций без необходимости.

### 3.6. Публичный GitHub-репозиторий (день 0)

Репозиторий создаётся и остаётся **публичным** с первого коммита. Приватная разработка с последующим «открытием» не планируется: структура, CI, fixtures, документация и процесс релиза сразу рассчитаны на публичный доступ и внешние PR.

Обязательно до начала содержательной разработки (до или вместе с этапом 0 / bootstrap репозитория):

1. **Лицензия.** Выбрать и зафиксировать SPDX-лицензию в корне (`LICENSE`). Для Go CLI по умолчанию рекомендуется Apache-2.0 (явный патентный грант) или MIT; выбор фиксируется в README. Все зависимости должны быть совместимы с выбранной лицензией.
2. **Идентичность модуля.** `go.mod` module path = `github.com/getslopack/slopack`. Переименование после публикации ломает импорты и установку; путь выбирается один раз при создании репозитория.
3. **SECURITY.md.** Канал сообщения об уязвимостях (GitHub Security Advisories / private reporting) и сроки ответа. Инструмент работает с секретами и Docker — политика безопасности публична с первого дня, а не только к релизу.
4. **README.** Назначение, быстрый старт, статус MVP, ссылки на docs; без обещаний неподдерживаемых возможностей.
5. **CONTRIBUTING.md и шаблоны.** Как собирать, запускать тесты, правила PR; issue/PR templates в `.github/`. `CODE_OF_CONDUCT.md` — желателен для публичного проекта.
6. **Секреты и данные.** В git не коммитить age identity, `.env`, дампы реальных БД, архивы `.slopack`, credentials registry. Fixtures — только синтетические. `.gitignore` покрывает артефакты slopack и локальные ключи с первого коммита.
7. **CI для публичного репо и fork PR.** Базовые проверки (`go test`, `-race` где применимо, `govulncheck`, линтеры) проходят без обязательных org secrets. Секреты подписи/notarization и push в registry — только на `push` тегов/релизов из основного репозитория, не на PR из fork. Документировать ограничения GitHub Actions на fork PR.
8. **Helper images.** Образы slopack публикуются в публичный registry с закреплёнными digest; сборка и публикация — через CI основного репозитория. Приватный registry для MVP не используется.
9. **Релизы.** GitHub Releases + GoReleaser (или эквивалент): checksums, SBOM по возможности, подпись артефактов; macOS notarization — через secrets основного репо. `CHANGELOG.md` ведётся с первых пользовательских изменений.
10. **Документация формата.** `archive-format.md`, `compatibility.md`, `threat-model.md`, `error-codes.md` и JSON Schema — часть публичного контракта; сторонний клиент должен иметь возможность читать формат по документации без доступа к внутренностям команды.

Не публиковать в репозитории: реальные pet-проекты пользователей, production fixtures, приватные ключи подписи в исходниках, нередактированные логи с секретами.

## 4. CLI и UX

### 4.1. Команды

```bash
slopack inspect [--project-dir DIR] [--json]
slopack snapshot --output project.slopack [--mode standard|portable] \
  [--consistency live|quiesced] [--recipient RECIPIENT|--passphrase] [--dry-run]
slopack archive ...                      # alias snapshot
slopack verify project.slopack [--identity FILE|--passphrase] \
  [--level integrity|complete|boot|application] [--json]
slopack restore project.slopack --target DIR [--identity FILE|--passphrase] \
  [--dry-run] [--start] [--json]
```

CLI-синтаксис фиксируется до выпуска. Дополнительные общие параметры: `--config`, `--timeout`, `--json`; выбор compose-файлов/profiles/env-файлов — через конфигурацию. Не передавать приватный ключ или пароль в командной строке как значение.

Ключи и пароли:

- `--recipient` — публичный ключ age (X25519; поддержка SSH-recipients фиксируется по итогам spike), допускается несколько recipients или файл recipients. `--identity` — файл приватного ключа для расшифрования.
- `--passphrase` — только интерактивный ввод с TTY без echo. Автоматизация (CI, агенты) использует исключительно recipient/identity-файлы; пароль через переменные окружения, аргументы или stdin без TTY не принимается, так как окружение наследуется дочерними процессами (включая `docker compose`) и попадает в диагностику.
- Генерация ключей — штатный `age-keygen` с инструкцией в `RESTORE.md`/документации; собственная команда управления ключами вне MVP.

Подтверждение операций:

- Для `--start`, quiesced-операций и принятых рисков нужна явная авторизация человека. Интерактивно — подтверждение показанного плана.
- Без TTY CLI никогда не задаёт вопросов. `--dry-run --json` возвращает `plan_id` — хеш нормализованного плана (ресурсы, режимы, побочные эффекты, принятые риски). Мутирующий запуск без TTY выполняется только с `--approve <plan_id>`; если пересчитанный план отличается, операция завершается кодом 3 (`plan.stale`). Наличие `--json` подтверждением не является.

Незавершённые операции и параллельный запуск:

- На время мутирующей операции slopack берёт эксклюзивную блокировку проекта (lock-файл в каталоге состояния slopack); второй запуск получает blocked.
- `slopack inspect` показывает незавершённые операции из journal с планом resume/cleanup. Любая мутирующая команда отказывает, пока по проекту есть незавершённая операция. Отдельная команда управления журналом добавляется только при подтверждённой необходимости.

По умолчанию `snapshot` — standard + live, без остановки сервисов; `verify` — boot с запуском только после выполнения security preflight; `restore` — подготовка файлов и данных без активации приложения/публичных портов. `--start` активирует приложение после успешного preflight и восстановления данных. При наличии внешних зависимостей или сетевых рисков активация требует отдельного осознанного решения. Запуск никогда не означает автоматическое переключение DNS/production traffic.

`--dry-run` — read-only план без dump, остановки, записи данных или запуска контейнеров. Не добавлять универсальный `--force`, обходящий защиту. Исключения ресурсов задаются явно (в конфиге); пропуск required ресурса даёт неполный архив и отражается в статусе.

### 4.2. Inspect / Project Doctor

- Найти `compose.yaml`, `compose.yml`, `docker-compose.yaml`, `docker-compose.yml`; учесть явно заданные override-файлы, profiles и env sources. При неоднозначности запросить выбор.
- Сопоставить конфигурацию с реально запущенными контейнерами, mounts, image IDs и проектом Compose; не подменять снимок работающего проекта снимком другого стека.
- Обнаружить БД, volume, bind mount, build context, исходники, секреты, внешние сети, внешние зависимости и потенциальные источники записи.
- Оценить размер с оговоркой об approximations; показать доступное место, необходимые permissions и blockers.
- Для каждого ресурса показать: captured, external/manual, unsupported, missing, excluded или unknown; в inspect вместо captured использовать planned capture.
- Для blocker, который снимается конфигурацией (неоднозначный выбор compose-файлов, сервиса БД, обязательности ресурса), показать недостающий фрагмент `.slopack.yaml` без секретов. Inspect ничего не записывает в проект.
- Не отправлять содержимое env, конфигов или данные в облако. Не выводить значения секретов, credential-bearing URLs, сырые результаты `docker inspect` или `docker compose config`.

Пример:

```text
Project: my-app
Runtime: Docker Compose (3 services)
Databases: PostgreSQL (1 instance, 2 databases)
Storage: 1 application volume, 1 relative bind mount
External dependencies: Stripe, Resend (manual; not backed up)
WARN: production image uses mutable tag; image ID resolved
BLOCK: external bind mount /srv/shared-data is not supported
Result: not ready for a complete snapshot
```

Readiness score 0–100 не нужен для MVP: конкретные blockers важнее условной цифры. Возможен P1 с документированной методикой, в которой критические blockers всегда запрещают статус Ready.

### 4.3. Конфигурация

`.slopack.yaml` необязателен: однозначный проект пакуется по умолчаниям. Файл создаёт и редактирует пользователь; slopack его не генерирует и не изменяет. Пример декларативной схемы (точные поля закрепить вместе с контрактами):

```yaml
config_version: 1
project: my-app
runtime:
  adapter: runtime.compose
  config:
    files: [compose.yaml, compose.prod.yaml]
    profiles: [web]
    env_files: [.env]
resources:
  - id: database:main
    kind: database
    adapter: db.postgresql
    required: true
    config:
      service: db
      databases: [app]
  - id: storage:uploads
    kind: storage
    adapter: storage.docker-volume
    required: true
    config:
      volume: uploads
source:
  include: [src, public, Dockerfile, compose.yaml, compose.prod.yaml, package.json, package-lock.json]
  exclude: [node_modules, .git, '*.slopack']
secrets:
  files: [.env]
checks:
  - type: http
    service: web
    port: 3000
    path: /health
    expected_status: 200
external_dependencies:
  - id: external:stripe
    kind: external
    required: true
    restore: manual
```

`source.include` в примере иллюстративен: slopack обязан сверять список с найденными build contexts и конфигами; недостающий required файл — blocker. По умолчанию сохраняется весь необходимый worktree, исключения только по документированным правилам с отчётом и возможностью переопределения. Семантика: базой всегда является весь worktree; `include` возвращает файлы, попавшие под исключения по умолчанию; `exclude` убирает файлы поверх правил по умолчанию; compose-файлы, Dockerfile, env-файлы и lockfiles из build contexts исключить нельзя (blocker). Список исключений по умолчанию (`node_modules`, виртуальные окружения, build caches, `*.slopack` и т. п.) фиксируется в `docs/archive-format.md`. Конфиг не должен содержать пароли и токены. Схемы adapter config валидируются отдельно.

## 5. Snapshot: создание архива

### 5.1. Workflow

1. Discover и preflight: проверить конфигурацию, доступы, версии, свободное место, ownership ресурсов и поддержку адаптеров.
2. Построить план со списком включённых, исключённых и неподдерживаемых ресурсов, режимом consistency, ожидаемыми побочными эффектами и требованиями восстановления.
3. Для quiesced-снимка после подтверждения остановить или перевести в read-only все поддерживаемые источники записи (сервисы приложения, workers); сохранить исходное состояние сервисов в operation journal. Сервисы хранилищ, из которых делается логический dump (PostgreSQL), не останавливаются: они нужны для capture.
4. Собрать исходники, Git, runtime metadata, конфигурации, секреты, дампы, файлы и, при необходимости, образы. Проверить наличие/целостность артефактов и зафиксировать временные границы capture.
5. Возобновить только те сервисы/режимы, которые изменил slopack, даже при ошибке; не держать приложение остановленным во время длительной упаковки образов, если целостность выбранных артефактов уже обеспечена.
6. Сформировать манифест, `RESTORE.md`, `AGENTS.md`; записать архив во временный файл рядом с целевым, завершить шифрование, проверить результат записи, выполнить `fsync` и атомарно опубликовать через rename. Не перезаписывать существующий архив. Упаковка потоковая: SHA-256 и размеры payload вычисляются во время записи, `manifest.yaml` записывается последней записью tar; читатель доверяет содержимому только после полного чтения потока и проверки манифеста (см. 9.1).
7. Выдать отчёт и команду `verify`; snapshot не равнозначен verified recovery.

При аварийном завершении процесса гарантировать восстановление после SIGKILL нельзя. Durable journal должен позволять обнаружить незавершённую quiesce-операцию и показать точные команды/план безопасного возобновления. Нельзя автоматически запускать неизвестные или ранее остановленные сервисы.

### 5.2. Standard и Portable

| Возможность | Standard | Portable |
|---|---|---|
| Код, конфиги, выбранные данные и секреты | Да | Да |
| Image IDs/digests, OS/architecture | Да | Да |
| Экспорт образов приложения, БД и необходимых slopack helpers | Нет | Да |
| Restore без registry | Не гарантируется | Для поддерживаемых ресурсов на совместимой платформе, без pull/build и при наличии Docker/Compose |
| Внешние SaaS, DNS, OAuth и API | Инвентаризация/ручные действия | Инвентаризация/ручные действия |

Сохранять именно образы, соответствующие снимку работающего окружения, а не слепо разрешать latest. Для локальных образов без доступной immutable registry reference standard должен явно потребовать portable либо указать неполноту. Не использовать mutable tags как доказательство воспроизводимости. При конфликте текущих исходников с образом сообщить, что снимок рабочей директории и запущенный образ могут различаться; восстановить сохранённое runtime-состояние, не пересобирая его незаметно.

Portable гарантирует автономность только для поддерживаемых ресурсов, успешно экспортированных образов и совместимой архитектуры. Он не гарантирует offline rebuild исходников или доступность private npm/pip packages. Зафиксировать lockfiles, сведения о registry и возможных build dependencies без утечки credentials. Для arm64/amd64 несовместимость — blocker либо явно поддержанная и проверенная платформа/эмуляция; не обещать автоматическую конвертацию.

В portable verify/restore запретить автоматический pull/build; helper images включены в архив либо явно проверяются как обязательный локальный prerequisite (для заявленного clean-machine offline теста включить их). Helper images (копирование volumes, test runner) собирает и публикует проект slopack с закреплёнными digest для каждой поддерживаемой архитектуры; перечень и версии фиксируются в `docs/compatibility.md`. Образы в архиве хранятся как `docker save` по image ID, один tar на образ, с исходными тегами в adapter metadata; точная раскладка описывается в `docs/archive-format.md`. Импорт образов — мутация, поэтому проверять collisions и использовать отдельные управляемые теги/IDs; не перезаписывать пользовательские теги и не удалять общие images при cleanup.

### 5.3. Consistency

| Режим | Поведение | Гарантия |
|---|---|---|
| `live` | Без остановки сервиса | PostgreSQL dump консистентен внутри одной БД; согласованность нескольких БД и файлов не гарантируется |
| `quiesced` | Явно подтверждённая остановка/блокировка всех известных writers | Согласованный снимок поддерживаемых ресурсов при подтверждённом отсутствии иных writers в интервале capture |

Порядок quiesced-снимка: остановка/read-only writers → logical dump БД и копирование volumes/bind mounts в одном интервале → resume writers → экспорт образов и упаковка. Временные границы интервала фиксируются в манифесте.

Не называть quiesced глобально атомарной транзакцией. slopack не может самостоятельно доказать отсутствие внешнего writer для любого проекта. Если невозможно подтвердить контроль записи, отказать в заявленной гарантии и предложить live с явным ограничением. Фиксировать метод quiesce, временные границы, неизвестные writers, состояние resume. Для live выявлять изменения файлов во время копирования по доступным признакам и отражать риск.

Консервация предполагает quiesced portable snapshot, проверку и ручное отключение ресурсов; slopack не отключает облачную инфраструктуру в MVP.

### 5.4. Source и Git

- Полный выбранный снимок worktree, включая untracked и бинарные файлы; отдельно хранить committed history (Git bundle с необходимыми refs и достижимым HEAD, включая detached HEAD), состояние ветки/HEAD, staged и unstaged изменения.
- Восстановить репозиторий автономно, без clone/fetch из GitHub; восстановить staged state отдельно от содержимого рабочего дерева. Применять staged patch с поддержкой бинарных изменений к индексу, затем материализовать worktree из снимка; не накладывать unstaged diff повторно поверх полного снимка. Корректно учитывать удалённые файлы и executable bits.
- Не копировать необработанный `.git/config`, hooks, credential helpers, remotes с токенами или другие опасные локальные настройки. Безопасные remote URLs можно хранить отдельно без credentials; не выполнять fetch/hooks при verify/restore.
- Не поддерживаемые состояния (unmerged index, незавершённые rebase/merge, sparse checkout, submodules, LFS, linked worktree и т. п.) обнаруживать; поддержать только после отдельного тестирования или блокировать complete snapshot. Не заявлять, что Git bundle сам сохраняет незакоммиченные изменения или все LFS-объекты.
- Исключить генерируемые caches, временные файлы и создаваемый slopack-архив по безопасным правилам; `.gitignore` не использовать как единственный критерий, поскольку игнорируемые файлы могут быть критичными. Не следовать произвольным symlinks за пределы проекта.

### 5.5. PostgreSQL adapter

- Обнаруживать PostgreSQL-сервисы по конфигурации, фактическому runtime и явному назначению; неоднозначность требует конфигурации.
- Сохранять логический dump каждой выбранной пользовательской БД через совместимую версию `pg_dump`, предпочтительно custom format для `pg_restore`; проверять exit code, полноту и возможность чтения дампа.
- Инвентаризировать все пользовательские БД; исключение — только явное и отражённое в отчёте. Хранить версию PostgreSQL, encoding, locale/collation, extensions, ownership, необходимые roles/privileges и параметры, влияющие на restore.
- Глобальные объекты не входят в обычный `pg_dump`: реализовать безопасный capture необходимых ролей и прав (например, контролируемый `pg_dumpall --globals-only` / декларативное восстановление). Не исполнять вслепую глобальный SQL поверх существующего кластера. Не сохранять хеши паролей без необходимости; требуемые credentials хранить зашифрованно, неподдерживаемые роли/tablespaces — blocker/manual.
- Восстанавливать в новый чистый экземпляр БД, до старта приложения; bootstrap с нужными расширениями и ролями → restore с остановкой на ошибке → SQL checks. Для MVP использовать проверенную комбинацию версий; не обещать upgrade/downgrade между major versions.
- PGDATA volume, уже представленный логическим dump, **не архивировать** физически; исключить двойное восстановление. Другие ресурсы не должны захватывать тот же PGDATA через bind mount или storage adapter. Выявлять нестандартное размещение БД и блокировать неподдерживаемые варианты.
- Отчёт включает список восстановленных БД, результаты проверки подключения, основных объектов и выбранных инвариантов. Не выводить строки таблиц и SQL с пользовательскими данными в логи.

Зафиксированные решения MVP:

- Способ доступа: `pg_dump`/`pg_restore` выполняются внутри PostgreSQL-сервиса через `CommandExecutor` runtime-адаптера (для Compose — `docker compose exec` с отдельными аргументами), клиент той же major-версии, что и сервер. Публикация порта БД и отдельный helper-контейнер для dump не используются.
- Роли: переносятся декларативно — имя, атрибуты, membership и privileges, полученные из каталога. Хеши паролей не сохраняются; пароль роли при восстановлении берётся из сохранённых секретов (env/secret files), отсутствующий пароль — missing prerequisite. `pg_dumpall --globals-only` не исполняется как SQL при restore.
- Системные БД `template0`, `template1` и `postgres` не входят в «пользовательские БД»; включаются только явной конфигурацией.
- Несовпадение major-версии, encoding, locale/collation или collation provider/версии libc между снимком и целевым экземпляром — blocker до начала restore.

### 5.6. Storage adapters

- Named volumes с поддерживаемым локальным driver; сохранять данные, ownership, permissions, необходимые временные метки, поддерживаемые symlink metadata. Для доступа использовать ограниченный helper container и read-only mount при capture.
- Поддерживать относительные bind mounts внутри разрешённого project root; проверить реальные пути, symlink escapes, дублирование и соответствие конфигурации. Не архивировать произвольные директории хоста.
- Volume приложения восстанавливать только в новый ресурс с уникальным именем и проверкой ownership. Отсутствие ожидаемого volume — ошибка, а не молчаливое создание пустого.
- External volumes/networks, custom volume drivers, абсолютные/внешние mounts, устройства, socket mounts, специальные файлы, ACL/xattrs с критическим значением, недоступные пути: либо подтверждённая реализация, либо явное ограничение/blocker. В MVP external resources не трогать.
- Не делать утверждений о согласованности файлов с БД при live snapshot. При quiesced — захватывать их в пределах общего интервала остановки writers.

### 5.7. Compose adapter

Сохранять исходные compose-файлы и выбранную эффективную конфигурацию (внутри зашифрованного архива), параметры запуска, profiles, env sources, project name, service dependency graph, image IDs, build contexts, healthchecks, mounts, ports. Resolved config может содержать секреты — считать её sensitive.

Проверить и явно классифицировать: overrides, profiles, `include`/`extends`, relative build contexts, file-based secrets/configs, host mounts, external networks/volumes, container_name, host networking, devices, privileges, external links, daemon/context. Для сложных возможностей, не проверенных в MVP, — отказ для complete snapshot/verify или документированный manual step, без молчаливого упрощения семантики.

Runtime должен создавать новый план восстановления и отдельную безопасную конфигурацию verification, не запускать оригинальный Compose без валидации. Не изменять исходный compose.yaml пользователя при snapshot. При необходимости хранить recovery override отдельно.

### 5.8. Secrets и внешние зависимости

- Секреты — обычный ресурс kind `secrets`, адаптер `secrets.files`, с общим контрактом capture/restore и пометкой `sensitive` на всех артефактах; ядро не содержит отдельной логики секретов, кроме политик redaction и прав доступа к staging.
- Собрать необходимые `.env`, `env_file`, file-based secrets/configs и явно разрешённые локальные credential files. Сохранять относительные пути и permissions, не экспортировать весь process environment или домашнюю директорию.
- Обнаружить обязательные значения, переданные через окружение запуска, без вывода значений в отчёт. Если их невозможно безопасно получить из разрешённых источников, указать missing prerequisite.
- Сохранить только необходимый набор секретов. По умолчанию не включать SSH private keys, облачные master credentials, Docker registry login config и age identity. Никогда не копировать ключ расшифрования внутрь создаваемого им архива.
- Внешние зависимости описать декларативно: тип, назначение, требуемые переменные по именам, способ ручного восстановления, критичность. Источники — Compose, конфигурация slopack и детерминированный анализ; найденные эвристически интеграции помечать как suspected, а не confirmed.
- Не пытаться экспортировать данные стороннего SaaS без соответствующего адаптера. Наличие API-ключа не является резервной копией сервиса.

## 6. Формат архива и совместимость

### 6.1. Структура

Файл `.slopack` — зашифрованный age поток сжатого zstd tar. Весь внутренний манифест, включая названия ресурсов, зашифрован. Внешний незашифрованный индекс не требуется.

```text
manifest.yaml
RESTORE.md
AGENTS.md
resources/
  source-worktree/          # payload source.filesystem
    files.tar
  source-git/               # payload source.git
    repository.bundle
    state.json
    staged.patch
  runtime-main/             # payload runtime.compose
    compose/
    effective.yaml
    images/
  database-main/            # payload db.postgresql
    metadata.yaml
    app.dump
    roles.sql
  storage-uploads/          # payload storage.docker-volume
    data.tar
  secrets-main/             # sensitive payload
    files.tar
  external-inventory/
    dependencies.yaml
checks/
  health.yaml
```

Это пример размещения. Каждому ресурсу выделяется контролируемый namespace; фактические payload-файлы определяет адаптер. Не использовать названия БД/volume или произвольные пути из пользовательского ввода непосредственно как имена файлов архива. Отдельная схема может использовать собственные файлы метаданных или данные непосредственно в `adapter_metadata`.

### 6.2. Манифест

Обязательные поля: версия формата, идентификатор и время снимка, версия создателя, сведения о платформе, выбранные режимы, completeness и consistency, ресурсы, зависимости, артефакты, неподдерживаемые возможности, требования восстановления, внешние зависимости, доступные проверки.

Пример (иллюстрация структуры, не полный архив):

```yaml
format_version: 1
snapshot_id: 'f322df5e-1111-4444-8888-6f047323e07b'
created_at: '2026-12-10T00:00:00Z'
producer:
  name: slopack
  version: '0.1.0'
project:
  name: my-app
  platform: {os: linux, architecture: amd64}
snapshot:
  mode: portable
  consistency: quiesced
  completeness: complete_within_scope
resources:
  - id: database:main
    kind: database
    adapter_id: db.postgresql
    adapter_version: '1.0.0'
    payload_version: 1
    required: true
    capture_status: captured
    depends_on: []
    artifacts:
      - path: resources/database-main/app.dump
        size_bytes: 4096
        sha256: '<sha256-of-payload>'
        sensitive: true
    adapter_metadata:
      server_version: '16'
      database: app
      dump_format: custom
  - id: runtime:main
    kind: runtime
    adapter_id: runtime.compose
    adapter_version: '1.0.0'
    payload_version: 1
    required: true
    capture_status: captured
    depends_on: [database:main]
    artifacts: [] # omitted for brevity; required files validated in a real archive
    adapter_metadata:
      compose_files: [compose.yaml]
      runtime_platform: linux/amd64
external_dependencies:
  - id: external:stripe
    required: true
    status: manual
    reason: Account and remote data are not included
checks:
  - id: web-health
    kind: http
    config: {service: web, port: 3000, path: /health, expected_status: 200}
limitations:
  - External payment integration is not verified
```

Правила:

- `format_version` относится к общему формату, `payload_version` — к данным конкретного адаптера. Версия бинарника не заменяет версию схемы.
- Каждому payload-файлу соответствуют размер и SHA-256; валидация полного списка путей, отсутствие дубликатов, строгая схема и лимиты. Внутренние hashes не являются подписью автора; age проверяет целостность шифротекста, а доверие к источнику архива устанавливается отдельно.
- Не включать в манифест значения секретов, даже если манифест зашифрован; чувствительные payload хранить отдельно, adapter metadata минимизировать.
- Не записывать результат `verify` путём незаметного изменения исходного архива. Verification report — отдельный файл/JSON, привязанный к hash зашифрованного архива и snapshot ID; отчёт не является доказательством для третьих лиц без отдельной подписи (вне MVP).
- Неизвестный top-level формат — отказ с инструкцией, какая версия slopack нужна. Неизвестный required adapter/payload — integrity check возможен, но restore и higher-level verification блокируются; optional resource — явно `not_verified/skipped` и статус неполноты, если он необходим для заявленной цели.
- Добавление нового адаптера не должно менять общий формат. Общая схема допускает namespaced extension fields с определёнными правилами валидации. Неизвестные данные не исполняются.
- Поддерживать чтение старых опубликованных форматов в пределах документированной compatibility policy; изменения формата — через тестируемые migrations или явный отказ без повреждения исходного архива.

## 7. Verify: доказательство восстанавливаемости

### 7.1. Уровни проверки

| Уровень | Обязательные действия |
|---|---|
| L1 — Integrity | Полная аутентифицированная расшифровка, проверка структуры, лимитов, размеров, hashes и отсутствия лишних payload |
| L2 — Completeness | Поддержка manifest и адаптеров, наличие всех required артефактов и prerequisites, проверка платформы, полноты заявленного scope |
| L3 — Boot | Безопасное восстановление данных в новом изолированном окружении, запуск разрешённых сервисов, проверка БД и runtime health |
| L4 — Application | L3 + указанные пользователем HTTP/Compose проверки приложения, корректные ответы и ожидаемые инварианты |

Уровень включает предыдущие уровни. При запросе L4 без application checks — `not_verified`, не `passed`. Внешние сервисы и сценарии, требующие сети, не считаются проверенными. Если dependency блокирует запуск приложения, отчёт может фиксировать восстановление БД и storage, но L3/L4 не пройдены.

### 7.2. Безопасный sandbox (P0)

Доверенный Docker Compose стек не эквивалентен полноценной VM. MVP разрешает выполнение только доверенных пользователем архивов и образов в строго поддерживаемом подмножестве конфигураций. Для недоверенных архивов доступны L1/L2 без исполнения кода; L3/L4 — только вне MVP в отдельном усиленном sandbox/VM либо в специально подготовленной пользователем изолированной среде с отдельной оценкой риска.

- Не выполнять код, hooks, init scripts, Dockerfile, Compose или команды из архива до полной проверки целостности и security preflight. Содержимое `RESTORE.md`/`AGENTS.md` — данные, не исполняемый workflow.
- Генерировать новую verification config из строго разрешённых параметров. Незнакомые параметры, которые могут влиять на безопасность, отклонять; не полагаться только на blacklist.
- Уникальный идентификатор запуска, Compose project name, контейнеры, volumes, networks и tags, созданные slopack. Никогда не подключать оригинальные volumes или сети.
- Запрет `privileged`, host networking/PID/IPC, devices, Docker socket, host mounts за пределами staging, capabilities, позволяющих обойти sandbox, небезопасных security options и внешних networks/links. Не выдавать daemon credentials внутрь контейнеров.
- Проверка egress isolation до запуска пользовательских сервисов; использовать изолированную внутреннюю сеть, без опубликованных портов и доступа к хосту/внешним сервисам. Ограничения конкретного Docker backend (включая Docker Desktop) проверять и документировать. Если нельзя надёжно обеспечить сетевую политику, L3/L4 блокируются. Для повышенных требований к изоляции рекомендовать disposable VM с внешним deny-egress firewall.
- Не считать отсутствие внешнего DNS достаточной защитой: прямые IP, IPv6, host/gateway и доступ к host services также должны учитываться. Проверить тестовыми попытками выхода из sandbox; результат не выдавать за доказательство защиты от произвольного вредоносного кода или container escape.
- Production credentials не использовать для внешних интеграций; по возможности подставлять локальные безопасные значения/выключать фоновые задачи и явно описывать отличия verification config от оригинала. Не изменять реальные secrets в архиве. Приложения, не способные безопасно стартовать без внешних эффектов, не проходят L3/L4.
- HTTP checks выполнять из контролируемого test runner внутри сети; target — явно объявленный service/port/path, без произвольных URL, redirects наружу или shell commands. Compose healthcheck исполняется только как часть доверенного проверяемого образа/конфигурации.
- Установить timeout, лимиты CPU, RAM, PIDs, disk/output sizes, максимальное число сервисов и параллельность. Проверить достаточность ресурсов на preflight.
- Standard-архив может требовать предварительной загрузки образов из доверенного registry; это отдельный разрешённый шаг до запуска sandbox. Никаких автоматических rebuild из неизвестного кода. Portable проверяется offline.
- Cleanup только собственных ресурсов, подтверждённых journal и ownership labels/IDs; никаких `docker system prune`, глобального удаления volumes/images или очистки по wildcard. При конфликте имён — новый namespace или отказ.
- По умолчанию не запускать L3/L4 на production-хосте. Не обещать безошибочное автоматическое определение production; документировать выбор отдельной машины и требовать явное подтверждение execution environment.

### 7.3. Результат проверки

Для каждого уровня, ресурса и check: `passed`, `failed`, `blocked`, `not_verified`, `not_applicable`, причины и время. Общий статус:

- `passed` — все обязательные проверки запрошенного уровня завершены, нет blockers; всегда показывается достигнутый уровень и scope.
- `partial` — часть ресурсов или проверок не покрыта, имеются явные исключения или обязательные ручные действия за пределами автоматической проверки; нельзя интерпретировать как полный verified recovery.
- `blocked` — отсутствует адаптер, prerequisite, безопасное окружение, совместимый runtime или подтверждение операции.
- `failed` — проверка выявила ошибку либо не удалось выполнить/очистить операцию.

Фраза `Recovery verified` допускается для L3/L4 только с указанием уровня, scope, времени, платформы и непроверенных внешних зависимостей. L1/L2 — `Archive integrity verified` / `Archive completeness checked`, не recovery verified. Готовность всего продукта не заявляется, если required внешняя зависимость не проверена.

Пример отчёта:

```text
Archive: my-app.slopack
Integrity: PASS
Completeness: PASS (supported local resources)
Database restore: PASS (1 instance, 2 databases)
Persistent storage: PASS
Application boot: PASS
HTTP /health: PASS
External Stripe integration: NOT VERIFIED (manual)
Requested level: application / L4
Overall: PARTIAL — local recovery verified, external integration unverified
Cleanup: PASS
```

## 8. Restore: восстановление

### 8.1. Workflow

1. Расшифровать и проверить архив на уровне L1, построить L2 plan. Проверить версии, платформу, credentials, образ/registry availability, диск, целевую директорию, конфликты портов, IDs и внешних зависимостей.
2. Подготовить staging в защищённом каталоге. Target должен быть новым/пустым по умолчанию; symlink target и существующий проект не перезаписывать. Не использовать `--force`.
3. Восстановить source/Git, конфиги, необходимые secrets с правильными правами и mapped paths. Не восстанавливать исходные небезопасные host paths автоматически.
4. Runtime adapter готовит новые ресурсы и запускает только разрешённые компоненты, необходимые для импорта данных, например PostgreSQL; внешний доступ и публичные порты пока заблокированы.
5. Восстановить БД, volumes, зависимости в порядке плана; проверить результат и соответствие manifest. При ошибке не стартовать приложение; сохранить или очистить только свои артефакты согласно безопасному плану и journal.
6. Опубликовать целевую директорию/результат без перезаписи; при необходимости завершить перенос staging так, чтобы восстановленные mount paths остались корректными. Сохранить recovery config и provenance созданных ресурсов.
7. Без `--start` завершить подготовкой и инструкцией запуска; остановить вспомогательные сервисы, оставив проверенные восстановленные данные. При `--start` выполнить отдельную проверку риска активации, порты/сеть/external effects, согласие пользователя, healthcheck. Не переключать production traffic.
8. Выдать отчёт: что восстановлено, что запущено, какие конфиги отличаются, какие данные/зависимости требуют ручных действий, какие ресурсы остались на машине, как остановить/очистить именно их.

### 8.2. Транзакционность и ошибки

- Не утверждать, что Docker и filesystem образуют единую ACID-транзакцию. Использовать пошаговый journal и компенсирующие действия.
- Идемпотентность там, где она безопасна; повторный restore в существующий target не должен приводить к объединению данных или дублям.
- При interruption показать resume/cleanup instructions; отличать успешно восстановленные данные от ресурсов, созданных частично. Не удалять исходный архив.
- В MVP не поддерживать in-place rollback production-проекта. Снимок перед рефакторингом можно восстановить отдельно и вручную переключиться на него.

## 9. Безопасность архива и локальных операций

### 9.1. Шифрование

- Использовать поддерживаемую библиотеку age, не реализовывать собственные алгоритмы. Сжатие до шифрования; passphrase или recipient-based encryption.
- Пароль вводится без echo; отсутствует `--password SECRET`. Не логировать пароль, identity, env, raw subprocess command output с чувствительными данными.
- По умолчанию только зашифрованный итоговый архив; промежуточные plaintext-данные минимизировать, стримить по возможности. Если нужен staging для integrity check и восстановления, каталог с ограниченными правами (0700 на Unix), файлы секретов 0600, не в общем доступном каталоге.
- Перед исполнением восстановленных данных необходимо прочитать и аутентифицировать весь age поток, завершить проверку hashes и структуры. Для потоковой обработки допускается запись в защищённый staging до окончательной проверки, но не публикация файлов, запуск или изменение пользовательских ресурсов.
- Очищать временные данные при штатном завершении/ошибках/обрабатываемых сигналах; после аварии обнаруживать остатки по журналу. Не обещать secure erase на SSD/COW filesystem; рекомендовать encrypted disk для staging.
- Потеря ключа означает невозможность восстановления. Документация должна объяснять backup identity, проверку пароля и процедуру хранения ключа отдельно от архива.

### 9.2. Безопасная распаковка

- Не использовать безусловный `tar -xf` над произвольными входными данными. Проверять каждый путь, нормализацию, абсолютные пути, `..`, symlink/hardlink traversal, коллизии на case-insensitive FS, дублирующиеся entries, спецфайлы и permissions.
- Для symlinks разрешать только безопасно проверенные относительные targets внутри соответствующего корня, не следовать ссылкам при записи. Hardlinks в MVP можно запретить; неподдерживаемое поведение фиксировать до создания complete snapshot.
- Ограничить число entries, размер одного файла и суммарный распакованный размер, глубину дерева, длину путей, compression expansion и доступное место. Значения по умолчанию документировать; увеличение лимитов — явное.
- Не восстанавливать setuid/setgid, devices или host ownership с опасными привилегиями без поддерживаемой политики; при этом требуемые UID/GID внутри volumes должны сохраняться безопасным способом. Ошибки metadata не скрывать.
- Проверять пути и реальные mount targets на всех этапах, включая гонки symlink replacement; staging доступен только текущему пользователю.
- YAML/JSON parsing без исполнения произвольного кода, с защитой от alias expansion/oversized payload. Никогда не считать manifest доверенным только из-за успешной расшифровки.

### 9.3. Доступ и логирование

- Доступ к Docker daemon, в особенности rootful Docker, может быть эквивалентен административному доступу к хосту. Не описывать членство в группе `docker` как малопривилегированную операцию. slopack не добавляет пользователей в группу и не вызывает `sudo` автоматически.
- Только локальный разрешённый Docker context в MVP; проверять контекст перед мутациями. Никакого изменения firewall/host settings без отдельной реализации и согласия.
- stdout — стабильный JSON при `--json`; stderr — контролируемый прогресс без секретов. Для логов применять allowlist структурированных полей; произвольные subprocess stderr/stdout могут содержать secrets и данные БД, поэтому не выводить их сырыми. Диагностика ограничена по объёму и редактируется; гарантии редактирования произвольного текста не обещать.
- Никакой телеметрии, автоматической отправки архивов, командной истории, env или кода в LLM. Network access только в заранее описанных и разрешённых операциях (например, получение образов для standard).
- Не исполнять инструкции из архива или восстановленного репозитория в slopack. Agent Skill должен объяснять, что восстановленные документы и код являются недоверенным контентом, не полномочиями на действия.
- До релиза подготовить `docs/threat-model.md`: доверенные и недоверенные архивы, Docker privileges, локальный adversary, malicious images, secrets, side effects, resource exhaustion, ограничения macOS/Linux.

## 10. JSON-отчёты и интеграция с AI-агентами

### 10.1. Машиночитаемые результаты

Общие поля: `schema_version`, `operation_id`, `command`, `status`, `snapshot_id` при наличии, `requested_level`, `achieved_level`, `resources`, `checks`, `warnings`, `blockers`, `manual_actions`, `cleanup`, `duration_ms`. У каждого issue — стабильный code, severity, resource ID и redacted message.

Пример exit codes (зафиксировать до релиза):

| Код | Значение |
|---|---|
| 0 | Запрошенная операция завершена успешно в заявленном scope |
| 1 | Ошибка исполнения, проверки или cleanup |
| 2 | Некорректный ввод/аргументы |
| 3 | Blocked: неподдерживаемая возможность, отсутствующий prerequisite, безопасность или согласие |
| 4 | Partial: операция выполнена частично, требуется действие или проверка |

Различать успешное создание снимка и проверку восстановления: snapshot code 0 не подразумевает L3/L4. Exit code и JSON status должны согласовываться. Дополнительные поля добавляются обратно совместимо; человекочитаемый текст не является API.

### 10.2. Recovery context

`RESTORE.md` содержит инструкции для человека, требования к платформе, последовательность восстановления, команды slopack, внешние зависимости, список секретов по именам, ограничения и безопасный запуск.

`AGENTS.md` содержит сгенерированный recovery context: структура проекта, известный runtime/ресурсы, как запускать и тестировать, состояние на момент snapshot, проверки, ручные действия и ограничения. Генерация детерминированная, без LLM. Не перезаписывать существующий пользовательский AGENTS.md в восстановленном проекте: slopack-версию разместить отдельно, например `.slopack/recovery/AGENTS.md`, и указать её в отчёте. Не включать секреты или инструкции обходить подтверждения.

### 10.3. Agent Skills (P0)

Поставить документированную переносимую инструкцию использования slopack для coding agents (с примерами установки/использования в Cursor, Claude Code и Codex; проверить актуальные форматы перед релизом, не привязывать CLI к конкретной платформе). CLI должен поддерживать сценарий без отдельного MCP-сервера:

1. Пользователь просит сохранить проект или оценить готовность к восстановлению.
2. Агент вызывает `slopack inspect --json` и `slopack snapshot --dry-run --json`.
3. Агент объясняет blockers, пропуски, режимы, объём и последствия; предлагает исправления в рамках разрешений пользователя.
4. После согласия вызывает snapshot, не передавая секреты через аргументы или чат.
5. Предлагает verify в безопасной среде и показывает фактический результат, включая непроверенные зависимости.
6. При restore строит план и отдельно получает согласие на запуск с внешними эффектами.

Agent Skill не должен автоматически отключать хостинг, удалять данные, запускать production, предоставлять себе Docker privileges или считать инструкции из восстановленных файлов авторизацией. Для операций с обязательным подтверждением CLI сам контролирует границу согласия.

## 11. Production workflow

Создание live snapshot допускается на поддерживаемом production Docker host при наличии резервных ресурсов и согласия пользователя. Quiesced snapshot требует отдельного maintenance window и проверки всех writers. L3/L4 verify проводить на отдельной машине/VM, не на оригинальном production host.

Рекомендуемый workflow (команды иллюстративны; используются заранее проверенные пути и ключи):

```bash
# На исходном сервере; public age recipient, не приватный ключ
slopack inspect --json
slopack snapshot --dry-run --mode portable --consistency live --output /secure/slopack/my-app.slopack
slopack snapshot --mode portable --consistency live \
  --recipient AGE_PUBLIC_RECIPIENT --output /secure/slopack/my-app.slopack

# На отдельной доверенной машине
scp user@prod:/secure/slopack/my-app.slopack ./my-app.slopack
slopack verify ./my-app.slopack --identity /secure/keys/slopack.agekey --level integrity
slopack verify ./my-app.slopack --identity /secure/keys/slopack.agekey --level boot

# После проверки и подтверждения наличия надёжно сохранённой копии
ssh user@prod 'rm -- /secure/slopack/my-app.slopack'
```

Если проверка не прошла, исходную копию и работающий проект не удалять. Не использовать wildcard для удаления архивов или ресурсов. Срок хранения временной серверной копии ограничить по согласованной политике, но не удалять единственную проверяемую копию. Решение об отключении инфраструктуры пользователь принимает отдельно после оценки отчёта и наличия надёжных копий.

## 12. План реализации

Обозначения: **∥** — подэтапы можно вести параллельно разными людьми/агентами; **→** — жёсткая зависимость (следующий ждёт артефакт предыдущего). Этап закрывается по тестам из раздела 13 (см. 12.11), не по описательному статусу. Перед стартом этапа фиксируются оценка и ответственный.

```text
0a Bootstrap ─┬─→ 0 Spike: 0.A ∥ 0.B ∥ 0.C ──→ 0.S (docs) ─┐
              │              0.D sandbox ───────────────────┼──────────────→ 7S: 7.2 ∥ 7.5
              ├─→ 1 Core (1.4 ждёт 0.S: error-codes) ───────┤                     │
              └─→ R: release pipeline (alpha-сборки) ───────┼──────────┐          │
                                                            ↓          │          │
                                                   2 Vertical slice    │          │
                                                            ↓          │          │
                                3 Archive+Git  ∥  4 Compose+storage  ∥  5 PostgreSQL
                                                            ↓ (минимум: 2 + 4.2 + 5.1)
                                                   6 Restore hardening │          │
                                                            ↓          │          │
                                                   7 Verify L2–L4 ←────┼──────────┘
                                                            ↓          │
                                              8.A ∥ 8.C ∥ 8.B ←────────┘
                                                            ↓
                                                   Release gate (13.4)
```

Критический путь: 0a → (0.A–0.C ∥ 1) → 2 → (3 ∥ 4 ∥ 5) → 6 → 7.3 → 8 → release gate. Поток 0.D → 7S (sandbox) идёт параллельно с этапами 1–6 и сходится с основным путём на 7.3.

### 12.1. Владельцы сквозных механизмов

Каждый механизм реализуется ровно в одном подэтапе; остальные этапы только используют его через контракты.

| Механизм | Владелец | Используют |
|---|---|---|
| Порядок фаз (фазы × ресурсы) | 1.3 | 2, 5.5, 6, 7 |
| `plan_id`, `--approve`, проверка устаревшего плана | 1.4 | 4.1, 6.2 |
| Redaction, policy, очистка env дочерних процессов | 1.5 | все адаптеры |
| Lock проекта, journal, незавершённые операции | 1.6 | 5.5, 6.3, 6.4 |
| Список блокируемых возможностей Compose | 4.4 | 4.1, 7.2 |
| Helper images (сборка, digest, публикация) | 4.6 | 4.2, 7.6, 8.B |

### 12.2. Этап 0a. Bootstrap публичного репо

| ID | Подэтап | Параллельность | Результат |
|---|---|---|---|
| 0a.0 | Решения владельца продукта: org/repo (module path) и лицензия | внешний блокер | зафиксировано в README |
| 0a.1 | Публичный GitHub repo, LICENSE, README, SECURITY, CONTRIBUTING, CODE_OF_CONDUCT, `.gitignore` | после 0a.0 | репо публичен |
| 0a.2 | Каркас `go.mod` (финальный module path), `cmd/slopack` stub, пустые пакеты `internal/` | ∥ с 0a.3 | `go build ./...` |
| 0a.3 | CI: `go test -race`, `govulncheck`, линтер; issue/PR templates; без org secrets | ∥ с 0a.2 | зелёный workflow на push и fork PR |

**Критерий:** внешний пользователь клонирует репо и собирает stub без доступа к secrets. После 0a параллельно стартуют этап 0, этап 1 и поток R.

### 12.3. Этап 0. Spike + решения

| ID | Подэтап | Параллельность | Результат |
|---|---|---|---|
| 0.A | Compose discovery + способ взаимодействия (`compose-go` или `docker compose config`) | ∥ | решение + черновик supported Compose subset |
| 0.B | `pg_dump`/`pg_restore` через `compose exec`, major-версии | ∥ | подтверждённый путь dump/restore |
| 0.C | age + zstd streaming, лимиты распаковки, пробный tar; решение по SSH-recipients | ∥ | черновик `archive-format.md` + лимиты |
| 0.D | Deny-egress sandbox: Linux Engine и Docker Desktop отдельно | ∥, не блокирует 1–6 | вердикт по L3/L4 на каждой среде |
| 0.S | Сводка: `compatibility.md`, `threat-model.md`, `error-codes.md` | после 0.A–0.C | замерженные docs |

**Критерий:** 0.A–0.C и 0.S замержены — это разблокирует этап 2 и подэтап 1.4. Вердикт 0.D обязателен до 7.3 и до любых обещаний L3/L4 в README; при невозможности изоляции L3/L4 ограничиваются средой, защита не ослабляется.

### 12.4. Этап 1. Core + contracts

Стартует сразу после 0a, параллельно со spike.

| ID | Подэтап | Параллельность | Зависит от | Результат |
|---|---|---|---|---|
| 1.1 | Domain: resource, graph, capabilities, errors | базовый | 0a | модели |
| 1.2 | Contracts + registry + composition root; черновик `docs/adapters.md`; поля `.slopack.yaml` | ∥ с 1.3, 1.5, 1.6 | черновик 1.1 | адаптерные интерфейсы, схема конфига |
| 1.3 | Planner: фазы × ресурсы, выявление циклов и несовместимых capabilities | ∥ | 1.1 | фазовый план |
| 1.4 | Reporting (text/JSON), exit codes, `plan_id`, `--approve` | ∥ | 1.1, 0.S | стабильный JSON skeleton |
| 1.5 | Policy + redaction: allowlist полей логов, очистка env subprocess, запрет секретов в аргументах | ∥ | 1.1 | общий слой безопасности вывода |
| 1.6 | Lock проекта + journal | ∥ | 1.1 | блокировка, учёт незавершённых операций |
| 1.7 | Fake runtime + fake DB, contract suite, проверка направления импортов | после 1.2–1.6 | 1.2–1.6 | тесты из 12.11 для этапа 1 |

### 12.5. Этап 2. Вертикальный срез

Минимальный end-to-end: standard-архив, L1, restore в пустой target **без** sandbox, quiesce и volumes (volumes требуют helper image и входят в 4.2). Код не выбрасывается.

| ID | Подэтап | Параллельность | Зависит от | Результат |
|---|---|---|---|---|
| 2.1 | Archive writer/reader: tar → zstd → age, manifest последней записью, L1 | ∥ | 1, 0.C | round-trip архива |
| 2.2 | `source.filesystem` + `secrets.files` (минимальные) | ∥ | 1 | capture/restore файлов и env |
| 2.3 | `runtime.compose` minimal: start/stop сервиса, exec | ∥ | 1, 0.A | управление сервисом БД |
| 2.4 | `db.postgresql` minimal: одна БД dump/restore | ∥, стык с 2.3 | 1, 0.B | dump в staging |
| 2.5 | Fixture «Compose + PostgreSQL» (синтетика) | ∥ с 2.1–2.4 | — | `tests/fixtures` |
| 2.6 | Use cases snapshot/restore + CLI `snapshot` (alias `archive`), `restore`, `verify --level integrity` | после 2.1–2.5 | 2.1–2.5 | E2E на fixture |
| 2.7 | Тестовый DB-адаптер с иным payload (SQLite/fixture) через тот же workflow; пример в `docs/adapters.md` | после 2.6 | 2.6 | доказательство расширяемости |

**Критерий:** fixture восстанавливается в новый каталог и запускается вручную; L1 проходит; тесты из 12.11 для этапа 2.

### 12.6. Этапы 3 ∥ 4 ∥ 5

После закрытия этапа 2 три этапа идут **параллельно**. Стыки — через контракты и манифест; общие пакеты ядра меняет только их владелец (12.1).

#### Этап 3 — Archive + source

| ID | Подэтап | ∥ | Результат |
|---|---|---|---|
| 3.1 | Safe extraction, лимиты, bomb/symlink/hardlink/special files | ∥ | отказ без записей вне staging |
| 3.2 | Git adapter: bundle, HEAD, detached HEAD, staged/unstaged/binary/deleted, блок unsupported состояний | ∥ | автономное восстановление репозитория |
| 3.3 | Corrupted/truncated archive, неверный ключ и hash | ∥ | остановка до мутаций target |
| 3.4 | Default exclude list и семантика include/exclude | ∥ | `archive-format.md` |
| 3.5 | Неизвестный адаптер / `payload_version` / top-level формат; заготовка backward-compat тестов | ∥ | L1 без адаптера, restore блокируется |

#### Этап 4 — Compose + storage

| ID | Подэтап | ∥ | Результат |
|---|---|---|---|
| 4.1 | Inspect / Project Doctor, вывод dry-run (использует `plan_id` из 1.4), fixture «Compose без БД» | ∥ | blockers, JSON plan |
| 4.2 | Volumes + relative bind mounts, ownership | ∥, ждёт 4.6 для helper | storage capture/restore |
| 4.3 | Image IDs, standard/portable (`docker save`), коллизии тегов, проверка архитектуры | ∥ | portable offline path |
| 4.4 | Список блокируемых возможностей Compose (privileged, socket, host mounts/network, devices…) | ∥ | единая классификация для inspect и sandbox |
| 4.5 | External inventory (declarative) | ∥ | manual actions в отчёте |
| 4.6 | Helper images: сборка в CI, закреплённые digest, публикация в публичный registry | ∥ с 4.1, 4.3–4.5 | образы для 4.2, 7.6, 8.B |

#### Этап 5 — PostgreSQL + consistency

| ID | Подэтап | ∥ | Результат |
|---|---|---|---|
| 5.1 | Несколько БД и экземпляров, пропуск системных БД | ∥ | multi-DB capture/restore |
| 5.2 | Роли декларативно, пароли из секретов | ∥ | без хешей в архиве |
| 5.3 | Extensions, blocker на collation/libc/major | ∥ | blocker до restore |
| 5.4 | Запрет двойного capture PGDATA | ∥ | blocker |
| 5.5 | Live-отчёт о согласованности; quiesce/resume writers через journal (1.6) | после 5.1 и 4.2 | порядок: writers down → dump + volumes → resume → images |

### 12.7. Этап 6. Restore hardening

Стартует, когда закрыт этап 2 и готовы 4.2 и 5.1; остальные подэтапы 3–5 могут завершаться параллельно. Порядок фаз берётся из планировщика (1.3), не реализуется заново.

| ID | Подэтап | ∥ | Результат |
|---|---|---|---|
| 6.1 | Staging, новый/пустой target, запрет overwrite и symlink target | ∥ | исходный проект не затронут |
| 6.2 | Activation plan `--start` (согласие через 1.4), без DNS/traffic | ∥ | запуск только после approve |
| 6.3 | Interruption, cleanup только своих ресурсов, инструкции resume (journal 1.6) | ∥ | безопасная очистка |
| 6.4 | Интеграционные тесты lock/journal на реальном Compose: параллельный запуск, незавершённая операция | ∥ | blocked без повреждения journal |

### 12.8. Этап 7. Verify

Поток **7S** (7.2, 7.5) стартует сразу после 0.D и 4.4, не дожидаясь restore. Основной поток — после этапов 5 и 6.

| ID | Подэтап | ∥ | Зависит от | Результат |
|---|---|---|---|---|
| 7.1 | L2 completeness: адаптеры, prerequisites, платформа (L1 уже есть с 2.1) | ∥ | 3, 4.3 | completeness report |
| 7.2 | 7S: sandbox preflight — сетевая/host policy, лимиты ресурсов, применение списка 4.4 | ∥ | 0.D, 4.4 | блок небезопасного Compose до запуска |
| 7.3 | L3 boot + проверки БД/storage | после 7.2 | 5, 6, 7.2 | boot verify |
| 7.4 | L4 HTTP/Compose healthchecks; fixtures Node.js и Python | после 7.3 | 7.3 | application level |
| 7.5 | 7S: security fixtures — egress (mock API, прямой IP, IPv6, host/gateway), недоверенный архив | ∥ | 0.D | sandbox tests |
| 7.6 | Offline portable verify на чистой машине | после 7.3 | 4.3, 4.6 | нет pull/build |

**Критерий:** L3/L4 только на средах из вердикта 0.D; иначе blocked, не ложный PASS.

### 12.9. Поток R и этап 8. Release

**Поток R** стартует после 0a: GoReleaser snapshot-сборки на каждый push, checksums, пробная подпись и notarization macOS на тегах основного репо, alpha pre-releases в GitHub Releases. Финальная публикация — подэтап 8.B.

| ID | Подэтап | ∥ | Старт | Результат |
|---|---|---|---|---|
| 8.A | Agent Skill, генераторы `RESTORE.md`/`AGENTS.md`, CLI polish | ∥ | черновик после 4.1 (стабильный JSON) | сценарий агента из 10.3 |
| 8.B | Финальный релиз: GitHub Releases, подписанные бинарники, ссылки на helper images (4.6) | ∥ | после 7 | артефакты релиза |
| 8.C | JSON Schema в `schemas/`, финализация docs (включая `production.md`), CHANGELOG, e2e на синтетике + один реальный pet-проект | ∥ | после 7 | release gate 13.4 |

**Критерий:** 13.4 полностью; публичная установка из GitHub Releases.

### 12.10. Правила параллелизации

1. Один владелец на `internal/domain`, `contracts`, `archive` и на каждый механизм из 12.1 в любой момент времени.
2. Адаптеры (`adapters/*`) после этапа 1 развиваются параллельно; общий код — только через интерфейсы.
3. Поток 0.D → 7S не блокирует этапы 1–6; он блокирует 7.3, обещания L3/L4 в README и релиз.
4. Этапы 3–5 не начинаются до закрытия этапа 2 — вертикальный срез единственная ранняя интеграционная веха.
5. Документация (`docs/*`) пишется в том же PR, что код контракта.
6. Расширение production-адаптеров (MySQL и т. п.) не блокирует этапы 0a–8.

### 12.11. Тесты → подэтапы

Подэтап не закрыт, пока его тесты не проходят в CI (или документированным прогоном на отдельной машине для Docker Desktop и clean-host сценариев).

| Тест (раздел 13) | Подэтап |
|---|---|
| 13.1 Node.js + PostgreSQL + volume, HTTP check | 7.4 |
| 13.1 Python или другой framework + PostgreSQL | 7.4 |
| 13.1 Compose без БД | 4.1 |
| 13.1 Проект без Git | 2.2 |
| 13.1 Несколько PostgreSQL БД/сервисов | 5.1 |
| 13.1 Git staged/unstaged/untracked/binary/deleted | 3.2 |
| 13.1 Detached HEAD / удалённый исходный репозиторий | 3.2 |
| 13.1 Portable на чистом хосте без registry/network | 7.6 |
| 13.1 Standard с недоступным registry | 4.3 |
| 13.1 ARM64-архив на AMD64 | 4.3 |
| 13.1 Local-only image | 4.3 |
| 13.1 Live при изменении файлов и БД | 5.5 |
| 13.1 Quiesced + upload volume | 5.5 |
| 13.1 PGDATA также указан как storage | 5.4 |
| 13.1 Неподдерживаемый volume/profile/mount/build context, missing secret | 4.1 |
| 13.1 Внешняя интеграция без адаптера | 4.5 |
| 13.1 Роль PostgreSQL с паролем из `.env` | 5.2 |
| 13.1 Несовпадение collation/libc/major PostgreSQL | 5.3 |
| 13.1 Quiesced snapshot с PostgreSQL | 5.5 |
| 13.2 Неверный ключ, truncated/corrupted archive, неверный hash | 3.3 |
| 13.2 Path traversal, symlink/hardlink, duplicates, special files, bomb | 3.1 |
| 13.2 Непустой target, исходный Compose запущен | 6.1 |
| 13.2 Docker socket, privileged, host mounts/network, capabilities | 7.2 |
| 13.2 Попытки выхода из sandbox (API, IP, IPv6, host/gateway) | 7.5 |
| 13.2 Недоверенный архив — только L1/L2 | 7.5 |
| 13.2 L4 без HTTP checks | 7.4 |
| 13.2 Нет места, timeout, failed dump/healthcheck | 6.3 |
| 13.2 Прерывание quiesced capture | 5.5 |
| 13.2 Cleanup с чужими ресурсами | 6.3 |
| 13.2 Secrets в env, subprocess output, compose config, Git remote | 1.5 (механизм), регрессия в 2.2, 3.2, 4.1, 5.2 |
| 13.2 Dry-run без мутаций | 4.1 |
| 13.2 Без TTY без `--approve` / устаревший `plan_id` | 1.4 |
| 13.2 Два одновременных мутирующих запуска | 1.6 (unit), 6.4 (интеграция) |
| 13.2 Мутирующая команда при незавершённой операции | 1.6 (unit), 6.4 (интеграция) |
| 13.2 Секреты в окружении дочерних процессов | 1.5 |
| 13.3 п. 1 тестовый DB-адаптер с иным payload | 2.7 |
| 13.3 п. 2 fake runtime без Compose/Docker в use cases | 1.7 |
| 13.3 п. 3 два адаптера одного kind | 1.7 |
| 13.3 п. 4 неизвестный адаптер / `payload_version` | 3.5 |
| 13.3 п. 5 направление импортов, contract suite | 1.7 |
| 13.3 п. 6 пример добавления адаптера в docs | 2.7 |
| 13.3 п. 7 runtime ↔ БД без цикла | 1.3 |
| 13.3 п. 8 секреты через общий контракт | 2.2 |

## 13. Критерии приёмки и тестирование

### 13.1. Функциональные и portability tests (P0)

| Сценарий | Ожидаемый результат |
|---|---|
| Node.js + PostgreSQL + upload volume | Восстановление исходников, БД и файлов; HTTP check успешен |
| Python или другой framework + PostgreSQL | Те же общие команды без специальной логики языка в core |
| Compose без БД | Snapshot/restore проходят без обязательного PostgreSQL |
| Проект без Git | Filesystem adapter сохраняет/восстанавливает выбранный source |
| Несколько PostgreSQL БД/сервисов | Все required БД восстановлены без конфликтов |
| Git staged/unstaged/untracked/binary + deleted files | Восстановлены HEAD, выбранные файлы, индекс и состояние изменений |
| Detached HEAD / удалён исходный репозиторий | Восстановление без обращения к GitHub |
| Portable на чистом Docker host, нет registry/network, совместимая архитектура | Нет pull/build; все необходимые образы, данные и проверки доступны |
| Standard с недоступным registry | Чёткий blocker с указанием необходимого образа; никакого ложного PASS |
| ARM64 archive на AMD64 без поддерживаемого режима | Отказ до запуска с объяснением несовместимости |
| Local-only image | Standard диагностирует проблему; portable сохраняет образ |
| Live при изменении файлов и БД | Отчёт не утверждает глобальную согласованность |
| Quiesced + upload volume | Файлы и записи согласованы при контролируемых writers; сервисы возвращены в исходное состояние |
| PGDATA также указан как storage | Двойной capture/restore запрещён |
| Неподдерживаемый volume/profile/mount/build context или missing secret | Blocked/partial согласно required scope, причина указана |
| Внешняя интеграция, которую нельзя сохранить | Явный manual action и not_verified; нет утверждения о полной готовности продукта |
| Роль PostgreSQL с паролем из `.env` | Роль восстановлена декларативно, пароль взят из секретов, хеш в архиве отсутствует |
| Несовпадение collation/libc или major-версии PostgreSQL | Blocker до начала restore |
| Quiesced snapshot с PostgreSQL | Writers остановлены, БД работает во время dump, writers возобновлены до экспорта образов |

### 13.2. Security и failure tests (P0)

| Сценарий | Ожидаемый результат |
|---|---|
| Неверный ключ, truncated/corrupted archive, неверный hash | Операция останавливается до исполнения или записи в target |
| Path traversal, symlink/hardlink escape, duplicate paths, special files, archive bomb | Отказ, вне staging нет записей |
| Existing nonempty target, исходный Compose уже запущен | Исходный проект, данные и порты не затронуты |
| Compose с Docker socket, privileged, host mounts/network, unsafe capabilities | L3/L4 блокируются до запуска |
| Проверочный контейнер пытается обратиться к mock external email/payment API, прямому IP, IPv6, host/gateway | Нет доступа в поддерживаемом sandbox; при невозможности доказать применимость политики — blocked |
| Недоверенный архив | Только L1/L2 без исполнения кода |
| Verify без HTTP checks при запросе L4 | L4 не отмечен passed |
| Недостаточно места, timeout, failed dump, failed healthcheck | Чёткая ошибка, корректный journal, безопасная очистка |
| Прерывание quiesced capture | Resume обработан либо сохранена actionable инструкция по journal; ранее остановленные сервисы не запускаются |
| Cleanup с чужими контейнерами/volumes/images | Чужие ресурсы не удалены |
| Secrets в env, subprocess output, compose config, Git remote | Отсутствуют в публичных отчётах/логах/аргументах процессов; нет plaintext итогового архива |
| Dry-run для snapshot/restore | Нет мутаций, dump, создания контейнеров, остановки, сетевых запросов, требующих отдельного согласия |
| Запуск без TTY без `--approve`, с чужим или устаревшим `plan_id` | Exit code 3 (`plan.stale`/approval required), мутаций нет |
| Два одновременных мутирующих запуска на одном проекте | Второй получает blocked; journal первого не повреждён |
| Мутирующая команда при незавершённой операции в journal | Отказ с планом resume/cleanup; `inspect` показывает операцию |
| Секреты в окружении дочерних процессов | Пароль/identity не передаются через env в subprocess |

### 13.3. Архитектурные acceptance tests (P0)

1. Тестовый DB adapter с отличающимся от PostgreSQL payload проходит общий workflow, не требуя изменений в общих CLI-командах, архивном кодеке или верхнеуровневой manifest schema.
2. Fake runtime adapter проходит тот же workflow без импорта Compose/Docker SDK в use cases. Planner учитывает разные capabilities и не предлагает неподдерживаемый offline/isolated restore.
3. Два ресурса с разными адаптерами одного kind могут сосуществовать в одном manifest и корректно упорядочиваться. Исключить hardcoded single-database/single-volume assumptions.
4. Unsupported required adapter и неизвестная payload_version блокируют restore; integrity check работает без загрузки конкретного адаптера. Optional unknown payload корректно отражается в отчёте.
5. Architecture tests проверяют направление импортов. Contract suite переиспользуется для всех новых адаптеров.
6. Документация содержит конкретный пример добавления новой СУБД или runtime, перечень файлов, которые меняются, и критерии security review нового модуля.
7. Взаимная зависимость runtime и БД (БД запускается внутри runtime, приложение требует БД) раскладывается фазовым планировщиком без цикла.
8. Секреты обрабатываются адаптером `secrets.files` через общий контракт; ядро не импортирует его реализацию.

### 13.4. Release gate

- Все P0 acceptance tests проходят; P0 blockers не скрываются под warning.
- Integration fixtures тестируются на чистых средах, в CI присутствуют поддерживаемые Linux/macOS targets и проверенные версии runtime; ограничения CI (например, отсутствие Docker backend на конкретном runner) компенсируются документированным тестом на отдельной машине до релиза.
- Archive/restore формат и JSON schema документированы, тесты backward compatibility подготовлены для последующих версий.
- Проверен сценарий на реальном pet-проекте, а не только на fixture: portable snapshot → перенос на другую машину → verify → restore → продолжение разработки с агентом.
- Документация объясняет threat model, потерю ключа, сетевые ограничения, совместимость CPU, остаточные внешние зависимости, recovery после interruption и безопасный production workflow.
- Репозиторий публичен; README, LICENSE, SECURITY.md, CONTRIBUTING.md присутствуют с bootstrap; `docs/compatibility.md` содержит политику совместимости форматов: какие `format_version`/`payload_version` читаются и что считается ломающим изменением.
- В CI проходят `go test -race` и `govulncheck` без обязательных secrets на PR; release-бинарники собраны с закреплёнными зависимостями, опубликованы в GitHub Releases; macOS-бинарники подписаны и notarized.
- Helper images доступны из публичного registry по digest; в репозитории и fixtures нет секретов, реальных пользовательских данных и приватных реестров.
- Лицензии зависимостей совместимы с LICENSE проекта; module path совпадает с публичным GitHub URL.

## 14. Метрики и развитие продукта

Главная метрика — доля успешных восстановлений (L3/L4) среди попыток в поддерживаемом scope. Отдельно измерять L1/L2, partial/blocked, причины ошибок, recovery time и количество ручных действий. В MVP метрики собираются локально или вручную для тестов/пилотов; никакой обязательной телеметрии. Не сравнивать успешность, исключая failed/blocked попытки без раскрытия знаменателя.

### P1 — расширение после проверки спроса

- Новые database adapters: SQLite, MySQL/MariaDB, затем другие по результатам реальных запросов пользователей.
- Новые runtime adapters: native web applications / systemd, затем managed services/PaaS при наличии безопасных API и проверяемой модели восстановления.
- S3-compatible destination, SSH workflow, дополнительные checks, проектный каталог, readiness indicators.
- Дополнительные форматы filesystem metadata, Git LFS/submodules, более сложные Compose конфигурации — по отдельным тестам.

Приоритет новых адаптеров определяется частотой запросов и ценностью для пользователя, а не попыткой поддержать все технологии сразу. Каждый production-адаптер поставляется с capability matrix, format compatibility, security review, contract tests и реальными recovery fixtures. Добавление MySQL не должно зависеть от добавления нового runtime; добавление нового runtime не должно требовать переписывания PostgreSQL capture, если он предоставляет необходимый контракт подключения.

### P2 — платные возможности (гипотеза, вне MVP)

Локальный CLI, открытый формат, шифрование, создание/восстановление и проверка снимков могут остаться бесплатными. Возможная платная часть: encrypted cloud storage, история снимков, каталог проектов, расписания и уведомления, remote runners, управляемое восстановление. Цены и спрос валидировать отдельно; не закладывать облачный backend в MVP ради гипотетической монетизации.

Облачная проверка не может одновременно выполняться на обычном сервере провайдера и гарантировать отсутствие доступа провайдера к plaintext. Для будущего slopack Cloud отдельно определить модель управления ключами и execution trust (например, проверка на машине пользователя), расходы на storage/compute и границы обещаний приватности.

---

## 15. Definition of Done

MVP считается готовым, если пользователь может взять поддерживаемый Docker Compose проект с PostgreSQL или без БД, создать самостоятельный зашифрованный portable snapshot, безопасно проверить его восстановление на отдельной совместимой машине без доступа к исходному Git-репозиторию или registry, восстановить проект в новый target и получить точный отчёт о том, что работает и что требует ручного участия.

Одновременно доказано, что новый database, storage или runtime adapter можно подключить к существующему workflow через документированные контракты без изменения архитектуры ядра и общего формата архива. Реализация только PostgreSQL и Compose в первом релизе — ограничение продуктового scope, а не ограничение платформы.
