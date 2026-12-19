# Deskrift

**English** | [Русский](README.ru.md)

A self-hosted remote desktop system for Windows accessible through a web browser. The screen is captured and H.264-encoded natively on Windows (NVENC or built-in OpenH264), streamed over WebSocket through a custom relay server, and decoded in the browser via the WebCodecs API without WebRTC, browser extensions, or external dependencies like `ffmpeg.exe`.

Web authentication uses confirmation via a Telegram bot with no permanent user passwords.

---

## Architecture

The project consists of three components: **Desktop Agent** (Windows), **Relay Backend** (Python/FastAPI + Redis on a VPS), and **Web Client** (Vue 3 SPA).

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
│  │ Priority queue: text/input ahead of video, auto IDR requests     │  │
│  ├──────────────────────────────────────────────────────────────────┤  │
│  │ Auth & Telegram Bot API (Webhook + httpx, SSE login status)      │  │
│  └────────────────────────────────┬─────────────────────────────────┘  │
└───────────────────────────────────┼────────────────────────────────────┘
                                    │
┌───────────────────────────────────▼────────────────────────────────────┐
│                                Redis 7                                 │
│             Session state, one-time tokens, rate limiting              │
└────────────────────────────────────────────────────────────────────────┘
                                    ▲
                                    │ WSS (/ws/pc?token=...)
┌───────────────────────────────────┴────────────────────────────────────┐
│                        Desktop Agent (Windows)                         │
│  ┌──────────────────────────────────────────────────────────────────┐  │
│  │ Go Host: System Tray, settings window (wui), WS auto-reconnect   │  │
│  ├──────────────────────────────────────────────────────────────────┤  │
│  │ Capture (deskrift_media.dll): DXGI Duplication / GDI BitBlt      │  │
│  ├──────────────────────────────────────────────────────────────────┤  │
│  │ Encoder: NVENC (D3D11 VRAM) or static OpenH264 (CPU)             │  │
│  ├──────────────────────────────────────────────────────────────────┤  │
│  │ Input (Win32): SendInput, SetCursorPos, MapVirtualKeyW, clipboard│  │
│  └──────────────────────────────────────────────────────────────────┘  │
└────────────────────────────────────────────────────────────────────────┘
```

### Data Flow & Why WebSocket + WebCodecs
* **Transport:** Video and input travel over standard TLS/WebSocket on port `443`, allowing connections even on networks and privacy-hardened browsers where WebRTC/UDP is blocked.
* **Separate Queues:** Control messages (mouse, keyboard, cursor, monitor switching) use a dedicated priority channel so they never queue behind video frames.
* **Latency Buildup Protection:** If buffers back up on the agent, server, or browser, stale delta frames are dropped and a keyframe is immediately requested (`request_keyframe` -> `FORCEIDR`) instead of waiting for the next scheduled GOP.

---

## Video Pipeline

1. **Standby:**
   * When no browser session is open, screen capture and encoding are paused.
   * Streaming starts on `start_stream` and stops on `stop_stream`.

2. **Screen Capture (`deskrift_media.dll`):**
   * **Primary Path:** DXGI Desktop Duplication API (`IDXGIOutputDuplication::AcquireNextFrame`) targeting the selected monitor via `DesktopCoordinates`.
   * **Fallback Path:** GDI `BitBlt` with a top-down `DIBSection` — engaged automatically when DXGI is unavailable (e.g., Windows Sandbox, VMs, or RDP sessions), tracking resolution changes dynamically.
   * **Idle Skipping & Pacing:** Unchanged frames are neither encoded nor transmitted; frame pacing is aligned with `CreateWaitableTimerExW` (`CREATE_WAITABLE_TIMER_HIGH_RESOLUTION`).

3. **Encoding (H.264 Baseline, No B-Frames):**
   * **NVIDIA GPU (`dxgi+nvenc`):** Direct encoding from a D3D11 VRAM texture via `nvEncodeAPI64.dll` (Preset P1, `ULTRA_LOW_LATENCY` tuning, `frameIntervalP=1`, Spatial AQ, capped maxQP, `repeatSPSPPS=1`). Downscaling uses the hardware `ID3D11VideoProcessor`.
   * **Non-NVIDIA (`dxgi+openh264` / `gdi+openh264`):** Built-in statically linked OpenH264 running in `SCREEN_CONTENT_REAL_TIME` mode with fixed slices and bilinear `BGRA -> I420` scaling.

4. **Packaging & Decoding:**
   * `deskrift_media.dll` is embedded inside `deskrift.exe` via `//go:embed` and extracted with SHA-256 verification into `%APPDATA%\Deskrift\`.
   * Each frame is sent over WebSocket as a binary packet `[0x01/0x00, ...Annex B]`, decoded in the browser by WebCodecs `VideoDecoder` (`optimizeForLatency: true`), and rendered onto an HTML5 `<canvas>`.

---

## Input, Monitors, and Web UI

* **Coordinates & DPI:** The agent enables per-monitor DPI awareness (`SetProcessDpiAwarenessContext`) and scales mouse clicks/moves into virtual coordinates of the selected monitor (`SetCursorPos` + `SendInput`). Mouse movements are batched client-side every ~8 ms (~125 Hz).
* **Remote Cursor:** The agent streams cursor position and system cursor shape (arrow, text, pointer, crosshair) for rendering over the video stream; cursor rendering can be toggled in the toolbar.
* **Keyboard:** Key events map physical key locations (`KeyboardEvent.code`) to scan codes via `MapVirtualKeyW` and `SendInput` (`KEYEVENTF_EXTENDEDKEY`), working independently of the active keyboard layout. `Alt`/`Win` modifiers are buffered until combined or released so local `Alt+Tab` switches do not leak stray key presses or context menus to the remote PC.
* **Clipboard:** Pressing `Ctrl+Shift+V` sends local clipboard text to the Windows clipboard (`OpenClipboard` / `SetClipboardData`) and pastes it with `Ctrl+V`.
* **In-Browser Control Bar:**
  * On-the-fly quality (`Макс 10M` / `Среднее 4M` / `720p 2M`) and FPS (`60` / `30` / `24` / `15`) selectors persisted in `localStorage`.
  * Monitor switcher (for multi-monitor setups) and fullscreen mode (`Keyboard.lock` where supported).
  * Draggable, collapsible toolbar that stays out of the way of corner UI elements.
  * Live FPS and total throughput badge (RX/TX KB/s, estimated MB/min, session total on click).

