# Pulse realtime v1

Версия контракта: **1**, backend API 0.3.0. REST остаётся источником истории и
команд; клиент не отправляет сообщения в WebSocket.

## Подключение

1. Получить user access JWT обычным login/refresh или отдельный admin JWT.
2. POST `/api/v1/realtime/tickets` либо `/api/v1/admin/realtime/tickets`,
   `Authorization: Bearer <access JWT>`; тело не требуется.
3. Ответ 201: `{"ticket":"<одноразовое значение>","expires_at":"…","url":"/api/v1/realtime"}`.
4. Открыть `wss://<API-origin>/api/v1/realtime?ticket=<ticket>` из разрешённого
   Origin. Для localhost допустим `ws://`. JWT в URL не передаётся.

Ticket привязан к principal и серверной сессии; живёт максимум 30 секунд и до
истечения access JWT, потребляется атомарно один раз. Неудачный upgrade после
потребления требует нового ticket. Неверный Origin — 403; повтор/expiry — 401.
Origin должен точно входить в `CORS_ALLOWED_ORIGINS`, включая схему и порт.
Пустой список запрещает все browser upgrades. Администратор и пользователь
получают tickets через разные маршруты, менять principal клиент не может.

## Кадр

```json
{
  "version": 1,
  "event_id": "11111111-1111-4111-8111-111111111111",
  "type": "message.created",
  "resource_id": "22222222-2222-4222-8222-222222222222",
  "conversation_id": "33333333-3333-4333-8333-333333333333",
  "sequence": 7,
  "created_at": "2026-11-15T10:00:00Z"
}
```

Это текстовый JSON frame. В нём нет текста переписки, credentials и фотографий.
`event_id` — постоянный UUID записи outbox конкретного адресата. Повторная
внешняя доставка может повторять этот UUID. Для отображения сообщений также
дедуплицируйте по message.id, упорядочивайте по sequence.

| type | resource_id | Остальные поля | Аудитория |
| --- | --- | --- | --- |
| match.created | match UUID | conversation_id | Оба участника |
| message.created | message UUID | conversation_id, sequence | Оба участника dating |
| support.message | message UUID | conversation_id, sequence | Владелец support и активные admin |
| conversation.read | conversation UUID | conversation_id, sequence, actor_id, actor_type | Участники; у support владелец и admin |
| match.closed | match UUID | conversation_id | Оба участника |
| account.changed | user UUID | — | Только этот пользователь |
| admin.notification | notification UUID | — | Только получатель |

`actor_id`/`actor_type=user|admin` есть у read-события. Sequence read-события —
монотонная прочитанная позиция этого principal; сообщения другого читателя
не изменяют собственный read state. Остальные события могут не иметь sequence.
`created_at` не заменяет sequence и не гарантирует порядок доставки.

Admin никогда не подписывается на dating-события. Заблокированному разрешены
только support, административные уведомления и изменение состояния аккаунта.
До каждой записи в сокет сервер повторно проверяет сессию и доступность события.

## Восстановление

Подключитесь к WS, временно буферизуйте события, затем запросите REST-состояние:
список диалогов с last_message/unread_count, notifications и историю известных
диалогов. Для пропущенных сообщений:

`GET /api/v1/conversations/{id}/messages?after_sequence=6&limit=50`

Ответ — сообщения с sequence > 6 в возрастающем порядке. Повторяйте с sequence
последнего полученного сообщения до пустой/неполной страницы. В этом режиме
`next_cursor` не выдаётся; cursor вместе с after_sequence запрещён. Значение 0
начинает восстановление с первого сообщения. Обычная история без after_sequence
идёт по убыванию sequence и использует next_cursor. Те же правила у admin support.

После REST примените буфер событий, удаляя дубли. Событие — сигнал перечитать
соответствующий ресурс, а не самостоятельная копия БД. При разрыве последовательности
загрузите REST catch-up. После match.closed обновите status и выключите ввод;
сервер всё равно откажет новым сообщениям. В истории остаются прежние сообщения.

При сетевом разрыве используйте backoff с jitter, например 1, 2, 4, 8, 16, 30 секунд.
При каждой попытке получайте новый ticket. После access expiry сначала refresh;
при отказе refresh нужен login. После logout/block старые соединения закрываются,
после block для поддержки нужен новый login. Unblock не восстанавливает отозванные
refresh; действующий support-сеанс после GET auth/state может снова получить full.

## Ограничения сервера

Hub/tickets находятся в памяти одного процесса, максимум 10 000 tickets и
соединений. Рестарт сбрасывает tickets и соединения, данные остаются в PostgreSQL.
Очередь сокета — 64 события; переполнение отключает медленного клиента, который
затем восстанавливается через REST. Максимум входящего кадра — 1024 байта;
application data от клиента запрещена. Ping раз в 20 секунд, timeout записи/ping
5 секунд, проверка сессии не реже раза в секунду и перед событием. На access expiry,
logout, деактивации admin и shutdown соединение закрывается. Close-frame не
гарантируется при обрыве, поэтому reconnect должен обрабатывать abnormal close.

Outbox фиксируется с бизнес-операцией. Realtime dispatch отделён от сетевой
push-доставки: медленная push-служба не задерживает WS. Неполученные кадры не
хранятся в памяти для replay — восстанавливайте состояние через REST.
