# ALX-837 — перенос .6.3b на свежий main

## Итог

Перенесены ровно три одобренных коммита. Конфликтов нет, патчи эквивалентны.
Сдача **READY**: целевые проверки зелёные, полная сборка
`go build -tags gtk3 ./...` прошла после установки системных desktop-зависимостей.
Тег соответствует Makefile/CI и выбранному GTK3/WebKitGTK 4.1. Первоначальная
проблема окружения воспроизведена на чистом main до установки (подробности ниже).
Предыдущий вывод STUCK снят; дефекта переноса не обнаружено.

Модель: OpenAI, работа через Prime Agent. Точный идентификатор модели не предоставлен
в доступном контексте; выдумывать его не стал.

## Репозиторий и коммиты

- Основной checkout: `/work/nocx-63b`.
- Рабочее дерево: `/work/nocx-63b-wt`.
- База: `f27d19832e1c2720a7bcc47a35f6e6ffefb5709b`.
- Ветка: `worker/oalo1.6.3b-rebased`.
- `fb08c3c46` → `7fd3975889740368ac0ecd70eb18589456828e37`.
- `924d680a1` → `d50c16c441731eab4f9bdcb6fda71baed95c9c9b`.
- `259a4a435` → `05130814a1bba8b8fb5f4b577965571b79165ab4` (вершина).

Развёртывание, exit 0:
```sh
git clone /work/input-63b/input-63b.bundle /work/nocx-63b
git -C /work/nocx-63b fetch /work/input-63b/input-63b.bundle refs/remotes/origin/main:refs/remotes/origin/main
git -C /work/nocx-63b worktree add /work/nocx-63b-wt -b worker/oalo1.6.3b-rebased refs/remotes/origin/main
git -C /work/nocx-63b-wt status --short
git -C /work/nocx-63b-wt rev-parse HEAD
```
Вывод HEAD совпал с базой, status был пустым. Clone предупредил о несуществующем
remote HEAD в bundle; явный worktree на origin/main создался нормально.

Прочитаны AGENTS.md, docs/vision.md, docs/architecture.md,
docs/agents/backlog.md, README.md и документация Ghostty. Дополнительных AGENTS нет.
Работал один, без субагентов. Tracker не публиковал: задача дана явно как ALX-837,
доступный bundle содержит только две указанные ссылки, push запрещён.

Перенос: `git cherry-pick fb08c3c46 924d680a1 259a4a435`.
Первая попытка exit 128: `Committer identity unknown`. Только локально настроены
`user.name=Prime Agent`, `user.email=prime-agent@localhost`, затем
`git cherry-pick --continue` (exit 0) завершил всю последовательность.
Авторы, сообщения и порядок оригинальных коммитов сохранены. Конфликтов нет;
ручных изменений исходников, констант или дополнительных коммитов нет.

## Эквивалентность

`git range-diff 874fa5bef..259a4a435 f27d19832..HEAD`, exit 0:
```text
1: fb08c3c46 = 1: 7fd397588 feat(panedriver): expose pane connection binding (nocx-oalo1.6.3)
2: 924d680a1 = 2: d50c16c44 refactor(app): consume farhelper leases for git (nocx-oalo1.6.3)
3: 259a4a435 = 3: 05130814a fix(app): restore helper observations and readopt bindings (nocx-oalo1.6.3)
```
Все три `=`, отличий нет. Ранняя попытка range-diff до настройки identity дала
exit 129 (`fatal: need two commit ranges`), поскольку новый диапазон тогда был пуст.
Окончательная сверка выше выполнена после всех трёх коммитов.

## Протокол и контракты

`internal/coordinator/handshake.go`: `const ProtocolVersion = 43`.
В testdata только `protocol-surface-v43.golden`. Эти файлы и весь `contracts/`
не отличаются от main. Выполнена команда:
```sh
git diff --exit-code f27d19832..HEAD -- contracts frontend/src/generated internal/coordinator/handshake.go ':(glob)internal/coordinator/testdata/protocol-surface-v*.golden'
```
Exit 0, вывода нет. Дополнительно прочитан diff
`git diff f27d19832..HEAD -- internal/transport/ws.go internal/transport/ws_git.go`:
там меняются комментарии, не обработчики/формы результата. В connection-client.ts
только переставлен существующий reconnectPane. Перенос меняет внутренний выбор
helper и привязки, но не добавляет метод и не меняет JSON-RPC результат.
Схемы и сгенерированные типы не нуждаются в изменениях. Golden-тест подтверждает
неизменность всего отпечатка поверхности (команда ниже).

