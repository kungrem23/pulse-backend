# Pulse backend

Сервер сервиса знакомств 18+: регистрация, анкеты/фото, взаимные фильтры,
входящие лайки, мэтчи, чат, поддержка и административное API. Следующий серверный
релиз подключён в `cmd/api`: локальная словарная проверка, WebSocket, уведомления,
outbox и encrypted Web Push. Frontend и service worker создаёт другая команда.

Контракты и инструкции:

- [OpenAPI 0.3.0](api/openapi.yaml) — HTTP DTO, права, ошибки и статусы операций.
- [Передача frontend-команде](docs/FRONTEND_INTEGRATION.md) — endpoints, сессии,
  blocked support, примеры, миграции, bootstrap, VAPID и браузерная интеграция.
- [Realtime v1](api/realtime-v1.md) — tickets, кадры, аудитория и REST catch-up.
- [Словарная проверка](docs/TEXT_POLICY.md) — правила, расширение и rollout scan.
- Локальные инструкции [AGENTS.md](AGENTS.md) и контекст [AI/README.md](AI/README.md)
  исключены `.gitignore` и требуют отдельной передачи на другую машину.

## Правила и устройство

Регистрация только по email/password. Возраст 18–120 обязателен при анкете,
хранится единожды в nullable users.age; даты рождения нет. City обязателен,
но не является фильтром. Пол male/female, предпочтение male/female/any.
До пяти JPEG/PNG/WebP по 10 MiB, с проверкой реального декодирования и размеров.
В API выдаются подписанные URL, приватные ключи объектов остаются на сервере.

Feed/likes/swipe используют взаимные фильтры и исключают недоступные, скрытые,
непроверенные и уже оценённые анкеты, а также всех бывших match-партнёров.
Swipe/match/conversation/outbox атомарны; пара уникальна навсегда. Сообщения
1–2000 Unicode code points, reply внутри своего диалога, повтор по client_message_id
идемпотентен. Close сохраняет историю и запрещает запись. Block сохраняет пары,
отзывает сессии и оставляет новый ограниченный login для поддержки. Admin не
имеет доступа к dating history. Текстовая проверка локальная; модерации фото нет.

HTTP → app → domain/ports; PostgreSQL/S3/push реализуют порты, конкретные
зависимости собираются в cmd/api. Новые сценарии — internal/app/release;
internal/app/identity проверяет живые user/admin sessions, internal/app/delivery
доставляет outbox. JWT/bcrypt — internal/security, tickets/hub — internal/realtime,
Web Push/SSRF — internal/push. Все SQL находятся в internal/repository/postgres.

## Настройка и запуск

Нужны Docker/Compose v2 и Go для локальных команд. `.env.example` описывает
переменные; существующий `.env` не перезаписывайте и не публикуйте. Compose читает
его для подстановки, Go на хосте самостоятельно `.env` не загружает.

DB_HOST/PORT/USER/PASSWORD/NAME/SSLMODE задаются отдельно; DATABASE_URL входной
переменной не является. В Compose DB_HOST=db, S3_ENDPOINT=http://minio:9000.
S3_PUBLIC_ENDPOINT должен быть доступен браузеру; по умолчанию localhost и
S3_PUBLISHED_PORT (9000). Readiness проверяет PostgreSQL и bucket MinIO.
Примерные credentials из .env.example предназначены только для local/test.

Перед первым запуском один раз создайте постоянные VAPID keys:

```sh
go run ./cmd/vapid-keygen /private/path/pulse-vapid.env
```

Команда пишет новый файл с правами 0600, не печатает ключи и не перезаписывает
существующий. Без вывода содержимого загрузите VAPID_PUBLIC_KEY/VAPID_PRIVATE_KEY
в окружение или свой secret manager; задайте VAPID_SUBJECT (mailto:contact либо
HTTPS contact URL). Не добавляйте сгенерированный файл в Git. Некорректная VAPID
конфигурация останавливает запуск. Ключи сохраняются между перезапусками.

