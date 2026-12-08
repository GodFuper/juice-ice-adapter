# Анализ телеметрии и логов E2E-прогонов (`juice-ice-adapter` vs `faf-ice-adapter.jar`)

Отчёт составлен на основе артефактов в [`tests/e2e/results/`](results/):
- [`CompatJuiceJuiceDirect.jsonl`](results/CompatJuiceJuiceDirect.jsonl)
- [`CompatJuiceJuiceRelay.jsonl`](results/CompatJuiceJuiceRelay.jsonl)
- [`CompatJarJuiceDirect.jsonl`](results/CompatJarJuiceDirect.jsonl)
- [`CompatJarJuiceRelay.jsonl`](results/CompatJarJuiceRelay.jsonl)
- [`RealGameJarVsJuice.jsonl`](results/RealGameJarVsJuice.jsonl)
- [`realgame-1-jar.log`](results/realgame-1-jar.log)
- [`realgame-2-juice.log`](results/realgame-2-juice.log)

---

## 1. Сводная таблица всех прогонов

> **Примечания по метрикам:**
> - В сценариях `Compat*` (`compat_test.go`) `t_ms` измеряется от старта теста до записи `summary` **включая 5000 мс** удержания стабильного UDP-трафика после перехода обоих `FakeGame` в `Launching`. Таким образом, чистое время до установления рабочего UDP-линка составляет `t_ms − 5000 мс`.
> - Поле `AvgRtt` в `udp_metrics` хранится в **наносекундах** (`time.Duration`), а `a_avg_rtt_us` / `b_avg_rtt_us` в `summary` — в **микросекундах**.
> - `prelink`-пакеты вычисляются как `Sent − Acked` (пинг-пакеты, отправленные с шагом ~100 мс до прихода первого `A`-ответа; при первом подтверждении `FakeGame` устанавливает `Up = true` и очищает более старые записи из `inflight`, поэтому они не попадают в `Lost`).

| Сценарий | Адаптеры (`uid=1` ↔ `uid=2`) | Режим (`force_relay`) | Общее время `t_ms`, мс | Время до линка (`t_ms - 5000`), мс | `Sent` (P1 / P2) | `Acked` (P1 / P2) | `Lost` (P1 / P2) | `Heard` (P1 / P2) | `prelink` (`Sent - Acked`) | Средний RTT, мкс (мс) |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|---|
| `CompatJuiceJuiceDirect` | `juice` ↔ `juice` | Direct (`false`) | 5 879 | 879 | 52 / 51 | 51 / 51 | 0 / 0 | 51 / 52 | **1 / 0** | P1: **165 мкс** (0.165 мс)<br>P2: **109 мкс** (0.109 мс) |
| `CompatJuiceJuiceRelay` | `juice` ↔ `juice` | Relay (`true`) | 6 072 | 1 072 | 53 / 53 | 51 / 51 | 0 / 0 | 52 / 51 | **2 / 2** | P1: **129 мкс** (0.130 мс)<br>P2: **226 мкс** (0.227 мс) |
| `CompatJarJuiceDirect` | `jar` ↔ `juice` | Direct (`false`) | 19 246 | 14 246 | 178 / 178 | 51 / 51 | 0 / 0 | 51 / 109 | **127 / 127** | P1: **815 мкс** (0.815 мс)<br>P2: **1 015 мкс** (1.016 мс) |
| `CompatJarJuiceRelay` | `jar` ↔ `juice` | Relay (`true`) | 19 304 | 14 304 | 179 / 178 | 51 / 51 | 0 / 0 | 51 / 108 | **128 / 127** | P1: **1 759 мкс** (1.760 мс)<br>P2: **2 032 мкс** (2.033 мс) |
| `RealGameJarVsJuice` | `jar` (`Alpha`) ↔ `juice` (`Bravo`) | Реальная игра (`main_x64.exe`), Direct | 41 428 | ~14 227–14 337 (до `connected`/`EstablishedPeer`), 21 274–21 300 (до `Launching`) | — | — | 0 десинков | — | — | Симуляция: 10 с (`Game time: 00:00:10`, `Session time: 00:00:31`), удержание `hold_seconds: 20` |

---

## 2. Сравнение `juice` ↔ `juice` и `jar` ↔ `juice` (`direct` и `--force-relay`)