Требуемая буквально `npm run contracts:check` из корня дала exit 1:
`Missing script: "contracts:check"`. Скрипт находится в frontend/package.json,
поэтому из корня выполнено `npm --prefix frontend run contracts:check`: exit 0,
все три генератора с `--check` прошли. Корневой package.json не изменял.

## Проверки и окружение

Все команды запускались последовательно в foreground, отдельными вызовами,
без detached-процессов. Рабочий каталог команд ниже — `/work/nocx-63b-wt`.
Go `go1.27.3 linux/amd64`, Node `v24.22.2`, npm `11.19.1`.
`gtk3` — документированный Linux build tag, не изменение кода/констант.

Первый app Git-прогон остановился при компиляции:
`bridge.h:34:10: fatal error: ghostty/vt.h: No such file or directory`.
Штатный `make vt-archives` скачал и проверил закреплённые архивы, заголовки и notices;
после подготовки тот же набор тестов прошёл. Это не повтор красного assertion:
первоначально тестовый бинарник не собирался.

`npm ci` сообщил `15 vulnerabilities (1 low, 10 moderate, 4 high)`.
Автообновление зависимостей не запускалось: оно изменило бы одобренные патчи.
Это предупреждение установки, не падение unit-теста.

Ниже приведены точные команды, коды и ключевые строки. Полные локальные журналы:
`/work/checks-63b/`. В readopt-журнале есть ожидаемые WARN негативных сценариев,
включая refusal привязки; сами сценарии PASS.

### app-git

```sh
go test -tags gtk3 -count=1 -v ./internal/app -run '^(TestOpenHoldingLease_AutoUnansweredAsksInsteadOfFallingThrough|TestOpenHoldingLease_GrantedResolvesWithoutAsking|TestOpenHoldingLease_GrantedMachineRetainsItsFingerprint|TestOpenHoldingLease_AHostWithNoRecordAsksBeforeAnythingIsInstalled|TestOpenHoldingLease_AHostRecordedHelperIsServedSilently|TestOpenHoldingLease_AHostRecordedRawNeverAsks|TestHelperConsentAskForProbeFailure_UnknownKeyAsksOnce|TestHelperConsentAskForProbeFailure_ChangedKeyAsksToo|TestHelperConsentAskForProbeFailure_AHostRecordedRawOrScriptNeverAsks|TestHelperConsentAskForProbeFailure_AHostWithNoRecordAsks|TestHelperConsentAskForProbeFailure_NonHostKeyFailureNeverAsks|TestHelperConsentAskForProbeFailure_AlreadyAnsweredFingerprintNeverAsksAgain|TestGitOpenNeverAnsweredIsBoundedRatherThanHungForever|TestBridgeLifecycleCarriesOpaqueBytesAndCloses|TestFakeLaneProviderConcurrentInstallLeasesShareOneFilesystem|TestHelperCloseHelpersForClosesOnlyTheMachine|TestHelperCloseHelpersForRefusesWhenSessionsCannotBeEnumerated|TestHelperSessionsRedialsAfterCarrierLoss|TestHostedOpenInstallsArtifactAndNamesItsGenerationOnTheLane|TestHostedOpenRefusesUnavailableArtifactWithoutInstalling|TestGitRawRefusalNamesTheFarHelperAxis|TestGitAcquiresFarHelperIndependentlyOfHostedShell|TestGitPausesOnHelperLossAndResumesAfterRefresh|TestGitLeaseContextEndsWithServingAndKeepsRequestValues|TestGitInFlightReadEndsWhenServingEnds|TestGitStartingSelectionWaitsForDecision|TestGitEndedLeaseRefusesEveryBindingCall|TestGitOpenLosingAcquiredLeaseNamesCurrentAxis|TestGitAdmittedCommitKeepsIndeterminateOnLeaseLoss|TestHostKeyPinHelperGitBridgeRefusesAnotherPooledHostKey|TestPaneHelperAxisRefreshDelegatesToRegistry|TestTheFarHelpersAxisReachesThePaneThroughTheAdapter|TestHostKeyPinHostedCarrierPinsTheExistingSessionHost|TestHostKeyPinHostedCarrierPinsTheReadoptedSessionHost)$'
```

