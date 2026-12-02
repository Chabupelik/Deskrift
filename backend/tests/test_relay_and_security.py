from __future__ import annotations

import asyncio
import sys
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from fastapi import HTTPException, WebSocketException

BACKEND_DIR = Path(__file__).resolve().parents[1]
if str(BACKEND_DIR) not in sys.path:
    sys.path.insert(0, str(BACKEND_DIR))

from app.api.dependencies import (  # noqa: E402
    get_client_ip,
    verify_telegram_webhook_secret,
    verify_ws_pc_token,
)
from app.core.config import Settings  # noqa: E402
from app.core.security import create_jwt, decode_jwt  # noqa: E402
from app.services.stream_service import StreamService  # noqa: E402
from app.websocket.manager import MAX_VIDEO_QUEUE, ConnectionManager  # noqa: E402


class _FakeWebSocket:
    def __init__(self, incoming: list[dict] | None = None) -> None:
        self.accepted = False
        self.closed = False
        self.sent_text: list[str] = []
        self.sent_bytes: list[bytes] = []
        self._incoming = list(incoming or [])

    async def accept(self) -> None:
        self.accepted = True

    async def close(self, code: int = 1000) -> None:
        self.closed = True

    async def send_text(self, data: str) -> None:
        self.sent_text.append(data)

    async def send_bytes(self, data: bytes) -> None:
        self.sent_bytes.append(data)

    async def receive(self) -> dict:
        if self._incoming:
            return self._incoming.pop(0)
        return {"type": "websocket.disconnect", "code": 1000}


class TestConnectionManagerAndStream(unittest.IsolatedAsyncioTestCase):
    async def test_priority_and_drop_until_keyframe(self) -> None:
        mgr = ConnectionManager()
        ws = _FakeWebSocket()
        await mgr.connect_browser(ws, token="tok1")

        # Fill video queue before writer task runs
        for i in range(MAX_VIDEO_QUEUE):
            ok = await mgr.send_to_browser(bytes([0, i]))
            self.assertTrue(ok)

        # Next P-frame triggers droppingUntilKey -> returns False
        ok = await mgr.send_to_browser(bytes([0, 99]))
        self.assertFalse(ok)
        # Subsequent P-frames are silently skipped until keyframe
        self.assertTrue(await mgr.send_to_browser(bytes([0, 100])))

        # Keyframe clears stale queue and resumes
        self.assertTrue(await mgr.send_to_browser(b"\x01keyframe"))
        await mgr.send_text_to_browser('{"type":"cursor","css":"pointer"}')

        await asyncio.sleep(0.02)
        self.assertEqual(ws.sent_text, ['{"type":"cursor","css":"pointer"}'])
        self.assertEqual(ws.sent_bytes, [b"\x01keyframe"])
        await mgr.close_browser()

    async def test_reconnect_does_not_clobber_new_browser(self) -> None:
        mgr = ConnectionManager()
        ws1 = _FakeWebSocket()
        ws2 = _FakeWebSocket()
        await mgr.connect_browser(ws1, token="same-tok")
        await mgr.connect_browser(ws2, token="same-tok")

        self.assertTrue(ws1.closed)
        self.assertFalse(mgr.disconnect_browser(ws1))
        self.assertTrue(mgr.browser_online)
        self.assertTrue(mgr.is_token_in_use("same-tok"))
        await mgr.close_browser()

    async def test_pc_disconnect_message_handled_cleanly(self) -> None:
        mgr = ConnectionManager()
        auth_srv = SimpleNamespace()
        svc = StreamService(mgr, auth_srv)  # type: ignore[arg-type]
        pc_ws = _FakeWebSocket(
            incoming=[{"type": "websocket.disconnect", "code": 1000}]
        )
        await svc.handle_pc_stream(pc_ws)  # type: ignore[arg-type]
        self.assertFalse(mgr.pc_online)

    async def test_pc_video_overflow_requests_keyframe_and_handoff(self) -> None:
        mgr = ConnectionManager()
        auth_srv = SimpleNamespace()
        svc = StreamService(mgr, auth_srv)  # type: ignore[arg-type]

        browser_ws = _FakeWebSocket()
        await mgr.connect_browser(browser_ws, token="tok-overflow")

        old_pc = _FakeWebSocket()
        await mgr.connect_pc(old_pc)  # type: ignore[arg-type]

        frames = [{"bytes": bytes([0, i])} for i in range(MAX_VIDEO_QUEUE + 1)]
        frames.append({"type": "websocket.disconnect", "code": 1000})
        new_pc = _FakeWebSocket(incoming=frames)
        await svc.handle_pc_stream(new_pc)  # type: ignore[arg-type]
        await asyncio.sleep(0)

        self.assertTrue(old_pc.closed)
        self.assertIn('{"type": "start_stream"}', new_pc.sent_text)
        self.assertIn('{"type": "request_keyframe"}', new_pc.sent_text)
        await mgr.close_browser()


class TestSecurityChecks(unittest.TestCase):
    def test_get_client_ip_rejects_spoofing_from_public_peer(self) -> None:
        req = SimpleNamespace(
            client=SimpleNamespace(host="198.51.100.10"),
            headers={
                "cf-connecting-ip": "1.2.3.4",
                "x-real-ip": "5.6.7.8",
                "x-forwarded-for": "9.9.9.9",
            },
        )
        self.assertEqual(get_client_ip(req), "198.51.100.10")  # type: ignore[arg-type]

    def test_get_client_ip_trusts_local_nginx_real_ip(self) -> None:
        req = SimpleNamespace(
            client=SimpleNamespace(host="127.0.0.1"),
            headers={
                "cf-connecting-ip": "1.2.3.4",
                "x-real-ip": "203.0.113.42",
            },
        )
        self.assertEqual(get_client_ip(req), "203.0.113.42")  # type: ignore[arg-type]

    def test_empty_secrets_fail_closed(self) -> None:
        empty_settings = Settings(
            telegram_webhook_secret="",
            pc_secret="",
            jwt_secret="",
            allowed_telegram_id=123,
        )
        with patch("app.api.dependencies.get_settings", return_value=empty_settings):
            with self.assertRaises(HTTPException):
                verify_telegram_webhook_secret(None)
            with self.assertRaises(WebSocketException):
                verify_ws_pc_token("")

        with patch("app.core.security.get_settings", return_value=empty_settings):
            with self.assertRaises(ValueError):
                create_jwt(123)
            self.assertIsNone(decode_jwt("anything"))


if __name__ == "__main__":
    unittest.main()
