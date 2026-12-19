# Deskrift

[English](README.md) | **Русский**

Self-hosted система удалённого рабочего стола для Windows с доступом через браузер. Экран захватывается и кодируется в H.264 нативными средствами Windows (NVENC или встроенный OpenH264), передаётся по WebSocket через свой relay-сервер и декодируется в браузере через WebCodecs API без WebRTC, расширений и внешних зависимостей вроде `ffmpeg.exe`.

Авторизация в веб-интерфейсе работает через подтверждение входа в Telegram-боте без постоянных пользовательских паролей.

---

## Архитектура

Проект состоит из трёх частей: **Desktop Agent** (Windows), **Relay Backend** (Python/FastAPI + Redis на VPS) и **Web Client** (Vue 3 SPA).

```text
┌────────────────────────────────────────────────────────────────────────┐
│                            Web Client (SPA)                            │
│          Vue 3 + TypeScript  │  WebCodecs VideoDecoder  │  Canvas      │
└───────────────────────────────────┬────────────────────────────────────┘
                                    │ HTTPS / WSS
┌───────────────────────────────────▼────────────────────────────────────┐
│                       Relay Server (FastAPI, VPS)                      │
│  ┌──────────────────────────────────────────────────────────────────┐  │
│  │ Stream Service (/ws/browser <-> /ws/pc)                          │  │
│  │ Приоритетная очередь: текст/ввод вперед видео, авто-запрос IDR   │  │
│  ├──────────────────────────────────────────────────────────────────┤  │
│  │ Auth & Telegram Bot API (Webhook + httpx, SSE статус входа)      │  │
│  └────────────────────────────────┬─────────────────────────────────┘  │
└───────────────────────────────────┼────────────────────────────────────┘
                                    │
┌───────────────────────────────────▼────────────────────────────────────┐
│                                Redis 7                                 │
│             Состояние сессий, одноразовые токены, rate-limit           │
└────────────────────────────────────────────────────────────────────────┘
                                    ▲
                                    │ WSS (/ws/pc?token=...)
┌───────────────────────────────────┴────────────────────────────────────┐
│                        Desktop Agent (Windows)                         │
│  ┌──────────────────────────────────────────────────────────────────┐  │
│  │ Go Host: System Tray, окно настроек (wui), переподключение WS    │  │
│  ├──────────────────────────────────────────────────────────────────┤  │
│  │ Capture (deskrift_media.dll): DXGI Duplication / GDI BitBlt      │  │
│  ├──────────────────────────────────────────────────────────────────┤  │
│  │ Encoder: NVENC (D3D11 VRAM) или статический OpenH264 (CPU)       │  │
│  ├──────────────────────────────────────────────────────────────────┤  │
│  │ Input (Win32): SendInput, SetCursorPos, MapVirtualKeyW, буфер    │  │
│  └──────────────────────────────────────────────────────────────────┘  │
└────────────────────────────────────────────────────────────────────────┘
```

### Потоки данных и почему используется WebSocket + WebCodecs
* **Транспорт:** видео и ввод идут по обычному TLS/WebSocket поверх порта `443`, поэтому соединение работает даже в сетях и приватных браузерах, где заблокирован WebRTC/UDP.
* **Разделение очередей:** управляющие сообщения (мышь, клавиатура, курсор, переключение мониторов) отправляются по отдельному приоритетному каналу и не встают в очередь за видеокадрами.
* **Защита от накопления задержки:** при переполнении буфера на агенте, сервере или в браузере устаревшие дельта-кадры отбрасываются с немедленным запросом ключевого кадра (`request_keyframe` -> `FORCEIDR`), не дожидаясь следующего планового GOP.

---

## Видеопайплайн

1. **Ожидание (Standby):**
   * Пока браузерная сессия не открыта, захват и кодирование остановлены.
   * Стрим запускается по команде `start_stream` и останавливается по `stop_stream`.

2. **Захват экрана (`deskrift_media.dll`):**
   * **Основной путь:** DXGI Desktop Duplication API (`IDXGIOutputDuplication::AcquireNextFrame`) с выбором нужного монитора по `DesktopCoordinates`.
   * **Резервный путь:** GDI `BitBlt` через верхне-ориентированный `DIBSection` — включается автоматически, если DXGI недоступен (например, в Windows Sandbox, VM или по RDP), с отслеживанием изменения разрешения окна.
   * **Пропуск простоя и тайминг:** неизменные кадры не кодируются и не передаются; частота выравнивается через `CreateWaitableTimerExW` (`CREATE_WAITABLE_TIMER_HIGH_RESOLUTION`).