Код выхода: 1. Журнал: `/work/checks-63b/app-git.log`.
```text
./bridge.h:34:10: fatal error: ghostty/vt.h: No such file or directory
FAIL	github.com/shady2k/nocx/internal/app [build failed]
FAIL
```

### vt-archives

```sh
make vt-archives
```

Код выхода: 0. Журнал: `/work/checks-63b/vt-archives.log`.
```text
libghostty-vt 574f5b2b48b4 verified in build/libghostty-vt
```

### app-git-ready

```sh
go test -tags gtk3 -count=1 -v ./internal/app -run '^(TestOpenHoldingLease_AutoUnansweredAsksInsteadOfFallingThrough|TestOpenHoldingLease_GrantedResolvesWithoutAsking|TestOpenHoldingLease_GrantedMachineRetainsItsFingerprint|TestOpenHoldingLease_AHostWithNoRecordAsksBeforeAnythingIsInstalled|TestOpenHoldingLease_AHostRecordedHelperIsServedSilently|TestOpenHoldingLease_AHostRecordedRawNeverAsks|TestHelperConsentAskForProbeFailure_UnknownKeyAsksOnce|TestHelperConsentAskForProbeFailure_ChangedKeyAsksToo|TestHelperConsentAskForProbeFailure_AHostRecordedRawOrScriptNeverAsks|TestHelperConsentAskForProbeFailure_AHostWithNoRecordAsks|TestHelperConsentAskForProbeFailure_NonHostKeyFailureNeverAsks|TestHelperConsentAskForProbeFailure_AlreadyAnsweredFingerprintNeverAsksAgain|TestGitOpenNeverAnsweredIsBoundedRatherThanHungForever|TestBridgeLifecycleCarriesOpaqueBytesAndCloses|TestFakeLaneProviderConcurrentInstallLeasesShareOneFilesystem|TestHelperCloseHelpersForClosesOnlyTheMachine|TestHelperCloseHelpersForRefusesWhenSessionsCannotBeEnumerated|TestHelperSessionsRedialsAfterCarrierLoss|TestHostedOpenInstallsArtifactAndNamesItsGenerationOnTheLane|TestHostedOpenRefusesUnavailableArtifactWithoutInstalling|TestGitRawRefusalNamesTheFarHelperAxis|TestGitAcquiresFarHelperIndependentlyOfHostedShell|TestGitPausesOnHelperLossAndResumesAfterRefresh|TestGitLeaseContextEndsWithServingAndKeepsRequestValues|TestGitInFlightReadEndsWhenServingEnds|TestGitStartingSelectionWaitsForDecision|TestGitEndedLeaseRefusesEveryBindingCall|TestGitOpenLosingAcquiredLeaseNamesCurrentAxis|TestGitAdmittedCommitKeepsIndeterminateOnLeaseLoss|TestHostKeyPinHelperGitBridgeRefusesAnotherPooledHostKey|TestPaneHelperAxisRefreshDelegatesToRegistry|TestTheFarHelpersAxisReachesThePaneThroughTheAdapter|TestHostKeyPinHostedCarrierPinsTheExistingSessionHost|TestHostKeyPinHostedCarrierPinsTheReadoptedSessionHost)$'
```

Код выхода: 0. Журнал: `/work/checks-63b/app-git-ready.log`.
```text
PASS
ok  	github.com/shady2k/nocx/internal/app	1.049s
```

### app-footprint

```sh
go test -tags gtk3 -count=1 -v ./internal/app -run '^TestFarHelperFootprint$'
```

Код выхода: 0. Журнал: `/work/checks-63b/app-footprint.log`.
```text
PASS
ok  	github.com/shady2k/nocx/internal/app	0.154s
```

### app-readopt