### 2.1. Время установления соединения (~5.9–6.1 с vs ~19.2–19.3 с)

1. **Общая длительность и время до линка:**
   - Пара `juice ↔ juice` завершает сценарий за **5 879 мс** (`direct`) и **6 072 мс** (`--force-relay`). За вычетом 5 000 мс фазы удержания трафика, соединение устанавливается за **~0.88 с** (`direct`) и **~1.07 с** (`relay`).
   - Пара `jar ↔ juice` завершает сценарий за **19 246 мс** (`direct`) и **19 304 мс** (`--force-relay`). За вычетом 5 000 мс удержания трафика, на установление соединения уходит **~14.25–14.30 с** — в **~13.3–16.2 раза дольше** по времени фазы подключения (и в **~3.2 раза дольше** по полному времени теста).

2. **Причина задержки у `faf-ice-adapter.jar` (`prelink` ~127–128 пакетов при `Acked = 51`):**
   - В `CompatJarJuiceDirect` и `CompatJarJuiceRelay` оба эмулятора `FakeGame` успевают отправить **178–179** UDP-пингов, но подтверждаются только **51** из них (ровно 5 секунд × ~10 пакетов/с после поднятия линка). Разница `Sent − Acked = 127–128` пакетов соответствует **~12.7–12.8 секундам** ожидания в состоянии `prelink`, пока ICE-канал не перешёл в `Up = true`.
   - Причина подтверждается снимками `status` в `RealGameJarVsJuice.jsonl`: у `jar` (`uid=1`) поле `ice_servers_size` равно **`3`**, тогда как у `juice` (`uid=2`) — **`0`**. Java-адаптер (`ice4j`) по умолчанию опрашивает **3 встроенных публичных STUN-сервера** (и/или ждёт их таймаутов/сбора кандидатов), проходя фазы `new -> awaitingCandidates -> disconnected -> gathering -> connected`. Пока `ice4j` не завершит сбор и не перейдёт в рабочую пару кандидатов, UDP-трафик не проходит в обоих направлениях.
   - Примечательная асимметрия в `Heard`: в обоих прогонах `jar ↔ juice` сторона `juice` (`uid=2`) получила **`109` (`direct`) / `108` (`relay`)** пакетов, тогда как `jar` (`uid=1`) — ровно **`51`**. Это означает, что `juice` начинает принимать UDP-пакеты от `jar` раньше (на ~5.7–5.8 с), но обратный путь через `jar` (или регистрация `EstablishedPeer`/маршрута) становится двусторонне проходимым только после полного переключения состояния `jar`, после чего оба эмулятора фиксируют ровно по `51` `Acked` за 5-секундный интервал.
   - Для сравнения, в `juice ↔ juice` (`CompatJuiceJuiceDirect` / `Relay`) `prelink` составляет всего **0–2 пакета** (~0–200 мс), поскольку `libjuice` мгновенно собирает `host`-кандидаты (или локальные TURN-кандидаты в `--force-relay`) и выполняет связку без ожидания внешних STUN-серверов.

### 2.2. Сравнение RTT (~0.11–0.23 мс vs ~0.82–2.03 мс)

| Метрика RTT | `juice ↔ juice` (Direct) | `jar ↔ juice` (Direct) | Отношение (`jar` / `juice`) | `juice ↔ juice` (Relay) | `jar ↔ juice` (Relay) | Отношение (`jar` / `juice`) |
|---|---:|---:|---:|---:|---:|---:|
| P1 (`uid=1`) `AvgRtt` | 165.001 мкс (0.165 мс) | 815.082 мкс (0.815 мс) | **4.94×** | 129.537 мкс (0.130 мс) | 1 759.590 мкс (1.760 мс) | **13.58×** |
| P2 (`uid=2`) `AvgRtt` | 109.180 мкс (0.109 мс) | 1 015.649 мкс (1.016 мс) | **9.30×** | 226.701 мкс (0.227 мс) | 2 032.639 мкс (2.033 мс) | **8.97×** |

