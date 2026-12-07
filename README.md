# Pulse backend

Сервер сервиса знакомств 18+: регистрация, анкеты и фотографии, взаимные фильтры,
входящие лайки, мэтчи, чат, поддержка и административное API. В `cmd/api` также
подключены словарная проверка анкет, WebSocket, уведомления и Web Push.

Контракты и инструкции:

- [OpenAPI 0.3.0](api/openapi.yaml) — HTTP DTO, права, ошибки и статусы операций.
- [Realtime v1](api/realtime-v1.md) — tickets, кадры, аудитория и REST catch-up.

## Правила и устройство

Регистрация требует только email и пароль. Целочисленный возраст 18–120
обязателен при заполнении анкеты и хранится только в `users.age`; даты рождения нет.
При регистрации `users.age` остаётся `NULL`. City обязателен,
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

## Локальный запуск через Docker Compose

Выполняйте команды из `pulse-backend`, не из родительского каталога. Нужны
Docker с Compose v2 и Go для генерации ключей. При первом запуске подготовьте
`.env` и ключи VAPID. Если файлы уже есть, команды их не перезапишут:

```sh
test -e .env || cp .env.example .env
mkdir -p "$HOME/.config/pulse"
test -e "$HOME/.config/pulse/vapid.env" || go run ./cmd/vapid-keygen "$HOME/.config/pulse/vapid.env"
```

Запустите бэкенд вместе с PostgreSQL и MinIO. Если используете существующую БД,
сначала проверьте раздел [«Миграции и прежний volume»](#миграции-и-прежний-volume).

```sh
VAPID_SUBJECT=mailto:dev@example.com CORS_ALLOWED_ORIGINS=http://localhost:5173 \
  docker compose --env-file .env --env-file "$HOME/.config/pulse/vapid.env" \
  up -d --build backend
```

Файл VAPID не добавляйте в Git и не пересоздавайте между запусками. Для локальной
работы `mailto:dev@example.com` достаточно; вне локального стенда укажите рабочий
контакт `mailto:…` или HTTPS-адрес. Без корректной конфигурации VAPID бэкенд не стартует.

Дождитесь, пока `db-schema` и `minio-init` завершатся с кодом `0`, затем проверьте:

```sh
curl --fail http://localhost:8080/health/ready
```

API доступен на `http://localhost:8080/api/v1`, PostgreSQL — на `localhost:5432`,
S3 — на `localhost:9000`, консоль MinIO — на `http://localhost:9001`.
Фронт запускается отдельно через Compose из `pulse-frontend` и открывается
по `http://localhost:5173`. Логи бэкенда: `docker compose logs -f backend`.
Остановка с сохранением данных: `docker compose down` (без `-v`).

### Настройки подключения

`.env.example` содержит локальные настройки. Compose читает `.env` для подстановки,
а Go на хосте не загружает его автоматически. В Compose `DB_HOST=db` и
`S3_ENDPOINT=http://minio:9000`. `S3_PUBLIC_ENDPOINT` должен быть доступен браузеру
для загрузки фотографий; по умолчанию это `http://localhost:9000`.
`/health/ready` проверяет PostgreSQL и бакет MinIO.

`CORS_ALLOWED_ORIGINS` принимает точные HTTP(S) origins через запятую и применяется
к HTTP и WebSocket. Локальный Compose по умолчанию разрешает `http://localhost:5173`.
Явно пустое значение запрещает кросс-доменные запросы и браузерные WebSocket.
Если меняете адрес фронта, укажите его в CORS; вне локального стенда используйте HTTPS/WSS.
Лимит авторизации — 30 запросов в минуту на маршрут и IP по умолчанию, настройки
`AUTH_RATE_LIMIT_*`. За прокси клиенты делят бюджет его IP.

Bootstrap admin на явно выбранной DB_* базе:
`go run ./cmd/admin-bootstrap operator`. Пароль передаётся через stdin, не аргумент
команды; используйте скрытый ввод, чтобы пароль не попал в историю терминала. Admin login,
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
active/closed match без событий новых мэтчей. Перед запуском проверьте, что у
каждой существующей пары есть ровно один диалог. Если profile_age_003 ещё отсутствует, сначала
примените её отдельно; повторно применённые версии не запускать.

При запуске backend выполняет возобновляемый scan анкет по текущему словарю,
сохраняя тексты/аккаунты/admin_hidden. Непроверенные анкеты не публикуются.
Явная команда — `go run ./cmd/profile-scan` с заранее выбранными DB_*.
Общего инструмента миграций, автоматического деплоя, мониторинга и down-миграций нет.

## CI/CD и Docker-образы

[GitHub Actions](.github/workflows/ci-cd.yml) проверяет PR и push в `main` и
`develop`: форматирование Go, тесты, `go vet`, Compose, интеграционные тесты
с отдельными PostgreSQL и MinIO и сборку Docker-образа. Только после успешного
push в `main` workflow публикует в GitHub Container Registry (GHCR) образ
`ghcr.io/kungrem23/pulse-backend` с тегами `latest` и `sha-<полный SHA коммита>`.
Публикация использует встроенный `GITHUB_TOKEN` с правом `packages: write`.
Если пакет уже создан отдельно, в его настройках нужно дать этому репозиторию
доступ на запись.

Сервер автоматически не обновляется. На настроенном стенде для ручного
обновления укажите `PULSE_BACKEND_IMAGE=ghcr.io/kungrem23/pulse-backend:sha-<полный SHA коммита>`
в серверном `.env` и подставьте нужный тег. Если пакет приватный, сначала
войдите в GHCR с учётными данными, у которых есть право чтения пакета.
Команда из `pulse-backend`:

```sh
docker compose --env-file .env --env-file "$HOME/.config/pulse/vapid.env" \
  up -d --no-build --pull always backend
curl --fail http://localhost:8080/health/ready
```

Для этой команды `VAPID_SUBJECT`, адрес фронта и остальные настройки стенда
должны быть заданы в `.env` или в окружении. Если новый образ требует миграцию,
перед обновлением проверьте раздел [о миграциях](#миграции-и-прежний-volume):
CI/CD не применяет SQL к рабочей базе.

## Проверки и границы приёмки

```sh
gofmt -l cmd internal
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

Для PostgreSQL-тестов задайте `PULSE_TEST_DATABASE_URL` отдельного сервера с правом
`CREATE DATABASE`, иначе они пропускаются. Для прогона с тегом `integration`
задайте также `S3_*` изолированного MinIO с существующим бакетом; скрипт
`verify-next-release.py` поднимает и настраивает оба сервиса сам. Дополнительный
scripts/verify-environment.sh проверяет изолированный Compose build/runtime,
health, MinIO failure/recovery, SQL-инварианты и legacy guard.

Push проверен на уровне серверного encrypted протокола/fake push-службы,
повторов, lease, истёкших подписок и SSRF. Реальная браузерная доставка,
service worker, notificationclick и desktop frontend QA требуют совместной
приёмки с frontend-командой. Браузерная доставка пока не объявлена проверенной.
Цели скорости карточки/онбординга на пользовательском стенде не измерены.