```sh
go test -tags gtk3 -count=1 -v ./internal/app -run '^(TestTB1aAGrantedMachineIsReadoptedThoughTheHostsSavedMethodIsRaw|TestTB1bStagingAReadoptionIgnoresTheHostsSavedScriptMethod|TestTB1cADeniedMachineStopsReadoptionWhateverTheHostsMethodSays|TestTB1dAnUnansweredMachineIsNotReadoptedThoughTheHostsSavedMethodIsRaw|TestAReadoptResumesTheLifecycleStreamAtTheCursorTheLastCoordinatorStored|TestAReadoptWithNoStoredCursorResumesTheLifecycleStreamAtItsHead|TestReadoptRestoresThePaneConnectionForEveryCarrier|TestAReplacingCoordinatorTakesALiveLocalSessionBackOverTheConnectionItAskedOn|TestALocalSessionAnotherCoordinatorIsHoldingIsLeftToIt|TestAReattachedPanesScreenIsReadFromTheDaemonThatHoldsIt|TestAFreshCoordinatorTakesBackTheSessionStillRunningOnItsHost|TestAReadoptedSessionAnswersItsOwnHostKeyFingerprint|TestAnUnreachableHostNeverReadsAsTheSessionBeingGone|TestAGenerationThatIsGoneIsNotTheSessionBeingGone|TestAHelperThatAnswersAndDoesNotHoldItStillProducesAbsent|TestAConnectionThatNowLeadsElsewhereIsNotAsked|TestASealedVaultIsReportedAsItselfAndNotAsAbsent|TestASessionWithNoRouteIsLeftExactlyWhereItWas|TestATransportThatRefusesLeavesTheSessionLiveAndUnadopted|TestASessionAnotherCoordinatorIsHoldingIsLeftToIt|TestASessionThatEndedWhileNocxWasAwayCarriesTheHostsExitStatus|TestAReadoptedAlreadyExitedSessionReleasesItsHelperWindow|TestConsentWithdrawnBetweenRunsStopsTheHelperBeingReached|TestConsentStandingLetsTheSameBindingBeTakenBack|TestATransportRefusingAfterTheAdoptTakesTheSessionBackOut|TestTwoSessionsOnOneHostAreBothTakenBack|TestAHostThatNeverAnswersIsBoundedAndNeverReadsAsGone|TestTheBoundDoesNotCutOffAHostThatAnswers|TestACommandRunAfterTheReturnProducesABlock|TestATakenBackPaneReportsItsIntegrationAndItsLane|TestAGenerationThatCannotHandBackTheChannelSaysSoInTheProduct|TestAConventionalSessionTakenBackSaysNothingAboutIntegration|TestTheAdoptedChannelDoesNotReplayCommandsThatAlreadyRan|TestRemoteReadoptNeedsTheLocalHelperInstalledFirst|TestStartReconcilesARemoteSessionOnlyAfterInstallingTheLocalHelper|TestReadoptedGitRefusesAnotherTrustedHostKeyAfterClientLoss|TestReconcileSessions_PreListenPassRefusesPromptlyEvenWithNPendingSessions|TestReconcileSessions_IfPresenceIsPrimedTooEarlyEachSessionCostsItsBound|TestReconcileSessions_ASessionLeftPendingIsTakenBackOnceAttachedAndUnsealed|TestReconcileSessions_APollOfShortAttemptsCatchesARawUnsealASuspendedOneMissed|TestCanceledReadoptReadinessDoesNotLeaveAStagedHelper|TestFailedReadoptDiscardsAnUnconsumedStagedHelper|TestACommandThatEndedWhileNoCoordinatorWasAttachedIsAppliedOnceOnReturn|TestACommandCrossingTwoRestartsHasEachLifecycleEventAppliedOnce|TestACursorTheHelperNoLongerHoldsSettlesTheBlockTheLostRangeCouldHaveEnded)$'
```

Код выхода: 0. Журнал: `/work/checks-63b/app-readopt.log`.
```text
PASS
ok  	github.com/shady2k/nocx/internal/app	2.225s
```

### panedriver

```sh
go test -tags gtk3 -count=1 -v ./internal/panedriver
```

Код выхода: 0. Журнал: `/work/checks-63b/panedriver.log`.
```text
PASS
ok  	github.com/shady2k/nocx/internal/panedriver	0.028s
```

### app-local-ssh-pins

```sh
go test -tags gtk3,nocx_local_ssh -count=1 -v ./internal/app -run '^(TestHostKeyPinHelperGitBridgeRefusesAnotherPooledHostKey|TestReadoptedGitRefusesAnotherTrustedHostKeyAfterClientLoss)$'
```

Код выхода: 0. Журнал: `/work/checks-63b/app-local-ssh-pins.log`.
```text
PASS
ok  	github.com/shady2k/nocx/internal/app	0.096s
```

### build

```sh
go build ./...
```

Код выхода: 1. Журнал: `/work/checks-63b/build.log`.
```text
github.com/shady2k/nocx/internal/desktopidentity: exec: "pkg-config": executable file not found in $PATH
github.com/wailsapp/wails/v3/internal/assetserver/webview: exec: "pkg-config": executable file not found in $PATH
github.com/wailsapp/wails/v3/internal/operatingsystem: exec: "pkg-config": executable file not found in $PATH
```