- **Direct-режим:** у `juice ↔ juice` средний RTT на loopback составляет **0.109–0.165 мс**, тогда как присутствие `faf-ice-adapter.jar` в цепочке поднимает RTT до **0.815–1.016 мс** (в **5–9 раз** выше).
- **Relay-режим (`--force-relay`):** локальный TURN-сервер добавляет накладные расходы обеим конфигурациям, но для `juice ↔ juice` RTT остаётся на уровне **0.130–0.227 мс**, тогда как для `jar ↔ juice` вырастает до **1.760–2.033 мс** (в **9–13.6 раз** выше).
- Нативный C++ data plane в `juice-ice-adapter` (`libjuice` + прямая пересылка UDP-сокетов) практически не вносит задержки даже при прохождении через локальный TURN, в отличие от JVM + `ice4j` + Java NIO/потоковой обработки пакетов в `jar`.

---

## 3. Детальный таймлайн реального матча `RealGameJarVsJuice`

В тесте участвуют два реальных клиента `main_x64.exe` (карта `SCMP_009`):
- **Player 1 (`uid=1`, `Alpha`)**: `faf-ice-adapter.jar` (`version: SNAPSHOT`, `rpc_port: 51407`, `gpgnet_port: 51408`, `lobby_port: 39753`, `ice_servers_size: 3`).
- **Player 2 (`uid=2`, `Bravo`)**: `juice-ice-adapter` (`rpc_port: 51416`, `gpgnet_port: 51417`, `lobby_port: 56960`, `ice_servers_size: 0`, `force_relay: false`).

### 3.1. Хронология ключевых событий (`RealGameJarVsJuice.jsonl`)

| `t_ms`, мс | Игрок / Адаптер | Тип события | Детали и значения |
|---:|---|---|---|
| **1 270** | P1 (`jar`) | `gpgnet` | `GameState: ["Idle"]` |
| **1 331** | P2 (`juice`) | `gpgnet` | `GameState: ["Idle"]` |
| **1 335** | P1 (`jar`) | `gpgnet` | `GameState: ["Lobby"]` (+65 мс от `Idle`) |
| **1 344** | P2 (`juice`) | `gpgnet` | `GameState: ["Lobby"]` (+13 мс от `Idle`) |
| **1 534** | P1 (`jar`) | `gpgnet` | `LaunchStatus: ["Hosting"]` |
| **1 542** | P1 (`jar`) | `gpgnet` | `LaunchStatus: ["Missing local peers"]` (1-е из 7 сообщений) |
| **1 573** | P2 (`juice`) | `ice_state` | `[2, 1, "New"]` → `[2, 1, "Checking"]` |
| **1 714** | P1 / P2 | `status` | `jar`: `state="new"`, `connected=false`; `juice`: `state="Checking"`, `connected=false` |
| **3 039** | P2 (`juice`) | `ice_state` / `connected` | `ice_state: "Connected"` → `connected: true (remote=1)` → `ice_state: "Completed"` (первичная связка за **1 466 мс** от `Checking`) |
| **3 542 – 13 570** | P1 (`jar`) | `gpgnet` | Повторяющиеся `LaunchStatus: ["Missing local peers"]` каждые ~2 с (`3542`, `5548`, `7554`, `9560`, `11565`, `13570` мс — всего 7 раз) |
| **3 729** | P1 (`jar`) | `status` | `jar`: `state="awaitingCandidates"`, `connected=false`; `juice`: `state="Completed"`, `connected=true` |
| **8 026** | P1 (`jar`) | `connected` | `connected: false (remote=2)` |
| **9 777** | P1 (`jar`) | `status` | `jar`: `state="disconnected"`, `connected=false` |
| **13 808** | P1 (`jar`) | `status` | `jar`: `state="gathering"`, `connected=false` |
| **14 161** | P2 (`juice`) | `connected` / `ice_state` | Сброс при обновлении ICE от `jar`: `connected: false` → `ice_state: "New"` → `ice_state: "Checking"` |
| **14 166** | P2 (`juice`) | `ice_state` / `connected` | `ice_state: "Connected"`, `connected: true (remote=1)` (**5 мс** от `Checking`!) |
| **14 182** | P2 (`juice`) | `ice_state` | `ice_state: "Completed"` |
| **14 227** | P1 (`jar`) | `connected` | `connected: true (remote=2)` |
| **14 304** | P2 (`juice`) | `gpgnet` | `EstablishedPeer: ["1"]` |
| **14 309** | P1 (`jar`) / P2 (`juice`) | `gpgnet` | `jar`: `PlayerOption` (Team/Army/StartSpot/Faction для uid 1 и 2); `juice`: `LaunchStatus: ["Ready"]` |
| **14 337** | P1 (`jar`) | `gpgnet` | `EstablishedPeer: ["2"]` |
| **15 577** | P1 (`jar`) | `gpgnet` | `LaunchStatus: ["Ready"]` (далее раз в ~2 с у обоих: `16314`, `17582`, `18321`, `19587`, `20326`) |
| **15 826** | P1 (`jar`) | `status` | `state="connected"`, `connected=true`, `loc_cand_type="host"` (`192.168.1.198:6263/udp`), `rem_cand_type="prflx"`, `time_to_connected=-1.0` |
| **21 274** | P1 (`jar`) | `gpgnet` | `GameState: ["Launching"]` |
| **21 300** | P2 (`juice`) | `gpgnet` | `GameState: ["Launching"]` (+26 мс относительно P1) |
| **21 312** | P1 (`jar`) | `gpgnet` | `BottleneckCleared` |
| **21 338** | P2 (`juice`) | `gpgnet` | `BottleneckCleared` (+26 мс относительно P1) |
| **40 000** | P1 / P2 | `status` | Финальный снимок: оба в `game_state="Launching"`, `connected=true` |
| **41 428** | — | `summary` | `game_a="main_x64.exe"`, `game_b="main_x64.exe"`, `hold_seconds=20`, `launched=true` |