---

## Security and Authentication

* **Telegram Login:** Opening the login page creates a short-lived request (120s TTL), the client subscribes to status updates over SSE (`/api/v1/auth/login/{login_id}/events`), and the bot notifies the owner with the client IP and approve/reject buttons (plus a session-revoke button after approval). Once approved, a JWT access token bound to the active Redis session is issued and revoked as soon as the WebSocket session closes or the owner revokes it.
* **Rate Limiting, IP & Hardening:** Rate limiting runs in Redis; `X-Real-IP` / `X-Forwarded-For` headers are honored only when requests arrive from trusted local/private proxy addresses. Telegram webhook calls require `X-Telegram-Bot-Api-Secret-Token`, `/health` and `/ready` accept only direct internal requests without proxy forwarding headers, `CORS_ORIGINS` is disabled by default (`[]`), and sensitive query parameters (`token`, `secret`, `password`, `key`) as well as the Telegram bot token are redacted from logs.
* **Agent Auth:** The desktop client authenticates to `/ws/pc` using `PC_SECRET`.

---

## Technology Stack

| Component | Technologies |
|---|---|
| **Desktop Agent** | Go (`go.mod`: 1.26, `x/sys`, `gorilla/websocket`, `gonutz/wui/v2`, `energye/systray`), Win32 API |
| **Native Media Engine** | C++17 (`deskrift_media.dll`), D3D11 / DXGI Desktop Duplication, GDI `BitBlt`, NVENC SDK, static OpenH264 |
| **Web Frontend** | Vue 3, TypeScript, Vite, Pinia, Vue Router, WebCodecs API, HTML5 Canvas |
| **Relay Backend** | Python 3.12, FastAPI, Uvicorn, `httpx`, `pyjwt`, `pydantic-settings`, `redis`, `websockets` |
| **Storage** | Redis 7 |
| **Infrastructure** | Docker, Docker Compose, reverse proxy (Nginx), GitHub Actions |

---

## Repository Structure

```text
.
├── .github/              # GitHub Actions CI/CD workflow
├── backend/              # FastAPI server, services, Telegram integration, WS manager, and tests
├── desktop/              # Windows Go agent and native C++ module (desktop/native)
├── frontend/             # Vue 3 web client
├── docker-compose.yml    # Redis + backend (127.0.0.1:5060 -> 8000)
├── Dockerfile            # Backend image based on python:3.12-slim
├── pyproject.toml        # Ruff and Mypy configuration
├── README.md             # English documentation (primary)
├── README.ru.md          # Russian documentation
├── requirements.txt      # Backend Python dependencies
├── requirements-dev.txt  # Dev dependencies (ruff, mypy, pre-commit)
└── .env.example          # Environment variables template
```

---

## Build & Run

### 1. Server Setup (VPS)

1. Clone the repository and create `.env`:
   ```bash
   git clone https://github.com/Chabupelik/Deskrift.git
   cd Deskrift
   cp .env.example .env
   ```

2. Fill in `.env`:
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

3. Start the services:
   ```bash
   docker compose up -d --build
   ```
   The `backend` container binds to `127.0.0.1:5060`; place Nginx with TLS (`HTTPS` / `WSS`) in front to serve the static `frontend/dist` bundle and proxy API/WebSocket routes (`/api`, `/ws`).

### 2. Desktop Agent (Windows 10/11 x64)

No external binaries (including `ffmpeg.exe`) are needed: the prebuilt `deskrift_media.dll` resides in `desktop/internal/encoder/` and is compiled into `deskrift.exe`.

* **Build `.exe`:**
  ```bash
  cd desktop
  go build -ldflags="-H=windowsgui -s -w" -o deskrift.exe ./cmd/deskrift
  ```
* **Rebuild the native C++ DLL (optional, requires MSYS2 MinGW64 + `mingw-w64-x86_64-openh264`):**
  ```powershell
  powershell -ExecutionPolicy Bypass -File desktop/native/build.ps1
  ```
* **Run & Configure:**
  1. Launch `deskrift.exe` (runs in the system tray).
  2. Open **«Настройки»** from the tray menu and enter the server URL (`wss://...`), `PC_SECRET`, and optionally autostart. Settings are saved in `%APPDATA%\Deskrift\config.json`, and logs are written to `%APPDATA%\Deskrift\deskrift.log`.
  3. Adjust quality, FPS, and active monitor directly from the browser control bar.

### 3. Browser Requirements
* **Chrome / Edge / Brave:** WebCodecs is supported out of the box.
* **Firefox / LibreWolf:** Enable `dom.media.webcodecs.enabled = true` in `about:config` if needed (and whitelist the site / disable `privacy.resistFingerprinting` if Canvas/WebCodecs or keyboard events are blocked).

---

## License

This project is licensed under the **[MIT](LICENSE)** License. The NVENC API header (`desktop/native/third_party/nvEncodeAPI.h`) is provided under the MIT license, and OpenH264 under the BSD-2-Clause license.