### vet

```sh
go vet -tags gtk3 ./internal/app ./internal/panedriver ./internal/transport
```

Код выхода: 0. Журнал: `/work/checks-63b/vet.log`.
```text
(вывода нет)
```

### frontend-install

```sh
npm --prefix frontend ci
```

Код выхода: 0. Журнал: `/work/checks-63b/frontend-install.log`.
```text
15 vulnerabilities (1 low, 10 moderate, 4 high)
```

### frontend-types

```sh
npm --prefix frontend run typecheck
```

Код выхода: 0. Журнал: `/work/checks-63b/frontend-types.log`.
```text
> nocx-frontend@0.1.0 typecheck
> tsc --noEmit -p tsconfig.json && tsc --noEmit -p tsconfig.test.json
```

### frontend-connection

```sh
npm --prefix frontend exec -- vitest run src/connection/connection-client.test.ts src/connection/connection-store.test.ts src/connection/connection-head.test.tsx --root frontend
```

Код выхода: 0. Журнал: `/work/checks-63b/frontend-connection.log`.
```text
 Test Files  3 passed (3)
      Tests  25 passed (25)
```

### contracts-root

```sh
npm run contracts:check
```

Код выхода: 1. Журнал: `/work/checks-63b/contracts-root.log`.
```text
npm error Missing script: "contracts:check"
```

### contracts-frontend

```sh
npm --prefix frontend run contracts:check
```

Код выхода: 0. Журнал: `/work/checks-63b/contracts-frontend.log`.
```text
> nocx-frontend@0.1.0 contracts:check
> node scripts/gen-operations.mjs --check && node scripts/gen-openrpc.mjs --check && node scripts/gen-contracts.mjs --check
```

### protocol-surface

```sh
go test -count=1 -v ./internal/coordinator -run '^(TestTheProtocolSurfaceGoldenMatchesTheCommittedSurface|TestTheSurfaceCommittedVersionIsParsedFromItsConstant)$'
```

Код выхода: 0. Журнал: `/work/checks-63b/protocol-surface.log`.
```text
PASS
ok  	github.com/shady2k/nocx/internal/coordinator	0.115s
```

### bundle

```sh
mkdir -p /work/out && git bundle create /work/out/63b-rebased.bundle refs/heads/worker/oalo1.6.3b-rebased refs/remotes/origin/main && git bundle verify /work/out/63b-rebased.bundle
```

Код выхода: 0. Журнал: `/work/checks-63b/bundle.log`.
```text
/work/out/63b-rebased.bundle is okay
```

## Покрытие и границы

- Прогон app-git-ready выбирает все Test-функции из helper_git*,
  git_open_never_answered_test.go и pane_helper_axis_test.go.
- Pin-тесты с build constraint nocx_local_ssh запущены отдельно с этим тегом:
  TestHostKeyPinHelperGitBridgeRefusesAnotherPooledHostKey и
  TestReadoptedGitRefusesAnotherTrustedHostKeyAfterClientLoss (direct/staged).
- app-readopt выбирает Test-функции всех session_readopt_*;
  TestReadoptRestoresThePaneConnectionForEveryCarrier прошёл все шесть вариантов,
  включая remote/staged/local-daemon и отказ привязки. Проверяет также доступ Git.
- Footprint прошёл Install/Find и все перечисленные негативные сценарии.
- panedriver проверен целиком. Vet охватывает app, panedriver и transport.
- Фронтенд: типизация production и test-кода, 3 файла/25 тестов connection зелёные.
- Первоначальный `go build ./...` — exit 1 из-за отсутствующего `pkg-config`.
  Причина устранена установкой системных пакетов; полная сборка с тегом репозитория
  `go build -tags gtk3 ./...` — exit 0. Подробности продолжения ниже.
- Полный internal/app, полный internal/transport, полный frontend, make ci-frontend,
  make ci-full, scripts/ci-*.sh, контейнеры, e2e, Playwright, Stryker и прочее
  мутационное тестирование не запускались согласно границам задания.
  Полная приёмка остаётся отдельным заданием.
- Ничего не пушил, PR не создавал, /work/input-63b не изменял.

## Артефакты