### 3.2. Сравнение поведения `jar` (Player 1) и `juice` (Player 2) в одном матче

1. **Асимметрия фазы подключения (~14.2 с ожидания `jar`):**
   - `juice` (`Bravo`) перешёл в `Checking` в **1 573 мс** и впервые достиг `Completed` уже в **3 039 мс** (~1.47 с).
   - `jar` (`Alpha`) из-за работы `ice4j` с тремя внешними STUN-серверами (`ice_servers_size: 3`) застрял на **~12.5 секунд** в цепочке состояний `new (1714)` → `awaitingCandidates (3729)` → `connected=false (8026)` → `disconnected (9777)` → `gathering (13808)`. Всё это время игра `Alpha` слала `LaunchStatus: Missing local peers` (7 раз).
   - Когда `jar` в районе **13 808–14 161 мс** инициировал/обновил ICE-сессию, `juice` корректно пересоздал/сбросил соединение (`14 161 мс`: `connected=false`, `New -> Checking`) и за **5 мс** (`14 166 мс`) повторно вышел на `Connected`, а в `14 182 мс` — на `Completed`. Сразу следом (`14 227 мс`) `jar` зафиксировал `connected=true` с парой кандидатов `host (192.168.1.198:6263/udp)` ↔ `prflx`.

2. **Синхронизация лобби и запуск симуляции (данные из [`realgame-1-jar.log`](results/realgame-1-jar.log) и [`realgame-2-juice.log`](results/realgame-2-juice.log)):**
   - Оба процесса `main_x64.exe` открыли свои игровые UDP-порты и подключились друг к другу через локальные прокси-порты адаптеров:
     - `Alpha` (`jar`): `CreateLobby UDP 39753 Alpha 1` (строка 817), `ConnectToPeer 127.0.0.1:56961 Bravo 2` (строка 843), `LOBBY: "Bravo" [User:56961, uid=2] has established connections to: 1` (строка 922), `GpgNetSend EstablishedPeer 2` (строка 923).
     - `Bravo` (`juice`): `CreateLobby UDP 56960 Bravo 2` (строка 817), `JoinGame 127.0.0.1:56962 false Alpha 1` (строка 827), `LOBBY: "Alpha" [User:56962, uid=1] has established connections to: 2` (строка 841), `GpgNetSend EstablishedPeer 1` (строка 842).
   - От момента `EstablishedPeer` (`14 304 / 14 337 мс`) до синхронного перехода в `GameState: Launching` (`21 274 / 21 300 мс`) прошло **~6.97 с** (инициализация опций игроков, обмен `LaunchStatus: Ready` и загрузка карты).
   - Оба клиента отработали **10 секунд реальной симуляции** (`Session time: 00:00:31`, `Game time: 00:00:10`, Heap `199.2M` у P1 и `198.6M` у P2) без единого десинка (`sim_DesyncDump` не срабатывал) и без обрывов связи.
   - Единственное расхождение в завершении логов: в конце [`realgame-1-jar.log`](results/realgame-1-jar.log#L2134) (строка 2134) зафиксировано предупреждение:
     `warning: GPGNET: Ignoring unknown gpg.net command "ConnectionShutdown".`
     (при вызове `quit` / закрытии `jar`), тогда как в [`realgame-2-juice.log`](results/realgame-2-juice.log) подобных предупреждений нет.

---

## 4. Рекомендации по визуализации и возможные улучшения

### 4.1. Какие графики построить из `.jsonl`

1. **Таймлайн состояний (Gantt / Swimlane Timeline) для `RealGameJarVsJuice.jsonl`:**
   - Две дорожки: `uid=1 (jar)` и `uid=2 (juice)` по оси `t_ms` (0–42 000 мс).
   - Цветовые полосы для `GameState` (`Idle`, `Lobby`, `Launching`) и `ice_state` (`New`, `Checking`, `Connected`, `Completed` для `juice`; `new`, `awaitingCandidates`, `disconnected`, `gathering`, `connected` из `status` для `jar`).
   - Маркеры точечных событий: `LaunchStatus` (`Missing local peers` vs `Ready`), `connected=true/false`, `EstablishedPeer`, `BottleneckCleared`. Такой график наглядно покажет 12.5-секундный «застой» `jar` и быстрый переконнект `juice` за 5 мс на отметке `14 161 мс`.

2. **Сравнительная столбчатая диаграмма (Grouped Bar Chart) для `Compat*` сценариев:**
   - **График 1 (Латентность установления линка):** разложение `t_ms` на фазу установления соединения (`t_ms − 5000 мс`) и фазу удержания (`5000 мс`) для 4 сценариев (`Juice↔Juice Direct/Relay`, `Jar↔Juice Direct/Relay`).
   - **График 2 (RTT и `prelink`-пакеты):** `AvgRtt` (в мкс/мс, логарифмическая или сдвоенная шкала) и количество `prelink`-пакетов (`Sent − Acked`) для P1 и P2.

3. **Корреляционный график `Heard` vs `Sent` и асимметрии линка:**
   - Визуализация разницы `Heard` (`109` vs `51` в `CompatJarJuiceDirect`, `108` vs `51` в `Relay`) в сравнении с симметричным `51–52` в `CompatJuiceJuice*`.

### 4.2. Возможные улучшения тестов и адаптера

1. **Настройка `ice_servers` в `CompatJarJuice*` и `RealGameJarVsJuice`:**
   - Для детерминированных локальных регрессионных прогонов имеет смысл передавать `setIceServers([])` (или локальный STUN/TURN) также и в `jar`, если цель теста — измерение чистого data plane без зависимости от доступности и таймаутов 3 публичных STUN-серверов `ice4j`. Текущий же прогон полезен как **реалистичный бенчмарк**, демонстрирующий преимущество `juice` (~0.9 с против ~14.2 с у `jar`).
2. **Расширение телеметрии в `Compat*` и `RealGame`:**
   - В `Compat*` сейчас пишутся только итоговые `udp_metrics` и `summary`. Запись промежуточных событий `ice_state`, `connected`, `gpgnet` (как в `RealGameJarVsJuice.jsonl`) и фиксация точного `t_ms` первого `Ack` (`Up=true`) позволит строить графики RTT во времени и точно разделять время ICE-сбора и время прогрева UDP.
   - В `RealGameJarVsJuice` полезно логировать в `status` (или отдельным событием) статистику байтов/пакетов прокси-сокета в `juice-ice-adapter`, чтобы контролировать трафик реальной игры (`main_x64.exe`).
3. **Устранение `time_to_connected: -1.0` и `ConnectionShutdown` у `jar`:**
   - Предупреждение `Ignoring unknown gpg.net command "ConnectionShutdown"` в `realgame-1-jar.log` связано с поведением `faf-ice-adapter.jar` при завершении работы; в `juice-ice-adapter` этой проблемы нет.
   - В `juice-ice-adapter` имеет смысл добавить в ответ `status` поля `loc_cand_addr`, `rem_cand_addr`, `loc_cand_type`, `rem_cand_type` и `time_to_connected` (по аналогии с `jar`), чтобы в E2E-отчётах можно было автоматически проверять выбранную пару кандидатов (`host` / `srflx` / `prflx` / `relay`) и сравнивать `time_to_connected` напрямую.


---

## 5. Трёхсторонний бенчмарк (`Benchmark3Way.jsonl`: `juice` vs `faf-netbridge` vs `jar`)

Запуск `TestBenchmarkAdapters` (`JUICE_BENCH=1`, 5 с удержания, встроенный `pion/turn` для relay, 0 потерь во всех прогонах):

| Сценарий | Бинарник | RSS (A / B) | Старт RPC (A / B) | Линк (`Lobby -> Launching`) | AvgRtt (A->B / B->A) |
|---|---|---:|---:|---:|---:|
| `juice_direct` | `660 KB` | `5 500 / 5 508 KB` | `112 / 107 мс` | `150 мс` | `10.9 / 11.2 мкс` |
| `juice_relay` | `660 KB` | `5 592 / 5 552 KB` | `111 / 108 мс` | `700 мс` | `44.0 / 37.8 мкс` |
| `netbridge_direct` | `2.50 MB` | `8 188 / 7 672 KB` | `822 / 111 мс` | `149 мс` | `19.8 / 30.5 мкс` |
| `netbridge_relay` | `2.50 MB` | `7 696 / 7 696 KB` | `118 / 111 мс` | `248 мс` | `19.6 / 257.0 мкс` |
| `jar_direct` | `26.0 MB` + JRE/JavaFX | `224 260 / 240 032 KB` | `522 / 612 мс` | `3 200 мс` | `95.2 / 84.6 мс` |
| `jar_relay` | `26.0 MB` + JRE/JavaFX | `231 480 / 241 816 KB` | `614 / 613 мс` | `3 066 мс` | `98.8 / 81.3 мс` |

### Ключевые выводы по эффективности
- **`juice-ice-adapter` vs `faf-ice-adapter.jar`**: в ~40× меньше размер, в ~42× меньше ОЗУ, в ~5× быстрее старт RPC, в ~21× быстрее Direct-линк, и локальный оверхед датаплана ~11 мкс против ~85–95 мс.
- **`juice-ice-adapter` vs `faf-netbridge`**: паритет по задержкам датаплана и Direct-линка (`150 мс`), при этом `juice-ice-adapter` в 3.9× компактнее и на ~30% легче по памяти, а `faf-netbridge` быстрее поднимает relay (`248 мс` vs `700 мс`) и включает дополнительные режимы доставки (`--duplicate-ms`, `--redundancy`, `--webrtc`).

---

## 6. Эффективность `--duplicate-ms 20` при потерях пакетов

1. **`TestDuplicateMsReducesLoss` (`FakeGame`, `ImpairProxy`: 40 мс ± 10 мс, 10% потерь, 8 с):**
   - **Без `--duplicate-ms`:** `A->B (acked=63, lost=16)`, `B->A (acked=67, lost=11)` — **27 потерь**.
   - **С `--duplicate-ms 20`:** `A->B (acked=79, lost=0)`, `B->A (acked=77, lost=2)` — **2 потери** (снижение потерь в **13.5×**).
2. **`TestRealGameJuiceDuplicateMsUnderLoss` (`main_x64.exe` ↔ `main_x64.exe`, `ImpairProxy`: 50 мс ± 15 мс, 5% потерь, 15 с):**
   - Оба клиента с `juice-ice-adapter --duplicate-ms 20` вышли в `Idle` → `Lobby` → `Launching` и отыграли симуляцию на `SCMP_009` без десинков и разрывов (`PASS`, `23.91s`).
3. **Ограничение среды:** retail 32-bit `ForgedAlliance.exe` не создаёт D3D9-устройство в фоновой агентской сессии (`DeviceD3D9.cpp(189)`), поэтому пары с retail-движком (`FAF_GAME_EXE` / `FAF_GAME_EXE_B`) требуют запуска из интерактивной сессии Windows.