3. **Кодирование (H.264 Baseline без B-кадров):**
   * **NVIDIA GPU (`dxgi+nvenc`):** кодирование напрямую из D3D11-текстуры в VRAM через `nvEncodeAPI64.dll` (Preset P1, tuning `ULTRA_LOW_LATENCY`, `frameIntervalP=1`, Spatial AQ, ограниченный maxQP, `repeatSPSPPS=1`). При даунскейле используется аппаратный `ID3D11VideoProcessor`.
   * **Без NVIDIA GPU (`dxgi+openh264` / `gdi+openh264`):** встроенный статически собранный OpenH264 в режиме `SCREEN_CONTENT_REAL_TIME` с фиксированными слайсами и билинейным масштабированием `BGRA -> I420`.

4. **Упаковка и декодирование:**
   * Медиамодуль `deskrift_media.dll` встроен в `deskrift.exe` через `//go:embed` и распаковывается по SHA-256 в `%APPDATA%\Deskrift\`.
   * Каждый кадр передаётся в WebSocket как бинарный пакет `[0x01/0x00, ...Annex B]`, а браузер декодирует его через WebCodecs `VideoDecoder` (`optimizeForLatency: true`) и рисует на HTML5 `<canvas>`.

---

## Ввод, мониторы и веб-интерфейс

* **Координаты и DPI:** агент включает per-monitor DPI awareness (`SetProcessDpiAwarenessContext`), а клики и движения мыши масштабируются в виртуальные координаты выбранного монитора (`SetCursorPos` + `SendInput`). Движения мыши агрегируются на клиенте с шагом ~8 мс (~125 Гц).
* **Удалённый курсор:** агент передаёт положение и системную форму курсора (обычный, текст, рука, перекрестие) для отрисовки поверх потока в браузере; отображение можно включать и выключать в панели.
* **Клавиатура:** события транслируются по физическому положению клавиши (`KeyboardEvent.code`) в скан-коды через `MapVirtualKeyW` и `SendInput` (`KEYEVENTF_EXTENDEDKEY`), что работает независимо от текущей раскладки. Модификаторы `Alt`/`Win` буферизуются до комбинации или отпускания, чтобы при локальном `Alt+Tab` на удалённый ПК не улетали лишние нажатия и контекстное меню.
* **Буфер обмена:** по `Ctrl+Shift+V` текст из локального буфера отправляется на ПК в системный буфер Windows (`OpenClipboard` / `SetClipboardData`) и вставляется как `Ctrl+V`.
* **Панель управления в браузере:**
  * Переключение качества (`Макс 10M` / `Среднее 4M` / `720p 2M`) и FPS (`60` / `30` / `24` / `15`) на лету с сохранением в `localStorage`.
  * Кнопка переключения мониторов (если их несколько) и полноэкранный режим (`Keyboard.lock`, где поддерживается).
  * Перетаскиваемая и сворачиваемая панель управления (не мешает нажимать элементы интерфейса в углах окна).
  * Живой счётчик FPS и суммарного трафика (приём/отдача в КБ/с, оценка МБ/мин, всего за сессию) по клику на бейдж.

---

## Безопасность и авторизация

* **Вход через Telegram:** при открытии страницы входа создаётся временная заявка (TTL 120 с), клиент подписывается на её статус по SSE (`/api/v1/auth/login/{login_id}/events`), а бот отправляет владельцу сообщение с IP-адресом и кнопками подтверждения/отклонения (а после входа — кнопкой завершения сессии). После подтверждения выдаётся JWT-токен, привязанный к активной сессии в Redis, который отзывается при закрытии WebSocket-сессии или по кнопке в боте.
* **Ограничение запросов, IP и защита:** rate-limiting реализован в Redis; заголовки `X-Real-IP` / `X-Forwarded-For` учитываются только при подключении через доверенные локальные/приватные адреса прокси. Webhook проверяется по `X-Telegram-Bot-Api-Secret-Token`, `/health` и `/ready` доступны только по прямому внутреннему запросу без proxy-заголовков, `CORS_ORIGINS` по умолчанию отключён (`[]`), а чувствительные query-параметры (`token`, `secret`, `password`, `key`) и токен Telegram-бота маскируются в логах.
* **Авторизация агента:** десктопное приложение подключается к `/ws/pc` по `PC_SECRET`.

---

## Стек технологий

| Компонент | Технологии |
|---|---|
| **Desktop Agent** | Go (`go.mod`: 1.26, `x/sys`, `gorilla/websocket`, `gonutz/wui/v2`, `energye/systray`), Win32 API |
| **Нативный медиа-движок** | C++17 (`deskrift_media.dll`), D3D11 / DXGI Desktop Duplication, GDI `BitBlt`, NVENC SDK, статический OpenH264 |
| **Web Frontend** | Vue 3, TypeScript, Vite, Pinia, Vue Router, WebCodecs API, HTML5 Canvas |
| **Relay Backend** | Python 3.12, FastAPI, Uvicorn, `httpx`, `pyjwt`, `pydantic-settings`, `redis`, `websockets` |
| **Хранилище** | Redis 7 |
| **Инфраструктура** | Docker, Docker Compose, reverse proxy (Nginx), GitHub Actions |

---

## Структура репозитория

```text
.
├── .github/              # CI/CD пайплайн GitHub Actions
├── backend/              # FastAPI сервер, сервисы, интеграция Telegram, WS-менеджер и тесты
├── desktop/              # Windows-агент на Go и нативный C++ модуль (desktop/native)
├── frontend/             # Vue 3 веб-клиент
├── docker-compose.yml    # Redis + backend (127.0.0.1:5060 -> 8000)
├── Dockerfile            # Сборка backend-образа на python:3.12-slim
├── pyproject.toml        # Конфигурация Ruff и Mypy
├── README.md             # Документация на английском (основная)
├── README.ru.md          # Документация на русском
├── requirements.txt      # Python-зависимости сервера
├── requirements-dev.txt  # Dev-зависимости (ruff, mypy, pre-commit)
└── .env.example          # Шаблон переменных окружения
```

---

## Сборка и запуск

### 1. Серверная часть (VPS)

1. Клонируйте репозиторий и создайте `.env`:
   ```bash
   git clone https://github.com/Chabupelik/Deskrift.git
   cd Deskrift
   cp .env.example .env
   ```

2. Заполните `.env`:
   ```env
   TELEGRAM_BOT_TOKEN=your_bot_token_here
   TELEGRAM_WEBHOOK_SECRET=change_me_to_random_string
   ALLOWED_TELEGRAM_ID=123456789

   JWT_SECRET=change_me_to_random_string
   PC_SECRET=change_me_to_random_string

   REDIS_HOST=redis
   REDIS_PORT=6379
   REDIS_DB=0
   SHOW_DOCS=false
   CORS_ORIGINS=[]
   ```

3. Запустите сервисы:
   ```bash
   docker compose up -d --build
   ```
   Контейнер `backend` слушает `127.0.0.1:5060`; перед ним рекомендуется поставить Nginx с TLS (`HTTPS` / `WSS`), проксирующий статический билд `frontend/dist` и API/WebSocket-маршруты (`/api`, `/ws`).

### 2. Десктоп-агент (Windows 10/11 x64)

Внешние бинарники (в том числе `ffmpeg.exe`) не требуются: готовый `deskrift_media.dll` уже лежит в `desktop/internal/encoder/` и вшивается внутрь `deskrift.exe`.

* **Сборка `.exe`:**
  ```bash
  cd desktop
  go build -ldflags="-H=windowsgui -s -w" -o deskrift.exe ./cmd/deskrift
  ```
* **Пересборка нативной DLL из C++ (опционально, через MSYS2 MinGW64 + `mingw-w64-x86_64-openh264`):**
  ```powershell
  powershell -ExecutionPolicy Bypass -File desktop/native/build.ps1
  ```
* **Запуск и настройка:**
  1. Запустите `deskrift.exe` (приложение работает в системном трее).
  2. Откройте **«Настройки»** из меню трея и укажите адрес сервера (`wss://...`), `PC_SECRET` и при необходимости автозапуск. Настройки сохраняются в `%APPDATA%\Deskrift\config.json`, логи пишутся в `%APPDATA%\Deskrift\deskrift.log`.
  3. Выбирайте качество, FPS и мониторы прямо в панели браузерной сессии.

### 3. Требования к браузеру
* **Chrome / Edge / Brave:** WebCodecs поддерживается из коробки.
* **Firefox / LibreWolf:** при необходимости включите `dom.media.webcodecs.enabled = true` в `about:config` (и добавьте сайт в исключения / отключите `privacy.resistFingerprinting`, если браузер блокирует Canvas/WebCodecs или события клавиатуры).

---

## Лицензия

Проект распространяется под лицензией **[MIT](LICENSE)**. Заголовочный файл NVENC API (`desktop/native/third_party/nvEncodeAPI.h`) поставляется под лицензией MIT, библиотека OpenH264 — под лицензией BSD-2-Clause.
