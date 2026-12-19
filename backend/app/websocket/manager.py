from __future__ import annotations

import asyncio
import logging
from collections import deque
from dataclasses import dataclass, field

from fastapi import WebSocket

logger = logging.getLogger(__name__)

MAX_CTRL_QUEUE = 128
MAX_VIDEO_QUEUE = 8


async def _close_ws_safely(ws: WebSocket, label: str) -> None:
    try:
        await asyncio.wait_for(ws.close(code=1000), timeout=1.0)
    except Exception as exc:
        logger.warning("Failed to close previous %s connection: %s", label, exc)


@dataclass
class _BrowserState:
    ws: WebSocket
    token: str = ""
    ctrl_deque: deque[str] = field(default_factory=lambda: deque(maxlen=MAX_CTRL_QUEUE))
    video_deque: deque[bytes] = field(default_factory=deque)
    wake: asyncio.Event = field(default_factory=asyncio.Event)
    dropping_until_key: bool = False
    writer_task: asyncio.Task[None] | None = None


class ConnectionManager:
    def __init__(self) -> None:
        self.pc: WebSocket | None = None
        self.browser: WebSocket | None = None
        self._browser_state: _BrowserState | None = None
        self._pc_send_lock = asyncio.Lock()
        self._background_tasks: set[asyncio.Task[None]] = set()

    async def connect_pc(self, ws: WebSocket) -> None:
        old_ws = self.pc if self.pc is not ws else None
        await ws.accept()
        self.pc = ws
        if old_ws is not None:
            logger.info("Closing existing PC connection")
            task = asyncio.create_task(_close_ws_safely(old_ws, "PC"))
            self._background_tasks.add(task)
            task.add_done_callback(self._background_tasks.discard)
        logger.info("Desktop agent connected")

    def disconnect_pc(self, ws: WebSocket | None = None) -> bool:
        if (ws is None or self.pc is ws) and self.pc is not None:
            self.pc = None
            logger.info("Desktop agent disconnected")
            return True
        return False

    async def connect_browser(self, ws: WebSocket, token: str = "") -> None:
        old_state = self._browser_state
        old_ws = self.browser if self.browser is not ws else None
        await ws.accept()
        state = _BrowserState(ws=ws, token=token)
        self.browser = ws
        self._browser_state = state
        state.writer_task = asyncio.create_task(self._browser_writer_loop(ws, state))
        if old_state is not None:
            old_state.wake.set()
            if old_state.writer_task and not old_state.writer_task.done():
                old_state.writer_task.cancel()
        if old_ws is not None:
            logger.info("Closing existing browser connection")
            try:
                await old_ws.close(code=1000)
            except Exception as exc:
                logger.warning("Failed to close browser websocket cleanly: %s", exc)
        logger.info("Browser connected")

    def disconnect_browser(self, ws: WebSocket | None = None) -> bool:
        if ws is None or self.browser is ws:
            was_active = self.browser is not None
            state = self._browser_state
            self.browser = None
            self._browser_state = None
            if state is not None:
                state.wake.set()
                if state.writer_task and not state.writer_task.done():
                    state.writer_task.cancel()
            if was_active:
                logger.info("Browser disconnected")
            return was_active
        return False

    async def close_browser(self) -> None:
        ws = self.browser
        self.disconnect_browser(ws)
        if ws:
            try:
                await ws.close(code=1000)
            except Exception as exc:
                logger.warning("Failed to close browser websocket cleanly: %s", exc)
            logger.info("Browser connection closed")

    def is_token_in_use(self, token: str) -> bool:
        return (
            self._browser_state is not None
            and self.browser is not None
            and self._browser_state.token == token
        )

    async def _browser_writer_loop(self, ws: WebSocket, state: _BrowserState) -> None:
        try:
            while self.browser is ws and self._browser_state is state:
                if state.ctrl_deque:
                    text = state.ctrl_deque.popleft()
                    await ws.send_text(text)
                    continue
                if state.video_deque:
                    data = state.video_deque.popleft()
                    await ws.send_bytes(data)
                    continue
                state.wake.clear()
                if not state.ctrl_deque and not state.video_deque:
                    await state.wake.wait()
        except asyncio.CancelledError:
            return
        except Exception as exc:
            logger.warning("Browser writer failed: %s", exc)
            self.disconnect_browser(ws)

    async def send_to_browser(self, data: bytes) -> bool:
        state = self._browser_state
        if state is None or self.browser is not state.ws:
            return False

        is_key = len(data) > 0 and data[0] == 1
        if is_key:
            state.video_deque.clear()
            state.dropping_until_key = False
            state.video_deque.append(data)
            state.wake.set()
            return True

        if state.dropping_until_key:
            return True

        if len(state.video_deque) >= MAX_VIDEO_QUEUE:
            state.dropping_until_key = True
            return False

        state.video_deque.append(data)
        state.wake.set()
        return True

    async def send_text_to_browser(self, text: str) -> None:
        state = self._browser_state
        if state is None or self.browser is not state.ws:
            return
        state.ctrl_deque.append(text)
        state.wake.set()

    async def send_to_pc(self, data: bytes) -> None:
        ws = self.pc
        if ws:
            try:
                async with self._pc_send_lock:
                    await ws.send_bytes(data)
            except Exception as exc:
                logger.warning("Failed to send bytes to PC: %s", exc)
                self.disconnect_pc(ws)

    async def send_text_to_pc(self, text: str) -> None:
        ws = self.pc
        if ws:
            try:
                async with self._pc_send_lock:
                    await ws.send_text(text)
            except Exception as exc:
                logger.warning("Failed to send text to PC: %s", exc)
                self.disconnect_pc(ws)

    @property
    def pc_online(self) -> bool:
        return self.pc is not None

    @property
    def browser_online(self) -> bool:
        return self.browser is not None


manager = ConnectionManager()