CORS_ALLOWED_ORIGINS — точные HTTP(S) origins через запятую, например
http://localhost:5173; без wildcard/credentials. Этот же список разрешает WS
Origin; пустой список запрещает browser WS. Для удалённого браузера нужны HTTPS/WSS.
Auth limiter локален для процесса/IP: defaults 30 запросов/минуту на auth-маршрут,
100000 ключей; переменные AUTH_RATE_LIMIT_*. X-Forwarded-For не считается доверенным.
За proxy клиенты делят бюджет IP proxy до отдельной настройки доверенных адресов.

```sh
docker compose up --build --detach
curl --fail http://localhost:8080/health/live
curl --fail http://localhost:8080/health/ready
```

API — localhost:8080, PostgreSQL — localhost:5432, S3 — localhost:9000, MinIO Console —
localhost:9001. db-schema/minio-init должны завершиться с кодом 0. Остановка с
сохранением данных: `docker compose down`. При запуске не удаляйте volumes.

Bootstrap admin на явно выбранной DB_* базе:
`go run ./cmd/admin-bootstrap operator`. Пароль передаётся через stdin, не аргумент
команды; пример скрытого ввода для zsh приведён в FRONTEND_INTEGRATION. Admin login,
refresh/logout используют отдельные реальные серверные sessions.

## Миграции и прежний volume

Пустая база: initial_001 → decisions_002 → profile_age_003 → next_release_004.
Compose initdb применяет файлы только к новому пустому volume; db-schema требует
все четыре версии и таблицы нового релиза. Исторические миграции не переписываются.
Непустую legacy bigint-базу decisions_002 по-прежнему отклоняет: нужен отдельный
согласованный перенос, guard не обходить.

Для существующей UUID-базы с первыми тремя версиями подготовьте резервную копию,
явно выберите подключение и остановите старые процессы записи. Однократно примените
только новую миграцию, например для выбранной Compose-БД:

```sh
docker compose exec -T db sh -c 'exec psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' < migrations/next_release_004.sql
```

Она сохраняет существующие записи и создаёт один dating conversation на каждый
active/closed match без событий новых мэтчей. Сверка полноты/backfill и порядок
включения — в FRONTEND_INTEGRATION. Если profile_age_003 ещё отсутствует, сначала
примените её отдельно; повторно применённые версии не запускать.

При запуске backend выполняет возобновляемый scan анкет по текущему словарю,
сохраняя тексты/аккаунты/admin_hidden. Непроверенные анкеты не публикуются.
Явная команда — `go run ./cmd/profile-scan` с заранее выбранными DB_*.
Общего migration runner, deployment, CI, мониторинга и down-миграций нет.

## Проверки и границы приёмки

```sh
gofmt -w cmd internal
go test ./...
go vet ./...
docker compose config --quiet
docker compose -f docker-compose.yml -f docker-compose.test.yml config --quiet
python3 scripts/verify-next-release.py
git diff --check
```

verify-next-release создаёт свои PostgreSQL/MinIO и volumes со случайными именами
и свободными фиксированными портами. Выполняет полный race/integration и затем
отдельный настоящий cmd/api + restart PostgreSQL/MinIO. Проверяются сообщения,
фото, ограничения и восстановление outbox; finally удаляет только свои ресурсы.
Migrations проверяются и на непустой UUID-базе, включая повтор backfill.

Для ручного запуска PostgreSQL tests требуется PULSE_TEST_DATABASE_URL отдельного
сервера с правом CREATE DATABASE. Для tagged S3 tests нужны S3_* изолированного
MinIO с существующим bucket. Без настроек эти тесты пропускаются; используйте
указанный script, чтобы проверки действительно выполнились. Дополнительный
scripts/verify-environment.sh проверяет изолированный Compose build/runtime,
health, MinIO failure/recovery, SQL-инварианты и legacy guard.

Push проверен на уровне серверного encrypted протокола/fake push-службы,
повторов, lease, истёкших подписок и SSRF. Реальная браузерная доставка,
service worker, notificationclick и desktop frontend QA требуют совместной
приёмки с frontend-командой. Браузерная доставка пока не объявлена проверенной.
Цели скорости карточки/онбординга на пользовательском стенде не измерены.
