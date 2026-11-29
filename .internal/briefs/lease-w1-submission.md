# nocx-o6qtx.2 — отмена ОТПРАВКИ до исполнения

Прочитай `AGENTS.md` целиком, прежде чем писать код. Он обязателен.
Задача: `bd show nocx-o6qtx.2` — читай ПОЛНОЕ описание и ВСЕ acceptance criteria там,
а не только этот файл. Этот файл задаёт рамки, бид задаёт содержание.

Первое действие: `pwd`. Ты работаешь ТОЛЬКО в своём дереве. Все пути относительные.

## Что уже сделано и на чём ты стоишь

`nocx-o6qtx.1` ЗАКРЫТ и лежит в main. Он довёл `requestId` брокера до lifecycle:

- `internal/transport/request_broker.go` — `RequestKind.BeforeDeliver`, карты
  `runLeases`/`runAttempts`, `bindRunAttempt(requestID, attemptID, conn)`.
- `internal/transport/ws_signal.go` — `sessionProtectedForeground` получил
  `exactAttempt func() (lifecycle.AttemptID, bool)`.
- `frontend/src/run-command.ts` — `submitAgentCommand(command, requestId)`.
- `contracts/lifecycle.submitAttempt.params.schema.json` — необязательный `requestId`.

**Второй id заводить НЕЛЬЗЯ.** id отправки — это тот же самый `requestId` брокера.
AGENTS.md, «Look for the existing answer before you write a second one». Если тебе
покажется, что нужен новый идентификатор — это сигнал остановиться и написать
`WORKER_BLOCKED`, а не завести его.

## Твои файлы — и только они

`frontend/src/run-command.ts`, `internal/transport/ws_run.go`,
`internal/transport/request_broker.go` и их тесты.

НЕ ТРОГАЙ, они за другими воркерами прямо сейчас:
`internal/transport/run_lease.go`, `ws.go`, `ws_agent.go`, `ws_readscreen.go`,
`ws_config_handlers.go`, `internal/content/effectpolicy.go`,
`internal/agenttools/registry.go`, `internal/assistant/cmdeffect.go`.
Если задача уводит тебя в любой из них — `WORKER_BLOCKED`, не редактируй.

## Как работать

TDD, красный→зелёный→рефактор. Падающий тест ПЕРВЫМ.

Ключевой тест из бида — напиши его до реализации: он блокирует рендерер
непосредственно перед записью в PTY, даёт дедлайну сработать, отпускает, и
утверждает, что команда НЕ создала свой pid-файл. Тест ждёт наблюдаемое
состояние, НИКОГДА не длительность (`sleep`, таймаут как ожидание — запрещены).

Формулировка для человека: «отправка истекла до начала исполнения». Она обязана
отличаться от терминализации СЛОВАМИ, которые человек видит. Проверь точное слово
тестом.

## Гейты — ровно эти, больше ничего

```
go build ./... && go vet ./internal/transport/
go test ./internal/transport/ -run 'Run|Lease|Broker|Submit'
gofumpt -l internal/transport/ frontend/../internal   # должно быть пусто
cd frontend && ./node_modules/.bin/tsc --noEmit && ./node_modules/.bin/vitest run src/run-command.test.ts
```

**НЕ ЗАПУСКАЙ**: `make ci`, `make ci-full`, `./scripts/ci-*.sh`,
`e2e/run-in-container.sh`, весь `go test ./...`, ничего в docker. Тяжёлые прогоны —
моя работа, не твоя. Ты параллелен другим воркерам, и общий прогон увидит их
недописанные файлы и соврёт тебе.

Если `frontend/node_modules` нет — скажи об этом в отчёте и пропусти фронтовый
гейт. НЕ коммить с `--no-verify` молча: если pre-commit падает, напиши почему.

## Коммит

Один коммит, формат из AGENTS.md, с `(nocx-o6qtx.2)` в конце заголовка. Тело —
проза, 80 колонок: что было не так, что изменилось, и ПОЧЕМУ так, а не очевидной
альтернативой. Не коммить в main, не пушить, не мерджить, не трогать беды.

## Отчёт

В конце напечатай ровно:

    WORKER_DONE::lease-submission-7fq3

и следом: изменённые файлы, какие гейты ты РЕАЛЬНО запустил и их вывод, и —
обязательно — что ты НЕ смог проверить. Молчание тут не значит «всё чисто».
Если застрял: `WORKER_BLOCKED::lease-submission-7fq3 <одна строка почему>`.