Bundle: `/work/out/63b-rebased.bundle`. Verify exit 0: `is okay`.
Содержит ровно две ссылки: новую ветку на вершине и origin/main на исходной базе.
Полная история включена. Финальный `git status --porcelain` пустой;
скачанные build-артефакты и node_modules игнорируются Git.

## Продолжение: подготовка desktop-окружения и успешная сборка

По указанию пользователя установлены системные зависимости, без изменений кода,
коммитов, сообщений или констант. Изначальная классификация проблемы бокса как
STUCK была неверной: это устранимая подготовка окружения, не дефект переноса.

### Сверка с репозиторием

- `.github/workflows/ci.yml` устанавливает `libgtk-3-dev libwebkit2gtk-4.1-dev`.
- `.github/workflows/release-build.yml` устанавливает тот же набор desktop-библиотек
  и явно указывает, что Wails v3 без `gtk3` выбирает GTK4/WebKitGTK 6.0.
- `Makefile`: `WAILS_PLATFORM_TAGS` выбирает `gtk3`, когда
  `pkg-config --exists webkit2gtk-4.1`; цель `build-ci` передаёт тег в `go build ./...`.
- README описывает GTK3/WebKitGTK 4.1 для Linux. Поэтому GTK4-пакеты не добавлялись.

### Чистая база ДО установки

```sh
git -C /work/nocx-63b worktree add --detach /work/base-63b f27d19832
cd /work/base-63b
go build ./...
```
Создание worktree: exit 0. Сборка: exit 1.
Журналы: `/work/checks-63b/base-worktree.log`,
`/work/checks-63b/base-build-before-install.log`.
Ключевой вывод:
```text
internal/desktopidentity: exec: "pkg-config": executable file not found in $PATH
wails/v3/internal/assetserver/webview: exec: "pkg-config": executable file not found in $PATH
wails/v3/internal/operatingsystem: exec: "pkg-config": executable file not found in $PATH
bridge.h:34:10: fatal error: ghostty/vt.h: No such file or directory
```
Таким образом, отсутствие pkg-config воспроизводится на неизменённом main.
В новом базовом worktree дополнительно нет скачанных заголовков Ghostty;
в рабочем дереве переноса они уже штатно подготовлены через `make vt-archives`.

### Установка пакетов

```sh
apt-get update && apt-get install -y pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev
```
Exit 0. Полный лог, включая транзитивные пакеты:
`/work/checks-63b/desktop-apt-install.log`.
Прямо установленные пакеты и версии (`dpkg-query -W`):
```text
pkg-config:amd64          1.8.1-2build1
libgtk-3-dev:amd64        3.24.41-4ubuntu1.3
libwebkit2gtk-4.1-dev     2.52.6-0ubuntu0.24.04.2
```
APT также установил необходимые транзитивные зависимости. `pkg-config --modversion
 gtk+-3.0 webkit2gtk-4.1` отвечает `3.24.41` и `2.52.6` (exit 0).

### Повторная сборка переноса

В `/work/nocx-63b-wt`:
```sh
go build ./...
```
Exit 1. Лог: `/work/checks-63b/build-after-install.log`.
Ключевые строки: `Package 'gtk4', required by 'virtual:world', not found`,
`Package 'webkitgtk-6.0', required by 'virtual:world', not found`.
Это default Wails v3 без платформенного тега, а не принятый в проекте Linux target.

Затем штатный вариант Makefile/CI:
```sh
go build -tags gtk3 ./...
```
**Exit 0**, вывода нет. Лог: `/work/checks-63b/build-after-install-gtk3.log`
(пустой вывод успешной сборки). Собрано всё дерево, включая desktop;
fallback-сборка отдельных пакетов не потребовалась.
Оба запуска и установка выполнены последовательно в foreground, без фоновых задач.
Ранее зелёные целевые тесты не менялись и повторно не запускались.

### Окончательная сверка

`git rev-parse HEAD`, `git status --porcelain`,
`git range-diff 874fa5bef..259a4a435 f27d19832..HEAD` и
`git bundle verify /work/out/63b-rebased.bundle` — exit 0.
Status пустой; range-diff снова три `=`; bundle `is okay`.
Журнал: `/work/checks-63b/final-after-desktop-setup.log`.
Вершина осталась `05130814a1bba8b8fb5f4b577965571b79165ab4`, поэтому bundle
не пересобирался. Push не выполнялся. Репозиторий input не изменялся.

READY 05130814a1bba8b8fb5f4b577965571b79165ab4
